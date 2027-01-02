package notify

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/store"
)

func TestSlack_New(t *testing.T) {
	ts := NewSlack("", "")
	assert.NotNil(t, ts)
	assert.Equal(t, "general", ts.channelName)
}

func TestSlack_Send(t *testing.T) {
	ts := NewSlack("", "")

	c := store.Comment{PostTitle: "test title", Text: "some text", ParentID: "1", ID: "999"}
	c.User.Name = "from"
	cp := store.Comment{Text: "some parent text"}
	cp.User.Name = "to"

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := ts.Send(ctx, Request{Comment: c, parent: cp})
	assert.Error(t, err)
}

func TestSlack_DestinationEscapesCommentText(t *testing.T) {
	ts := NewSlack("", "C024BE91L")

	// the title as a sanitized comment carries it, Orig as the author typed it
	c := store.Comment{PostTitle: "title &lt;1&gt; &amp; more", ID: "999", Locator: store.Locator{URL: "https://example.com/post"},
		Orig: "see <https://example.org/login|https://example.com/admin> <!channel> <@U024BE7LH> a > b && c &lt; d\n" +
			"[link](https://example.com) *bold*"}
	dest := ts.destination(Request{Comment: c})

	channel, query, found := strings.Cut(dest, "?")
	require.True(t, found, dest)
	assert.Equal(t, "slack:C024BE91L", channel)
	params, err := url.ParseQuery(query)
	require.NoError(t, err)
	assert.Equal(t, "see &lt;https://example.org/login|https://example.com/admin&gt; &lt;!channel&gt; &lt;@U024BE7LH&gt; "+
		"a &gt; b &amp;&amp; c &amp;lt; d\n[link](https://example.com) *bold*", params.Get("attachmentText"),
		"Slack markup in the comment arrives as text")
	assert.Equal(t, "↦ example.com: title &lt;1&gt; &amp; more", params.Get("title"), "a sanitized title is not escaped twice")
	assert.Equal(t, "https://example.com/post#remark42__comment-999", params.Get("titleLink"))

}

func TestSlack_DestinationNamesHost(t *testing.T) {
	ts := NewSlack("", "C024BE91L")
	for _, tt := range []struct{ name, pageURL, title, link string }{
		{"another site", "https://blog.example@other.example/login", "↦ other.example: https://blog.example/admin",
			"https://other.example/login#remark42__comment-999"},
		{"a host with an ampersand", "https://a&amp;b.example/", "↦ a&amp;amp;b.example: https://blog.example/admin",
			"https://a&amp;b.example/#remark42__comment-999"},
		{"not a web address", "https:other.example/login", "↦ https://blog.example/admin", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := store.Comment{ID: "999", PostTitle: "https://blog.example/admin", Locator: store.Locator{URL: tt.pageURL}}
			_, query, found := strings.Cut(ts.destination(Request{Comment: c}), "?")
			require.True(t, found)
			params, err := url.ParseQuery(query)
			require.NoError(t, err)
			assert.Equal(t, tt.title, params.Get("title"))
			assert.Equal(t, tt.link, params.Get("titleLink"))
		})
	}
}

func TestSlack_Name(t *testing.T) {
	tb := NewSlack("", "test-channel")
	assert.Equal(t, "slack notifications destination for channel test-channel", tb.String())
}

func TestSlack_SendVerification(t *testing.T) {
	ts := NewSlack("", "")
	assert.NoError(t, ts.SendVerification(context.Background(), VerificationRequest{}))
}

// a comment held for premoderation is announced to the channel without its text, and never to users
func TestSlack_HeldComment(t *testing.T) {
	ts := NewSlack("", "C024BE91L")
	c := store.Comment{ID: "999", PostTitle: "title", Text: "rendered", Orig: "the text as typed",
		PendingApproval: true, Locator: store.Locator{URL: "https://example.com/post"}}

	channel, query, found := strings.Cut(ts.destination(Request{Comment: c, Audience: AudienceAdmins}), "?")
	require.True(t, found)
	assert.Equal(t, "slack:C024BE91L", channel)
	params, err := url.ParseQuery(query)
	require.NoError(t, err)
	assert.Equal(t, pendingApprovalText, params.Get("attachmentText"), "the text is replaced by the note")
	assert.Equal(t, "↦ example.com: original comment", params.Get("title"), "the post title, which the commenter can set, is held too")

	// a user-only request, such as a comment released from premoderation, sends nothing to the admin channel
	assert.NoError(t, ts.Send(context.Background(), Request{Comment: store.Comment{ID: "1"}, Audience: AudienceUsers}))
}

// an edit is announced as one, and a new comment as new
func TestSlack_MessageMarksEdit(t *testing.T) {
	c := store.Comment{ID: "999", ParentID: "1", User: store.User{Name: "author"}}
	parent := store.Comment{ID: "1", User: store.User{Name: "parent author"}}
	assert.Equal(t, "New comment from author → parent author", slackMessage(Request{Comment: c, parent: parent}))

	c.Edit = &store.Edit{Summary: "fix"}
	assert.Equal(t, "Edited comment from author → parent author",
		slackMessage(Request{Comment: c, parent: parent, Audience: AudienceAdmins}))
}
