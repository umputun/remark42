package notify

import (
	"context"
	"errors"
	"fmt"
	"html"
	"sync"
	"time"

	log "github.com/go-pkgz/lgr"
	ntf "github.com/go-pkgz/notify"
)

const (
	commentTextLengthLimit   = 100  // bytes of visible text kept from the comment and from the comment it replies to
	commentMarkupLengthLimit = 4096 // bytes of tags kept with each of them, so a tag-heavy comment can't push the message over Telegram's size limit
	postTitleLengthLimit     = 255  // characters kept from the post title
)

// TelegramParams contain settings for telegram notifications
type TelegramParams struct {
	AdminChannelID       string        // unique identifier for the target chat or username of the target channel (in the format @channelusername)
	Token                string        // token for telegram bot API interactions
	Timeout              time.Duration // http client timeout
	UserNotifications    bool          // flag which enables user notifications
	ErrorMsg, SuccessMsg string        // messages for successful and unsuccessful subscription requests to bot
	APIURL               string        // bot API base url, for a proxy or a test double; the public API when empty
}

// Telegram implements notify.Destination for telegram
type Telegram struct {
	*ntf.Telegram
	noVerification

	AdminChannelID    string // unique identifier for the target chat or username of the target channel (in the format @channelusername)
	UserNotifications bool   // flag which enables user notifications

	// the tokens of the subscriptions requested through AddToken, with their expiry, so the sign-in sharing the bot
	// can tell a subscription's /start from one of its own
	subscriptions struct {
		sync.Mutex
		expires map[string]time.Time
	}
}

// AddToken adds the token of a subscription request, as the embedded client does, and remembers it until it
// expires for IsSubscriptionToken
func (t *Telegram) AddToken(token, user, site string, expires time.Time) {
	t.subscriptions.Lock()
	if t.subscriptions.expires == nil {
		t.subscriptions.expires = map[string]time.Time{}
	}
	now := time.Now()
	for k, exp := range t.subscriptions.expires {
		if !now.Before(exp) {
			delete(t.subscriptions.expires, k)
		}
	}
	t.subscriptions.expires[token] = expires
	t.subscriptions.Unlock()
	t.Telegram.AddToken(token, user, site, expires)
}

// IsSubscriptionToken reports whether token is the token of a subscription requested through AddToken that has
// not expired yet
func (t *Telegram) IsSubscriptionToken(token string) bool {
	t.subscriptions.Lock()
	defer t.subscriptions.Unlock()
	exp, ok := t.subscriptions.expires[token]
	return ok && time.Now().Before(exp)
}

// NewTelegram makes telegram bot for notifications
func NewTelegram(params TelegramParams) (*Telegram, error) {
	client, err := ntf.NewTelegram(ntf.TelegramParams{
		Token:      params.Token,
		Timeout:    params.Timeout,
		ErrorMsg:   params.ErrorMsg,
		SuccessMsg: params.SuccessMsg,
		APIURL:     params.APIURL,
	})
	if err != nil {
		return nil, err
	}

	return &Telegram{Telegram: client, AdminChannelID: params.AdminChannelID, UserNotifications: params.UserNotifications}, nil
}

// Send to telegram recipients
func (t *Telegram) Send(ctx context.Context, req Request) error {
	log.Printf("[DEBUG] send telegram notification for comment ID %s", req.Comment.ID)
	var errs []error

	msg := t.buildMessage(req)

	if t.AdminChannelID != "" && req.Audience.includesAdmins() {
		err := t.Telegram.Send(ctx, fmt.Sprintf("telegram:%s?parseMode=HTML", t.AdminChannelID), adminMessage(req, msg))
		if err != nil {
			errs = append(errs,
				fmt.Errorf("problem sending admin telegram notification about comment ID %s to %s: %w",
					req.Comment.ID, t.AdminChannelID, err,
				),
			)
		}
	}

	// a comment held for premoderation, and a request made for admins only, reaches no user
	if req.Comment.PendingApproval || !req.Audience.includesUsers() {
		return errors.Join(errs...)
	}

	if t.UserNotifications {
		for _, user := range req.Telegrams {
			err := t.Telegram.Send(ctx, fmt.Sprintf("telegram:%s?parseMode=HTML", user), msg)
			if err != nil {
				errs = append(errs,
					fmt.Errorf("problem sending user telegram notification about comment ID %s to %q: %w",
						req.Comment.ID, user, err,
					),
				)
			}
		}
	}
	return errors.Join(errs...)
}

// buildMessage generates message for generic notification about new comment
func (t *Telegram) buildMessage(req Request) string {
	commentURLPrefix := req.Comment.Locator.URL + uiNav

	msg := fmt.Sprintf(`<a href=%q>%s</a>`, html.EscapeString(commentURLPrefix+req.Comment.ID), ntf.EscapeTelegramText(req.Comment.User.Name))

	if req.Comment.ParentID != "" {
		msg += fmt.Sprintf(` -> <a href=%q>%s</a>`, html.EscapeString(commentURLPrefix+req.parent.ID), ntf.EscapeTelegramText(req.parent.User.Name))
	}

	if req.Comment.PendingApproval {
		msg += fmt.Sprintf("\n\n%s", pruneHTML(ntf.TelegramSupportedHTML(pendingApprovalText), commentTextLengthLimit, commentMarkupLengthLimit))
	} else {
		msg += fmt.Sprintf("\n\n%s", pruneHTML(telegramCommentHTML(req.Comment.Text), commentTextLengthLimit, commentMarkupLengthLimit))
	}

	if req.Comment.ParentID != "" {
		// a parent held for premoderation is not shown, only the comment being notified about is; a deleted one
		// stays held but has no text left to hide
		if req.parent.PendingApproval && !req.parent.Deleted {
			msg += fmt.Sprintf("\n\n\"<i>%s</i>\"", pruneHTML(ntf.TelegramSupportedHTML(pendingApprovalText), commentTextLengthLimit, commentMarkupLengthLimit))
		} else {
			msg += fmt.Sprintf("\n\n\"<i>%s</i>\"", pruneHTML(telegramCommentHTML(req.parent.Text), commentTextLengthLimit, commentMarkupLengthLimit))
		}
	}

	// a held comment's title is not shown, as the commenter can set it and it is held with the text
	if req.Comment.PostTitle != "" && !req.Comment.PendingApproval {
		msg += fmt.Sprintf("\n\n↦  <a href=%q>%s</a>", html.EscapeString(req.Comment.Locator.URL), ntf.EscapeTelegramText(shortenTitle(req.Comment.PostTitle)))
	}

	return msg
}

// adminMessage marks the message for the admin channel as an edit when it announces one
func adminMessage(req Request, msg string) string {
	if req.isEdit() {
		return "<i>edited</i> " + msg
	}
	return msg
}

// telegramCommentHTML reduces comment HTML to the tags Telegram supports, without links and images. The
// message comes from the site's bot, often to a reader's private chat, so a link a commenter labeled
// with any text would look like one the site sent; the text of a link stays. Email drops them the same way.
func telegramCommentHTML(commentHTML string) string {
	return ntf.TelegramSupportedHTML(emailCommentPolicy.Sanitize(commentHTML))
}

func (t *Telegram) String() string {
	result := t.Telegram.String()
	if t.AdminChannelID != "" {
		result += " with admin notifications to " + t.AdminChannelID
	}
	if t.UserNotifications {
		result += " with user notifications enabled"
	}
	return result
}

// shortenTitle cuts a post title longer than postTitleLengthLimit characters, ending it in "...". The title
// comes with the comment and nothing else limits its length, while Telegram refuses a message over 4096 characters
func shortenTitle(title string) string {
	runes := []rune(title)
	if len(runes) <= postTitleLengthLimit {
		return title
	}
	return string(runes[:postTitleLengthLimit-3]) + "..."
}
