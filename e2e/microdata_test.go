//go:build e2e

package e2e

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMicrodata_CommentsAreSchemaOrgItemsNestedByReply covers the schema.org microdata on the
// comments: each one is a Comment with its author's name, the time it was written, its address and
// its text. A reply stands beside the comment it answers, so the comment answered lists its replies
// by id and the reply is one of its comments; a folded thread lists none, since it draws none
func TestMicrodata_CommentsAreSchemaOrgItemsNestedByReply(t *testing.T) {
	t.Parallel()

	page := newPage(t)
	frame := openThread(t, page)
	reader := anonName("microdata")
	signInAnon(t, page, frame, reader)
	parent := "a comment described as an item " + runID
	postComment(t, frame, parent)
	require.NoError(t, actions(frame, parent).Locator(`button:has-text("Reply")`).Click())
	reply := "a reply nested in its item " + runID
	submitForm(t, replyForm(t, frame), reply)
	waitVisible(t, comment(frame, reply))

	attr := func(sel, name string) string {
		t.Helper()
		v, err := comment(frame, parent).Locator(sel).First().GetAttribute(name)
		require.NoError(t, err)
		return v
	}
	parentID, err := comment(frame, parent).GetAttribute("id")
	require.NoError(t, err)
	replyID, err := comment(frame, reply).GetAttribute("id")
	require.NoError(t, err)

	item, err := comment(frame, parent).Evaluate(`el => ({
		scope: el.hasAttribute('itemscope'), type: el.getAttribute('itemtype'), prop: el.getAttribute('itemprop'),
		ref: el.getAttribute('itemref'),
	})`, nil)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"scope": true, "type": "https://schema.org/Comment", "prop": nil, "ref": replyID}, item,
		"the comment is not a top-level Comment listing its reply")

	assert.Equal(t, "https://schema.org/Person", attr(`[itemprop="author"]`, "itemtype"), "the author is not a Person")
	name, err := comment(frame, parent).Locator(`[itemprop="author"] [itemprop="name"]`).TextContent()
	require.NoError(t, err)
	assert.Equal(t, reader, name, "the author's name is not the reader's")
	assert.NotEmpty(t, attr(`time[itemprop="dateCreated"]`, "datetime"), "the time written has no machine-readable value")
	assert.Contains(t, attr(`a[itemprop="url"]`, "href"), "#"+parentID, "the address is not the comment's own")
	text, err := comment(frame, parent).Locator(`[itemprop="text"]`).TextContent()
	require.NoError(t, err)
	// the comment's HTML ends with a line break after its paragraph
	assert.Equal(t, parent, strings.TrimSpace(text), "the text property is not the comment's text")

	prop, err := comment(frame, reply).GetAttribute("itemprop")
	require.NoError(t, err)
	assert.Equal(t, "comment", prop, "the reply is not one of the comments of the comment it answers")

	toggle := frame.Locator(`[role="listitem"]:has(> article#` + parentID + `) > button[aria-expanded]`)
	require.NoError(t, toggle.Click())
	eventually(t, waitTimeout, "the folded comment still lists the replies it no longer draws", func() bool {
		// by id: a folded comment shows no text to find it by
		v, gerr := frame.Locator("#"+parentID).Evaluate(`el => el.getAttribute('itemref')`, nil)
		return gerr == nil && v == nil
	})
}
