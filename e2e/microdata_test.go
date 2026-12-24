//go:build e2e

package e2e

import (
	"fmt"
	"net/http"
	neturl "net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMicrodata_CommentsAreSchemaOrgItemsNestedByReply covers the schema.org microdata on the
// comments: each one is a Comment with its author's name, the time it was written, its address and
// its text. A reply stands beside the comment it answers, so the comment answered lists its replies
// by id and the reply is one of its comments; a folded thread lists none, since it draws none. The
// comment at the top is one of the comments of the page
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
	assert.Equal(t, map[string]any{"scope": true, "type": "https://schema.org/Comment", "prop": "comment", "ref": replyID}, item,
		"the comment is not a Comment listing its reply")
	waitPageItem(t, frame, "with a comment and its reply", parentID)
	address, err := frame.Locator(pageItemSel + ` > link[itemprop="url"]`).GetAttribute("href")
	require.NoError(t, err)
	assert.Equal(t, threadURL(t), address, "the page's item does not have the address of the page")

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

// TestMicrodata_PageItemNamesTheCommentsNoCommentNames covers the item of the page the comments are
// on, without which a search engine takes them for the posts of a forum. It names the comments at
// the top of the threads and the replies to a comment that is not described, here a deleted one, and
// it follows what is drawn: a fold, and the threads Show more adds. With no comment described there
// is no such item
func TestMicrodata_PageItemNamesTheCommentsNoCommentNames(t *testing.T) {
	t.Parallel()

	url := threadURL(t)
	deleted := seedComment(t, url, "deleted "+runID, "")
	reply := seedComment(t, url, "reply to deleted "+runID, deleted)
	seedComment(t, url, "reply to the reply "+runID, reply)
	last := seedComment(t, url, "last "+runID, "")
	seedComment(t, url, "reply to last "+runID, last)
	req, err := http.NewRequest(http.MethodDelete,
		probeURL+"/api/v1/admin/comment/"+deleted+"?site=remark&url="+neturl.QueryEscape(url), http.NoBody)
	require.NoError(t, err)
	req.SetBasicAuth("admin", "password")
	resp, err := probeClient.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode, "could not delete the comment")

	const prefix = "remark42__comment-"
	page := newPage(t)
	stubSignedOut(t, page)
	embedConfig(t, page, map[string]any{"url": url, "default_sort": sortOldestFirst, "max_shown_comments": 1})
	frame := widget(t, page)
	waitPageItem(t, frame, "with the first thread drawn", prefix+reply)

	toggle := func(id string) {
		t.Helper()
		require.NoError(t, frame.Locator(`[role="listitem"]:has(> article#`+prefix+id+`) > button[aria-expanded]`).Click())
	}
	toggle(reply)
	waitPageItem(t, frame, "with the reply folded", prefix+reply)
	toggle(deleted)
	waitPageItem(t, frame, "with only the deleted comment drawn")
	toggle(deleted)
	waitPageItem(t, frame, "with the deleted comment unfolded", prefix+reply)

	more := frame.GetByRole(*playwright.AriaRoleButton, playwright.FrameLocatorGetByRoleOptions{Name: "Show more"})
	require.NoError(t, more.Click())
	waitPageItem(t, frame, "with every thread drawn", prefix+reply, prefix+last)
}

const pageItemSel = `[itemscope][itemtype="https://schema.org/WebPage"]`

// waitPageItem waits until the page's item names these comments and no others, or until there is no
// such item when none is given. Whatever it names, each comment described has to be named once by the
// items on the page, and each name has to stand for a comment there
func waitPageItem(t *testing.T, frame playwright.FrameLocator, when string, want ...string) {
	t.Helper()
	pages := []any{}
	if len(want) > 0 {
		pages = append(pages, strings.Join(want, " "))
	}
	expected := map[string]any{"pages": pages, "notNamedOnce": []any{}, "notDrawn": []any{}}
	eventually(t, waitTimeout, fmt.Sprintf("%s: the items on the page are not %v", when, expected), func() bool {
		got, err := frame.Locator("body").Evaluate(`(body, pageItem) => {
			const described = [...body.querySelectorAll('[itemscope][itemtype="https://schema.org/Comment"]')];
			const named = [...body.querySelectorAll('[itemref]')].flatMap(el => el.getAttribute('itemref').split(' '));
			return {
				pages: [...body.querySelectorAll(pageItem)].map(el => el.getAttribute('itemref')),
				notNamedOnce: described.map(el => el.id).filter(id => named.filter(n => n === id).length !== 1),
				notDrawn: named.filter(id => !document.getElementById(id)),
			};
		}`, pageItemSel)
		return err == nil && reflect.DeepEqual(got, expected)
	})
}
