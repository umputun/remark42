package cmd

import (
	"bytes"
	"fmt"
	"html"
	"io"
	"mime/quotedprintable"
	"net/http"
	"net/mail"
	"net/url"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/go-pkgz/auth/v2/avatar"
	"github.com/go-pkgz/auth/v2/token"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/internal/testserver"
	"github.com/umputun/remark42/backend/app/notify"
	"github.com/umputun/remark42/backend/app/store"
)

func TestServerApp_WebhookUsesConfiguredTimeout(t *testing.T) {
	cmd := ServerCommand{}
	cmd.Notify.Admins = []string{"webhook"}
	cmd.Notify.Webhook.URL = "http://127.0.0.1/hook"
	cmd.Notify.Webhook.Timeout = 17 * time.Second

	destinations, err := cmd.makeNotifyDestinations(nil)
	require.NoError(t, err)
	require.Len(t, destinations, 1)
	wh, ok := destinations[0].(*notify.Webhook)
	require.True(t, ok, "webhook destination, got %T", destinations[0])
	assert.Equal(t, 17*time.Second, wh.Timeout, "NOTIFY_WEBHOOK_TIMEOUT reaches the webhook")
}

// TestServerCommand_makeNotifyDestinationsBrokenWebhookKeepsOthers covers a webhook that cannot be built:
// it is reported, and Slack and email, including users' reply notifications, are still set up
func TestServerCommand_makeNotifyDestinationsBrokenWebhookKeepsOthers(t *testing.T) {
	tbl := []struct {
		name, url, template, wantErr string
	}{
		{name: "no url", wantErr: "webhook URL is required"},
		{name: "bad template", url: "http://127.0.0.1/hook", template: "{{.Text", wantErr: "unable to parse webhook template"},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			cmd := ServerCommand{}
			cmd.Notify.Admins = []string{"webhook", "slack", "email"}
			cmd.Notify.Users = []string{"email"}
			cmd.Notify.Email.From = "notify@example.com"
			cmd.Admin.Shared.Email = []string{"admin@example.com"}
			cmd.Notify.Webhook.URL = tt.url
			cmd.Notify.Webhook.Template = tt.template

			destinations, err := cmd.makeNotifyDestinations(nil)
			require.ErrorContains(t, err, tt.wantErr)
			var slack, email int
			for _, d := range destinations {
				switch d.(type) {
				case *notify.Slack:
					slack++
				case *notify.Email:
					email++
				default:
					t.Errorf("unexpected destination %T", d)
				}
			}
			assert.Equal(t, 1, slack, "slack is set up despite the webhook error")
			assert.Equal(t, 1, email, "email is set up despite the webhook error")
		})
	}
}

// TestServerCommand_makeNotifyDestinationsAdminEmailMissing covers NOTIFY_ADMINS=email with no address to
// send to: the default admin@ address of ADMIN_SHARED_EMAIL is not used for notifications, so the start-up
// reports it, and the email destination is still built for users' reply notifications
func TestServerCommand_makeNotifyDestinationsAdminEmailMissing(t *testing.T) {
	tbl := []struct {
		name       string
		emails     []string
		wantAdmins []string
		wantErr    bool
	}{
		{name: "not set", emails: nil, wantErr: true},
		{name: "empty env value", emails: []string{""}, wantErr: true},
		{name: "blank values", emails: []string{" ", ""}, wantErr: true},
		{name: "set", emails: []string{"a@example.com", "b@example.com"}, wantAdmins: []string{"a@example.com", "b@example.com"}},
		{name: "set with a blank", emails: []string{"a@example.com", " "}, wantAdmins: []string{"a@example.com"}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			cmd := ServerCommand{
				RemarkURL: "https://remark42.example.com"}
			cmd.Notify.Admins = []string{"email"}
			cmd.Notify.Email.From = "notify@example.com"
			cmd.Admin.Shared.Email = tt.emails

			destinations, err := cmd.makeNotifyDestinations(nil)
			if tt.wantErr {
				require.EqualError(t, err, "admin email notifications are on, but --admin.shared.email (ADMIN_SHARED_EMAIL) "+
					"has no address, so no admin is notified by email")
			} else {
				require.NoError(t, err)
			}
			require.Len(t, destinations, 1)
			e, ok := destinations[0].(*notify.Email)
			require.True(t, ok, "email destination, got %T", destinations[0])
			assert.Equal(t, tt.wantAdmins, e.AdminEmails, "admin copies go to the configured addresses only")
		})
	}

	t.Run("user notifications only", func(t *testing.T) {
		cmd := ServerCommand{}
		cmd.Notify.Users = []string{"email"}
		cmd.Notify.Email.From = "notify@example.com"
		_, err := cmd.makeNotifyDestinations(nil)
		require.NoError(t, err, "no admin address is needed without admin email notifications")
	})
}

// TestServerCommand_makeNotifyDestinationsAvatarURLs covers the pictures in notification emails: the email
// shows only avatars of this instance, so it must know the prefix the avatar proxy makes pictures with and
// the root route that pictures stored by older versions point to
func TestServerCommand_makeNotifyDestinationsAvatarURLs(t *testing.T) {
	cmd := ServerCommand{RemarkURL: "https://remark42.example.com/"} // a picture URL has no double slash
	cmd.Notify.Users = []string{"email"}
	cmd.Notify.Email.From = "notify@example.com"
	authenticator := cmd.getAuthenticator(nil, avatar.NewLocalFS(t.TempDir()), nil, nil, nil)

	destinations, err := cmd.makeNotifyDestinations(authenticator)
	require.NoError(t, err)
	require.Len(t, destinations, 1)
	e, ok := destinations[0].(*notify.Email)
	require.True(t, ok, "email destination, got %T", destinations[0])

	picture, err := authenticator.AvatarProxy().Put(token.User{ID: "anonymous_1", Name: "anon"}, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{
		strings.TrimSuffix(picture, path.Base(picture)), // where the avatar proxy makes pictures
		"https://remark42.example.com/avatar/",          // where pictures stored by older versions point
	}, e.AvatarURLs)

	// a host name that is not ASCII: the picture is stored through the URL sanitizer, which escapes the name
	cmd = ServerCommand{RemarkURL: "https://комменты.example.com"}
	cmd.Notify.Users = []string{"email"}
	cmd.Notify.Email.From = "notify@example.com"
	authenticator = cmd.getAuthenticator(nil, avatar.NewLocalFS(t.TempDir()), nil, nil, nil)
	destinations, err = cmd.makeNotifyDestinations(authenticator)
	require.NoError(t, err)
	require.Len(t, destinations, 1)
	e, ok = destinations[0].(*notify.Email)
	require.True(t, ok)
	picture, err = authenticator.AvatarProxy().Put(token.User{ID: "anonymous_1", Name: "anon"}, nil)
	require.NoError(t, err)
	c := store.Comment{User: store.User{ID: "anonymous_1", Name: "anon", Picture: picture}}
	c.Sanitize()
	require.NotEqual(t, picture, c.User.Picture, "the stored picture has the host name escaped")
	assert.Contains(t, e.AvatarURLs, strings.TrimSuffix(picture, path.Base(picture)), "the picture as the proxy makes it")
	assert.Contains(t, e.AvatarURLs, strings.TrimSuffix(c.User.Picture, path.Base(c.User.Picture)), "the picture as stored")
}

// TestServerCommand_makeNotifyDestinationsFromMissing covers email notifications without a sender: the
// mail library refuses to send a mail without one, so no email destination is set up, while the others are
func TestServerCommand_makeNotifyDestinationsFromMissing(t *testing.T) {
	for _, from := range []string{"", " "} {
		t.Run(fmt.Sprintf("from %q", from), func(t *testing.T) {
			cmd := ServerCommand{}
			cmd.Notify.Admins = []string{"slack", "email"}
			cmd.Notify.Users = []string{"email"}
			cmd.Admin.Shared.Email = []string{"admin@example.com"}
			cmd.Notify.Email.From = from

			destinations, err := cmd.makeNotifyDestinations(nil)
			require.NoError(t, err, "the missing sender is reported by checkEmailSenders")
			require.Len(t, destinations, 1)
			assert.IsType(t, &notify.Slack{}, destinations[0], "slack is set up without the email destination")
			assert.False(t, hasEmailDestination(destinations))
		})
	}

	t.Run("no sender and no admin address", func(t *testing.T) {
		cmd := ServerCommand{}
		cmd.Notify.Admins = []string{"email"}
		destinations, err := cmd.makeNotifyDestinations(nil)
		require.EqualError(t, err, "admin email notifications are on, but --admin.shared.email (ADMIN_SHARED_EMAIL) "+
			"has no address, so no admin is notified by email", "the missing address is reported along with the sender")
		assert.Empty(t, destinations)
	})

	t.Run("from set", func(t *testing.T) {
		cmd := ServerCommand{}
		cmd.Notify.Users = []string{"email"}
		cmd.Notify.Email.From = `"Remark42" <notify@example.com>`
		destinations, err := cmd.makeNotifyDestinations(nil)
		require.NoError(t, err)
		assert.True(t, hasEmailDestination(destinations))
	})
}

// TestServerApp_EmailSubscriptionNeedsSender covers what the widget is told: it offers readers an email
// subscription only when email notifications are set up, as the verification mail can't go out otherwise
func TestServerApp_EmailSubscriptionNeedsSender(t *testing.T) {
	app := startServerApp(t, nil)
	assert.True(t, app.restSrv.EmailNotifications, "a sender is set in the shared setup")

	app = startServerApp(t, func(o ServerCommand) ServerCommand {
		o.Notify.Email.From = ""
		return o
	})
	assert.False(t, app.restSrv.EmailNotifications, "no subscription without a sender")
}

// TestServerApp_MailReachesStoredAddress sends a reply notification through the notify library to an SMTP
// server and checks the address each mail goes to. The library percent-decodes the recipients of a mailto
// destination, so an address stored with a % in it reaches that address only when it is escaped for it.
func TestServerApp_MailReachesStoredAddress(t *testing.T) {
	smtpSrv := testserver.StartSMTP(t) // before the app, so it is closed after the app stops
	app := startServerApp(t, func(o ServerCommand) ServerCommand {
		o.SMTP.Host, o.SMTP.Port = "127.0.0.1", smtpSrv.Port
		o.SMTP.Username, o.SMTP.Password = "", "" // the capture server offers no AUTH
		o.Notify.Admins = nil
		return o
	})

	// thread a <- b <- c <- d <- e <- f, the authors of a to e subscribed, f's reply is the one notified about
	locator := store.Locator{SiteID: "remark", URL: "https://example.org/post"}
	parentID := ""
	var last store.Comment
	for _, userID := range []string{"email_a", "email_b", "email_c", "email_d", "email_e", "email_f"} {
		id, err := app.restSrv.DataService.Create(store.Comment{Locator: locator, ParentID: parentID, PostTitle: "post",
			Text: "comment of " + userID, User: store.User{ID: userID, Name: userID}})
		require.NoError(t, err)
		last, err = app.restSrv.DataService.Get(locator, id, store.User{})
		require.NoError(t, err)
		parentID = id
	}
	addresses := map[string]string{"email_a": "a%2Btag@example.org", "email_b": "b+tag@example.org", "email_c": "c&co=x%20@example.org",
		"email_d": "d@[IPv6:2001:db8::1]", "email_e": "/e@example.org"}
	for user, address := range addresses {
		_, err := app.restSrv.DataService.SetUserEmail("remark", user, address)
		require.NoError(t, err)
	}

	app.restSrv.NotifyService.Submit(notify.Request{Comment: last})
	require.Eventually(t, func() bool { return len(smtpSrv.Messages()) == len(addresses) }, serverStartTimeout, serverStartPoll,
		"mail to a, b, c, d and e")
	var to []string
	for _, m := range smtpSrv.Messages() {
		to = append(to, m.To...)
	}
	assert.ElementsMatch(t, []string{"a%2Btag@example.org", "b+tag@example.org", "c&co=x%20@example.org", "d@[IPv6:2001:db8::1]",
		"/e@example.org"}, to,
		"each mail goes to the address as stored")
}

func TestServerCommand_makeTelegramNotifyNoChannel(t *testing.T) {
	cmd := ServerCommand{}
	cmd.Notify.Admins = []string{"telegram"}
	cmd.Telegram.Token = "token"
	_, err := cmd.makeTelegramNotify()
	require.EqualError(t, err, "--notify.telegram.chan (NOTIFY_TELEGRAM_CHAN) must be set for admin notifications to work",
		"the error names a flag that exists")
}

func TestServerCommand_makeNotifyServiceTelegram(t *testing.T) {
	tbl := []struct {
		name          string
		users, admins []string
		used          bool
	}{
		{name: "sign-in only"},
		{name: "users", users: []string{"telegram"}, used: true},
		{name: "admins", admins: []string{"telegram"}, used: true},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			s := ServerCommand{}
			s.Notify.Users, s.Notify.Admins = tt.users, tt.admins
			srv := s.makeNotifyService(nil, nil, &notify.Telegram{})
			t.Cleanup(srv.Close)
			assert.Equal(t, tt.used, srv != notify.NopService, "notifications go to Telegram")
		})
	}
}

// TestServerApp_UnsubscribeTokenIsNotALogin covers the token in unsubscribe links: it names the user
// and their email, is signed with the shared secret and is valid for a century, so the email login
// must not accept it in place of a confirmation token it issued itself.
func TestServerApp_UnsubscribeTokenIsNotALogin(t *testing.T) {
	app := startServerApp(t, func(o ServerCommand) ServerCommand {
		o.Admin.Shared.Email = []string{"admin@example.org"} // admin email notifications are on in the shared setup
		return o
	})
	port := app.Port

	destinations, err := app.makeNotifyDestinations(app.restSrv.Authenticator)
	require.NoError(t, err)
	var tkn string
	for _, d := range destinations {
		if e, ok := d.(*notify.Email); ok {
			tkn, err = e.TokenGenFn("email_user1", "user1@example.org", "remark")
			require.NoError(t, err)
		}
	}
	require.NotEmpty(t, tkn, "email notifications are configured, so unsubscribe links carry a token")

	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	resp := getRetryThrottled(t, &client, fmt.Sprintf("http://localhost:%d/auth/email/login?token=%s", port, tkn))
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusForbidden, resp.StatusCode, "an unsubscribe token is not a login, %s", body)
	for _, c := range resp.Cookies() {
		assert.NotEqual(t, "JWT", c.Name, "no session from an unsubscribe token")
	}
}

// TestServerApp_UnsubscribeLinkPerRecipient follows a reply notification from the notifier through the
// mail sent to every subscriber up the thread to the unsubscribe link in it. A reply reaches the authors
// of all the comments above it, so each mail's link must name its own recipient, or the handler finds
// another user's address in it and refuses to unsubscribe anyone. The site id has a character that means
// something else in an address, and the handler compares the site of the link with the one of its token.
func TestServerApp_UnsubscribeLinkPerRecipient(t *testing.T) {
	const siteID = "news+eu"
	smtpSrv := testserver.StartSMTP(t) // before the app, so it is closed after the app stops
	app := startServerApp(t, func(o ServerCommand) ServerCommand {
		o.SMTP.Host, o.SMTP.Port = "127.0.0.1", smtpSrv.Port
		o.SMTP.Username, o.SMTP.Password = "", "" // the capture server offers no AUTH
		o.Admin.Shared.Email = []string{"admin@example.org"}
		o.Sites = []string{siteID}
		return o
	})

	// thread a <- b <- c, the authors of a and b subscribed, c's reply is the one notified about
	locator := store.Locator{SiteID: siteID, URL: "https://example.org/post"}
	create := func(userID, parentID string) store.Comment {
		id, err := app.restSrv.DataService.Create(store.Comment{Locator: locator, ParentID: parentID, PostTitle: "post",
			Text: "comment of " + userID, User: store.User{ID: userID, Name: userID}})
		require.NoError(t, err)
		c, err := app.restSrv.DataService.Get(locator, id, store.User{})
		require.NoError(t, err)
		return c
	}
	a := create("email_a", "")
	b := create("email_b", a.ID)
	c := create("email_c", b.ID)
	for user, address := range map[string]string{"email_a": "a@example.org", "email_b": "b@example.org"} {
		_, err := app.restSrv.DataService.SetUserEmail(siteID, user, address)
		require.NoError(t, err)
	}

	app.restSrv.NotifyService.Submit(notify.Request{Comment: c})
	require.Eventually(t, func() bool { return len(smtpSrv.Messages()) == 3 }, serverStartTimeout, serverStartPoll,
		"mail to a, b and the admin")

	links := map[string]string{}
	for _, m := range smtpSrv.Messages() {
		require.Len(t, m.To, 1, "one recipient per mail")
		header, body := readMail(t, m.Data)
		if m.To[0] == "admin@example.org" {
			assert.Empty(t, header.Get("List-Unsubscribe"), "no unsubscribe header in the admin's mail")
			assert.NotContains(t, body, "unsubscribe.html", "no unsubscribe link in the admin's mail")
			continue
		}
		link := strings.TrimSuffix(strings.TrimPrefix(header.Get("List-Unsubscribe"), "<"), ">")
		require.NotEmpty(t, link, "unsubscribe header in the mail to %s", m.To[0])
		assert.Contains(t, body, `href="`+link+`"`, "the link in the text of the mail to %s is the one in its header", m.To[0])
		links[m.To[0]] = link
	}
	require.Len(t, links, 2, "mail to a and b, none to c, who wrote the reply")

	// each link names its own recipient
	handshake := func(link string) string {
		u, err := url.Parse(link)
		require.NoError(t, err)
		claims, err := app.restSrv.Authenticator.TokenService().Parse(u.Query().Get("tkn"))
		require.NoError(t, err)
		require.NotNil(t, claims.Handshake)
		return claims.Handshake.ID
	}
	assert.Equal(t, "email_a::a@example.org", handshake(links["a@example.org"]), "a's link names a")
	assert.Equal(t, "email_b::b@example.org", handshake(links["b@example.org"]), "b's link names b")

	client := http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	local := func(link string) string { // the links point at the configured remark URL, the test server is local
		u, err := url.Parse(link)
		require.NoError(t, err)
		return fmt.Sprintf("http://localhost:%d%s", app.Port, u.RequestURI())
	}
	email := func(user string) string {
		address, err := app.restSrv.DataService.GetUserEmail(siteID, user)
		require.NoError(t, err)
		return address
	}

	// a, who wrote the root comment, follows the link from the mail and is unsubscribed, b is not
	resp, err := client.Get(local(links["a@example.org"]))
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusOK, resp.StatusCode, "a's link unsubscribes a: %s", body)
	assert.Empty(t, email("email_a"), "a unsubscribed")
	assert.Equal(t, "b@example.org", email("email_b"), "b still subscribed")

	// b, the direct parent, unsubscribes the way a mail client does it from the header, with a one-click POST
	resp, err = client.Post(local(links["b@example.org"]), "application/x-www-form-urlencoded",
		strings.NewReader("List-Unsubscribe=One-Click"))
	require.NoError(t, err)
	body, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusOK, resp.StatusCode, "b's link unsubscribes b: %s", body)
	assert.Empty(t, email("email_b"), "b unsubscribed")
}

// readMail returns the headers of a mail as sent and its text, decoded from quoted-printable and HTML
func readMail(t *testing.T, data []byte) (header mail.Header, text string) {
	t.Helper()
	m, err := mail.ReadMessage(bytes.NewReader(data))
	require.NoError(t, err)
	body, err := io.ReadAll(quotedprintable.NewReader(m.Body))
	require.NoError(t, err)
	return m.Header, html.UnescapeString(string(body))
}
