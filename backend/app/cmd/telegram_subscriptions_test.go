package cmd

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-pkgz/auth/v2/provider"
	log "github.com/go-pkgz/lgr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTelegramReceivers_SubscriptionAnsweredOnce hands one bot update to every receiver, as the dispatcher does
// when the sign-in and the notifications share a bot. A reader's /start for a subscription gets the subscription's
// answer only, while a /start the notify service doesn't know still reaches the sign-in, which answers it
func TestTelegramReceivers_SubscriptionAnsweredOnce(t *testing.T) {
	var mu sync.Mutex
	var replies []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/sendMessage") {
			b, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			mu.Lock()
			q, e := url.QueryUnescape(r.URL.RawQuery + string(b))
			assert.NoError(t, e)
			replies = append(replies, strings.ReplaceAll(q, "+", " "))
			mu.Unlock()
			_, _ = io.WriteString(w, `{"ok":true,"result":{}}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"id":1,"is_bot":true,"username":"remark42_test_bot"}}`)
	}))
	defer api.Close()

	cmd := ServerCommand{}
	cmd.Telegram.Token = "stub-token"
	cmd.Telegram.Timeout = time.Second
	cmd.Telegram.APIURL = api.URL
	cmd.Notify.Users = []string{"telegram"}
	tg, err := cmd.makeTelegramNotify()
	require.NoError(t, err)

	client := &http.Client{Timeout: time.Second}
	defer client.CloseIdleConnections()
	authAPI, err := provider.NewTelegramAPIWithBaseURL("stub-token", client, api.URL)
	require.NoError(t, err)
	authHandler := &provider.TelegramHandler{ProviderName: "telegram", Telegram: authAPI, L: log.Default(),
		ErrorMsg: "Authentication request was not found or expired."}

	dispatch := func(t *testing.T, text string) []string {
		t.Helper()
		mu.Lock()
		replies = nil
		mu.Unlock()
		upd := `{"ok":true,"result":[{"update_id":1,"message":{"chat":{"id":42,"type":"private"},"text":"` + text + `"}}]}`
		for _, r := range telegramReceivers(tg, true, authHandler) {
			require.NoError(t, r.ProcessUpdate(t.Context(), upd))
		}
		mu.Lock()
		defer mu.Unlock()
		return replies
	}

	tg.AddToken("subtoken", "user1", "remark", time.Now().Add(time.Minute))
	got := dispatch(t, "/start subtoken")
	require.Len(t, got, 1, "one reply to a subscription: %v", got)
	assert.NotContains(t, got[0], "Authentication request was not found")

	got = dispatch(t, "/start othertoken")
	require.Len(t, got, 1, "the sign-in still answers a token of its own kind: %v", got)
	assert.Contains(t, got[0], "Authentication request was not found")
}
