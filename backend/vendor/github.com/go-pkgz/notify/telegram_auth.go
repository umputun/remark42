package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	log "github.com/go-pkgz/lgr"
)

// tgAuthRequest is a request to link a Telegram chat to a user, made by AddToken, confirmed by a /start message
// with its token and consumed by CheckToken
type tgAuthRequest struct {
	confirmed  bool // whether login request has been confirmed and user info set
	expires    time.Time
	telegramID string
	user       string
	site       string
}

func (r tgAuthRequest) expired(now time.Time) bool { return now.After(r.expires) }

// TelegramUpdate contains update information, which is used from whole telegram API response.
// A chat ID can need more than 32 bits, so on a 32-bit platform, where int has 32, decoding an update with
// such an ID into this type fails. The client decodes updates into its own type with a 64-bit ID.
type TelegramUpdate struct {
	Result []struct {
		UpdateID int `json:"update_id"`
		Message  struct {
			Chat struct {
				ID   int    `json:"id"`
				Name string `json:"first_name"`
				Type string `json:"type"`
			} `json:"chat"`
			Text string `json:"text"`
		} `json:"message"`
	} `json:"result"`
}

// telegramUpdate is TelegramUpdate with the chat ID held in an int64, which fits every ID on every platform
type telegramUpdate struct {
	Result []struct {
		UpdateID int `json:"update_id"`
		Message  struct {
			Chat struct {
				ID   int64  `json:"id"`
				Name string `json:"first_name"`
				Type string `json:"type"`
			} `json:"chat"`
			Text string `json:"text"`
		} `json:"message"`
	} `json:"result"`
}

// AddToken adds token
func (t *Telegram) AddToken(token, user, site string, expires time.Time) {
	t.requests.Lock()
	t.requests.data[token] = tgAuthRequest{
		expires: expires,
		user:    user,
		site:    site,
	}
	t.requests.Unlock()
}

// CheckToken returns the Telegram chat ID and the site of a confirmed token, and consumes it;
// otherwise it returns an error
func (t *Telegram) CheckToken(token, user string) (telegram, site string, err error) {
	// lookup and consumption are a single transaction, so the one-time token can't be used twice
	t.requests.Lock()
	defer t.requests.Unlock()

	authRequest, ok := t.requests.data[token]
	if !ok {
		return "", "", errors.New("request is not found")
	}

	if authRequest.expired(time.Now()) {
		delete(t.requests.data, token)
		return "", "", errors.New("request expired")
	}

	if !authRequest.confirmed {
		return "", "", errors.New("request is not verified yet")
	}

	if authRequest.user != user {
		return "", "", errors.New("user does not match original requester")
	}

	delete(t.requests.data, token)

	return authRequest.telegramID, authRequest.site, nil
}

// Run starts processing login requests sent in Telegram, required for users to subscribe through the bot,
// unless the updates come through ProcessUpdate; not needed for Send. Blocks caller
func (t *Telegram) Run(ctx context.Context) {
	t.updates.Lock()
	if t.updates.running {
		t.updates.Unlock()
		log.Print("[WARN] telegram updates processing is already running, ignoring the call")
		return
	}
	t.updates.running = true
	t.updates.Unlock()

	defer func() {
		t.updates.Lock()
		t.updates.running = false
		t.updates.Unlock()
	}()

	processUpdatedTicker := time.NewTicker(t.apiPollInterval)
	defer processUpdatedTicker.Stop()
	cleanupTicker := time.NewTicker(t.expiredCleanupInterval)
	defer cleanupTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-processUpdatedTicker.C:
			updates, err := t.getUpdates(ctx)
			if err != nil {
				log.Printf("[WARN] Error while getting telegram updates: %v", err)
				continue
			}
			t.processUpdates(ctx, updates)
		case <-cleanupTicker.C:
			t.dropExpired()
		}
	}
}

// ProcessUpdate is alternative to Run, it processes the provided answer of getUpdates, {"result":[...]}, as plain text
// so that caller could get updates and send it not only there but to multiple sources.
// A single Update object, as a webhook receives it, is ignored without an error.
func (t *Telegram) ProcessUpdate(ctx context.Context, textUpdate string) error {
	// read lock is held for the whole call, so Run can't start in the middle of it,
	// while parallel ProcessUpdate calls are still allowed
	t.updates.RLock()
	defer t.updates.RUnlock()

	if t.updates.running {
		return errors.New("the Run goroutine should not be used with ProcessUpdate")
	}
	defer t.dropExpired() // Run, which does it on a timer, is not running; done for an update that does not decode as well

	var updates telegramUpdate
	if err := json.Unmarshal([]byte(textUpdate), &updates); err != nil {
		return fmt.Errorf("failed to decode provided telegram update: %w", err)
	}
	t.processUpdates(ctx, &updates)
	return nil
}

// getUpdates fetches incoming updates
func (t *Telegram) getUpdates(ctx context.Context) (*telegramUpdate, error) {
	url := `getUpdates?allowed_updates=["message"]`
	if t.updateOffset != 0 {
		url += fmt.Sprintf("&offset=%d", t.updateOffset)
	}

	var result telegramUpdate

	err := t.Request(ctx, url, nil, &result)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch updates: %w", err)
	}

	for _, u := range result.Result {
		if u.UpdateID >= t.updateOffset {
			t.updateOffset = u.UpdateID + 1
		}
	}

	return &result, nil
}

// processUpdates processes a batch of updates from telegram servers
func (t *Telegram) processUpdates(ctx context.Context, updates *telegramUpdate) {
	for _, update := range updates.Result {
		chat := update.Message.Chat
		token, isStart := strings.CutPrefix(update.Message.Text, "/start ")
		if chat.Type != "private" || !isStart {
			continue
		}

		if t.confirm(token, chat.ID) {
			if err := t.sendText(ctx, chat.ID, t.SuccessMsg); err != nil {
				log.Printf("[ERROR] failed to notify telegram peer: %v", err)
			}
			continue
		}

		if t.ErrorMsg != "" {
			if err := t.sendText(ctx, chat.ID, t.ErrorMsg); err != nil {
				log.Printf("[WARN] failed to notify telegram peer: %v", err)
			}
		}
	}
}

// confirm marks the request with the token as confirmed from the chat, or returns false when there is no such
// request or it expired. It is a single transaction, otherwise a request consumed by CheckToken in the middle
// of it would be restored from the stale copy.
func (t *Telegram) confirm(token string, chatID int64) bool {
	t.requests.Lock()
	defer t.requests.Unlock()

	authRequest, ok := t.requests.data[token]
	if !ok {
		return false
	}
	if authRequest.expired(time.Now()) {
		delete(t.requests.data, token)
		return false
	}
	authRequest.confirmed = true
	authRequest.telegramID = strconv.FormatInt(chatID, 10)
	t.requests.data[token] = authRequest
	return true
}

func (t *Telegram) dropExpired() {
	now := time.Now()
	t.requests.Lock()
	defer t.requests.Unlock()
	for token, authRequest := range t.requests.data {
		if authRequest.expired(now) {
			delete(t.requests.data, token)
		}
	}
}

// sendText sends a plain text message to telegram peer
// It is a POST, as in Send: net/http itself sends a GET again when a reused connection closes without
// an answer, and a repeated sendMessage delivers the message twice.
func (t *Telegram) sendText(ctx context.Context, recipientID int64, msg string) error {
	b, _ := json.Marshal(telegramMsg{Text: msg}) // a struct of strings always marshals
	return t.Request(ctx, fmt.Sprintf("sendMessage?chat_id=%d", recipientID), b, &struct{}{})
}
