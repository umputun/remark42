package cmd

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-pkgz/auth/v2"
	"github.com/go-pkgz/auth/v2/provider"
	"github.com/go-pkgz/auth/v2/token"
	log "github.com/go-pkgz/lgr"
	ntf "github.com/go-pkgz/notify"
	"github.com/golang-jwt/jwt/v5"

	"github.com/umputun/remark42/backend/app/notify"
	"github.com/umputun/remark42/backend/app/providers"
	"github.com/umputun/remark42/backend/app/rest/api"
	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/service"
)

// emailNotifications tells whether email notifications are configured for users or admins
func (s *ServerCommand) emailNotifications() bool {
	return contains("email", s.Notify.Users) || contains("email", s.Notify.Admins)
}

// telegramNotifications tells whether Telegram notifications are configured for users or admins
func (s *ServerCommand) telegramNotifications() bool {
	return contains("telegram", s.Notify.Users) || contains("telegram", s.Notify.Admins)
}

// hasNotifyEmailSender tells whether email notifications have the from address they need to be sent
func (s *ServerCommand) hasNotifyEmailSender() bool {
	return strings.TrimSpace(s.Notify.Email.From) != ""
}

func (s *ServerCommand) makeNotifyService(dataStore *service.DataStore, destinations []notify.Destination, telegram *notify.Telegram) *notify.Service {
	// it's possible that telegram notification service was created for auth but should not be used for notifications
	if telegram != nil && s.telegramNotifications() {
		destinations = append(destinations, telegram)
	}

	if len(destinations) > 0 {
		log.Printf("[INFO] make notify, for users: %s, for admins: %s", s.Notify.Users, s.Notify.Admins)
		return notify.NewService(dataStore, s.Notify.QueueSize, destinations...)
	}
	return notify.NopService
}

// constructs list of notify destinations except for telegram. A destination that cannot be built is
// left out and its error returned, joined with the others, while the remaining destinations are still built
func (s *ServerCommand) makeNotifyDestinations(authenticator *auth.Service) ([]notify.Destination, error) {
	destinations := make([]notify.Destination, 0)
	var errs []error

	if contains("webhook", s.Notify.Admins) {
		whParams := notify.WebhookParams{
			URL:      s.Notify.Webhook.URL,
			Template: s.Notify.Webhook.Template,
			Headers:  s.Notify.Webhook.Headers,
			Timeout:  s.Notify.Webhook.Timeout,
		}
		if webhook, err := notify.NewWebhook(whParams); err != nil {
			errs = append(errs, fmt.Errorf("failed to create webhook notification destination: %w", err))
		} else {
			destinations = append(destinations, webhook)
		}
	}

	if contains("slack", s.Notify.Admins) {
		slack := notify.NewSlack(s.Notify.Slack.Token, s.Notify.Slack.Channel)
		destinations = append(destinations, slack)
	}

	// with logic below admin notifications enable notifications for users on the backend even if they
	// are not enabled explicitly, however they won't be visible to the users in the frontend
	// because api.Rest.EmailNotifications would be set to false.
	if s.emailNotifications() {
		adminEmails, err := s.notifyAdminEmails()
		if err != nil {
			errs = append(errs, err)
		}
		if s.hasNotifyEmailSender() { // without a sender every mail fails, checkEmailSenders reports it
			if email, err := s.makeEmailDestination(authenticator, adminEmails); err != nil {
				errs = append(errs, fmt.Errorf("failed to create email notification destination: %w", err))
			} else {
				destinations = append(destinations, email)
			}
		}
	}

	return destinations, errors.Join(errs...)
}

// notifyAdminEmails returns the addresses the admins are notified at, none when email is not on for them. The admin@
// default of makeAdminStore is not used here: it is a guess, and notifications carry comment text, so they go only to
// addresses the operator has set
func (s *ServerCommand) notifyAdminEmails() (emails []string, err error) {
	if !contains("email", s.Notify.Admins) {
		return nil, nil
	}
	for _, email := range s.Admin.Shared.Email {
		if strings.TrimSpace(email) != "" {
			emails = append(emails, email)
		}
	}
	if len(emails) == 0 {
		return nil, errors.New("admin email notifications are on, but --admin.shared.email (ADMIN_SHARED_EMAIL) " +
			"has no address, so no admin is notified by email")
	}
	return emails, nil
}

// makeEmailDestination makes the destination that mails the subscribed users and adminEmails
func (s *ServerCommand) makeEmailDestination(authenticator *auth.Service, adminEmails []string) (*notify.Email, error) {
	emailParams := notify.EmailParams{
		From:                s.Notify.Email.From,
		AdminEmails:         adminEmails,
		VerificationSubject: s.Notify.Email.VerificationSubject,
		UnsubscribeURL:      s.RemarkURL + "/email/unsubscribe.html",
		AvatarURLs:          s.avatarURLs(),
		SubscribeURL:        s.RemarkURL + "/email/subscribe.html?tkn=",
		TokenGenFn: func(userID, email, site string) (string, error) {
			claims := token.Claims{
				Handshake: &token.Handshake{ID: userID + "::" + email},
				Audience:  jwt.ClaimStrings{site},
				ExpiresAt: jwt.NewNumericDate(time.Now().Add(100 * 365 * 24 * time.Hour)),
				NotBefore: jwt.NewNumericDate(time.Now().Add(-1 * time.Minute)),
				Issuer:    "remark42",
			}
			tkn, err := authenticator.TokenService().Token(claims)
			if err != nil {
				return "", fmt.Errorf("failed to make unsubscription token: %w", err)
			}
			return tkn, nil
		},
	}
	smtpParams := ntf.SMTPParams{
		Host:               s.SMTP.Host,
		Port:               s.SMTP.Port,
		HELOHost:           s.SMTP.HELOHost,
		TLS:                s.SMTP.TLS,
		StartTLS:           s.SMTP.StartTLS,
		InsecureSkipVerify: s.SMTP.InsecureSkipVerify,
		LoginAuth:          s.SMTP.LoginAuth,
		Username:           s.SMTP.Username,
		Password:           s.SMTP.Password,
		TimeOut:            s.SMTP.TimeOut,
		ContentType:        "text/html",
		Charset:            "UTF-8",
	}
	return notify.NewEmail(emailParams, smtpParams)
}

// avatarURLs returns the URL prefixes of this instance's avatars at both routes, on the base URL the avatar
// proxy makes pictures with. Each prefix is given as written and as a stored picture has it: a user picture is
// stored through the URL sanitizer, which escapes a host name that is not ASCII.
func (s *ServerCommand) avatarURLs() (res []string) {
	base := strings.TrimSuffix(s.RemarkURL, "/")
	for _, route := range []string{api.AvatarRoutePath, api.LegacyAvatarRoutePath} {
		prefix := base + route + "/"
		res = append(res, prefix)
		if stored := (&store.Comment{}).SanitizeAsURL(prefix); stored != "" && stored != prefix {
			res = append(res, stored)
		}
	}
	return res
}

// offerEmailSubscription tells whether the widget offers readers an email subscription: user email
// notifications are on, and their destination was set up, so the verification mail can be sent
func (s *ServerCommand) offerEmailSubscription(destinations []notify.Destination) bool {
	return contains("email", s.Notify.Users) && hasEmailDestination(destinations)
}

// hasEmailDestination tells whether email notifications were set up
func hasEmailDestination(destinations []notify.Destination) bool {
	for _, d := range destinations {
		if _, ok := d.(*notify.Email); ok {
			return true
		}
	}
	return false
}

// constructs Telegram notify service
func (s *ServerCommand) makeTelegramNotify() (*notify.Telegram, error) {
	if contains("telegram", s.Notify.Admins) && s.Notify.Telegram.Channel == "" {
		return nil, errors.New("--notify.telegram.chan (NOTIFY_TELEGRAM_CHAN) must be set for admin notifications to work")
	}
	telegramParams := notify.TelegramParams{
		AdminChannelID:    s.Notify.Telegram.Channel,
		UserNotifications: contains("telegram", s.Notify.Users),
		Token:             s.Telegram.Token,
		Timeout:           s.Telegram.Timeout,
		// the same base as auth: the update poll runs through this service, so leaving it on the
		// public API would send the bot token there while everything else went where the operator
		// pointed it
		APIURL:     s.Telegram.APIURL,
		SuccessMsg: "✅ You have successfully subscribed for notifications, check the web!",
	}
	tg, err := notify.NewTelegram(telegramParams)
	if err != nil {
		return nil, fmt.Errorf("failed to create telegram notification destination: %w", err)
	}
	return tg, nil
}

// startTelegramAuthAndNotify initializes telegram notify and the shared Telegram Bot update loop.
// Does nothing if telegram auth and notifications are disabled.
func (s *ServerCommand) startTelegramAuthAndNotify(
	ctx context.Context, telegramAuth *provider.TelegramHandler,
) (tg *notify.Telegram, err error) {
	notifyWanted := s.telegramNotifications()
	if !notifyWanted && telegramAuth == nil {
		return nil, nil
	}

	if tg, err = s.makeTelegramNotify(); err != nil {
		// Auth cannot serve a request without an update source. A caller-supplied base is also
		// security-sensitive because the bot token travels in its path, so either configuration
		// fails startup instead of leaving the requested feature silently disabled.
		if telegramAuth != nil || s.Telegram.APIURL != "" {
			return nil, fmt.Errorf("failed to make telegram update source: %w", err)
		}
		log.Printf("[WARN] failed to make telegram notify service, %s", err)
		return nil, nil
	}

	if telegramAuth != nil {
		// ProcessUpdate owns the auth handler's request state when the shared dispatcher is used.
		// Set it up before the HTTP server can accept a login: the dispatcher's first poll is
		// five seconds away, and a login before that otherwise fails as if no listener existed.
		if err := telegramAuth.ProcessUpdate(ctx, `{"ok":true,"result":[]}`); err != nil {
			return nil, fmt.Errorf("failed to set up telegram auth update receiver: %w", err)
		}
	}
	// start bot messages receiver for both notify and auth services
	go providers.DispatchTelegramUpdates(ctx, tg, telegramReceivers(tg, notifyWanted, telegramAuth), time.Second*5)

	return tg, nil
}
