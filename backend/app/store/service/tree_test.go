package service

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/store"
)

func TestMakeTree(t *testing.T) {
	loc := store.Locator{URL: "url", SiteID: "site"}
	ts := func(minute, second int) time.Time { return time.Date(2017, 12, 25, 19, minute, second, 0, time.UTC) }

	// unsorted by purpose
	comments := []store.Comment{
		{Locator: loc, ID: "14", ParentID: "1", Timestamp: ts(46, 14)},
		{Locator: loc, ID: "1", Timestamp: ts(46, 1)},
		{Locator: loc, ID: "2", Timestamp: ts(47, 2)},
		{Locator: loc, ID: "11", ParentID: "1", Timestamp: ts(46, 11)},
		{Locator: loc, ID: "13", ParentID: "1", Timestamp: ts(46, 13)},
		{Locator: loc, ID: "12", ParentID: "1", Timestamp: ts(46, 12)},
		{Locator: loc, ID: "131", ParentID: "13", Timestamp: ts(46, 31)},
		{Locator: loc, ID: "132", ParentID: "13", Timestamp: ts(46, 32)},
		{Locator: loc, ID: "21", ParentID: "2", Timestamp: ts(47, 21)},
		{Locator: loc, ID: "22", ParentID: "2", Timestamp: ts(47, 22)},
		{Locator: loc, ID: "4", Timestamp: ts(47, 22)},
		{Locator: loc, ID: "3", Timestamp: ts(47, 22)},
		{Locator: loc, ID: "5", Deleted: true},
		{Locator: loc, ID: "6", Deleted: true},
		{Locator: loc, ID: "61", ParentID: "6", Deleted: true},
		{Locator: loc, ID: "62", ParentID: "6", Deleted: true},
		{Locator: loc, ID: "611", ParentID: "61", Deleted: true},
	}

	res := MakeTree(comments, "time", 0, "", nonAdminUser, false)
	resJSON, err := json.Marshal(&res)
	require.NoError(t, err)

	expJSON := mustLoadJSONFile(t, "testdata/tree.json")
	assert.Equal(t, expJSON, resJSON)

	res = MakeTree([]store.Comment{}, "time", 0, "", nonAdminUser, false)
	assert.Equal(t, &Tree{}, res)
}

func TestMakeEmptySubtree(t *testing.T) {
	loc := store.Locator{URL: "url", SiteID: "site"}
	ts := func(minute, second int) time.Time { return time.Date(2017, 12, 25, 19, minute, second, 0, time.UTC) }

	// unsorted by purpose
	comments := []store.Comment{
		{Locator: loc, ID: "1", Timestamp: ts(46, 1)},
		{Locator: loc, ID: "11", ParentID: "1", Timestamp: ts(46, 11)},
		{Locator: loc, ID: "111", ParentID: "11", Timestamp: ts(46, 12)},
		{Locator: loc, ID: "112", ParentID: "11", Deleted: true}, // subtree deleted
		{Locator: loc, ID: "1121", ParentID: "112", Deleted: true},
		{Locator: loc, ID: "1122", ParentID: "112", Deleted: true},
		{Locator: loc, ID: "12", ParentID: "12", Deleted: true}, // subcomment deleted

		{Locator: loc, ID: "2", Timestamp: ts(47, 1)},
		{Locator: loc, ID: "21", ParentID: "2", Deleted: true}, // subtree deleted
		{Locator: loc, ID: "211", ParentID: "21", Deleted: true},
		{Locator: loc, ID: "212", ParentID: "21", Deleted: true},
		{Locator: loc, ID: "22", ParentID: "2", Timestamp: ts(47, 2)},
		{Locator: loc, ID: "221", ParentID: "22", Timestamp: ts(47, 3)},
		{Locator: loc, ID: "222", ParentID: "22", Timestamp: ts(47, 4)},
		{Locator: loc, ID: "223", ParentID: "22", Deleted: true},
		{Locator: loc, ID: "224", ParentID: "22", Deleted: true},
		{Locator: loc, ID: "2241", ParentID: "223", Timestamp: ts(47, 5)},
		{Locator: loc, ID: "3", Timestamp: ts(48, 1), Deleted: true}, // deleted top level
	}

	res := MakeTree(comments, "time", 0, "", nonAdminUser, false)
	resJSON, err := json.Marshal(&res)
	require.NoError(t, err)
	t.Log(string(resJSON))

	expJSON := mustLoadJSONFile(t, "testdata/tree_del.json")
	assert.Equal(t, string(expJSON), string(resJSON))
}

func TestTreeSortNodes(t *testing.T) {
	// unsorted by purpose
	comments := []store.Comment{
		{ID: "14", ParentID: "1", Timestamp: time.Date(2017, 12, 25, 19, 46, 14, 0, time.UTC)},
		{ID: "132", ParentID: "13", Timestamp: time.Date(2017, 12, 25, 19, 46, 32, 0, time.UTC)},
		{ID: "1", Timestamp: time.Date(2017, 12, 25, 19, 46, 1, 0, time.UTC), Score: 2, Controversy: 10},
		{ID: "2", Timestamp: time.Date(2017, 12, 25, 19, 47, 2, 0, time.UTC), Score: 3, Controversy: 5},
		{ID: "11", ParentID: "1", Timestamp: time.Date(2017, 12, 25, 19, 46, 11, 0, time.UTC)},
		{ID: "13", ParentID: "1", Timestamp: time.Date(2017, 12, 25, 19, 46, 13, 0, time.UTC)},
		{ID: "12", ParentID: "1", Timestamp: time.Date(2017, 12, 25, 19, 46, 14, 0, time.UTC)},
		{ID: "131", ParentID: "13", Timestamp: time.Date(2017, 12, 25, 19, 50, 31, 0, time.UTC)},
		{ID: "21", ParentID: "2", Timestamp: time.Date(2017, 12, 25, 19, 47, 21, 0, time.UTC)},
		{ID: "22", ParentID: "2", Timestamp: time.Date(2017, 12, 25, 19, 47, 22, 0, time.UTC)},
		{ID: "4", Timestamp: time.Date(2017, 12, 25, 19, 47, 22, 0, time.UTC), Score: -2, Controversy: 7},
		{ID: "19", ParentID: "4", Timestamp: time.Date(2019, 12, 25, 19, 46, 14, 0, time.UTC), Deleted: true},
		{ID: "3", Timestamp: time.Date(2017, 12, 25, 19, 47, 22, 100, time.UTC)},
		{ID: "6", Timestamp: time.Date(2017, 12, 25, 19, 47, 22, 200, time.UTC)},
		{ID: "5", Deleted: true, Timestamp: time.Date(2017, 12, 25, 19, 47, 22, 150, time.UTC)},
	}

	res := MakeTree(comments, "+active", 0, "", nonAdminUser, false)
	assert.Equal(t, "2", res.Nodes[0].Comment.ID)
	t.Log(res.Nodes[0].Comment.ID, res.Nodes[0].tsModified)

	res = MakeTree(comments, "-active", 0, "", nonAdminUser, false)
	t.Log(res.Nodes[0].Comment.ID, res.Nodes[0].tsModified)
	assert.Equal(t, "1", res.Nodes[0].Comment.ID)

	res = MakeTree(comments, "+time", 0, "", nonAdminUser, false)
	t.Log(res.Nodes[0].Comment.ID, res.Nodes[0].tsModified)
	assert.Equal(t, "1", res.Nodes[0].Comment.ID)

	res = MakeTree(comments, "-time", 0, "", nonAdminUser, false)
	assert.Equal(t, "6", res.Nodes[0].Comment.ID)

	res = MakeTree(comments, "score", 0, "", nonAdminUser, false)
	assert.Equal(t, "4", res.Nodes[0].Comment.ID)
	assert.Equal(t, "3", res.Nodes[1].Comment.ID)
	assert.Equal(t, "6", res.Nodes[2].Comment.ID)
	assert.Equal(t, "1", res.Nodes[3].Comment.ID)

	res = MakeTree(comments, "+score", 0, "", nonAdminUser, false)
	assert.Equal(t, "4", res.Nodes[0].Comment.ID)

	res = MakeTree(comments, "-score", 0, "", nonAdminUser, false)
	assert.Equal(t, "2", res.Nodes[0].Comment.ID)
	assert.Equal(t, "1", res.Nodes[1].Comment.ID)
	assert.Equal(t, "3", res.Nodes[2].Comment.ID)
	assert.Equal(t, "6", res.Nodes[3].Comment.ID)

	res = MakeTree(comments, "+controversy", 0, "", nonAdminUser, false)
	assert.Equal(t, "3", res.Nodes[0].Comment.ID)
	assert.Equal(t, "6", res.Nodes[1].Comment.ID)
	assert.Equal(t, "2", res.Nodes[2].Comment.ID)
	assert.Equal(t, "4", res.Nodes[3].Comment.ID)
	assert.Equal(t, "1", res.Nodes[4].Comment.ID)

	res = MakeTree(comments, "-controversy", 0, "", nonAdminUser, false)
	assert.Equal(t, "1", res.Nodes[0].Comment.ID)
	assert.Equal(t, "4", res.Nodes[1].Comment.ID)
	assert.Equal(t, "2", res.Nodes[2].Comment.ID)
	assert.Equal(t, "3", res.Nodes[3].Comment.ID)

	res = MakeTree(comments, "undefined", 0, "", nonAdminUser, false)
	t.Log(res.Nodes[0].Comment.ID, res.Nodes[0].tsModified)
	assert.Equal(t, "1", res.Nodes[0].Comment.ID)
}

func TestMakeTreeLimit(t *testing.T) {
	loc := store.Locator{URL: "url", SiteID: "site"}
	ts := func(sec int) time.Time { return time.Date(2017, 12, 25, 19, 0, sec, 0, time.UTC) }

	// tree with four top-level comments and subtree sizes 3, 2, 1, 3 (total 9):
	//   c1 -> c1a, c1b
	//   c2 -> c2a
	//   c3
	//   c4 -> c4a -> c4a1
	comments := []store.Comment{
		{Locator: loc, ID: "c1", Timestamp: ts(1)},
		{Locator: loc, ID: "c1a", ParentID: "c1", Timestamp: ts(11)},
		{Locator: loc, ID: "c1b", ParentID: "c1", Timestamp: ts(12)},
		{Locator: loc, ID: "c2", Timestamp: ts(2)},
		{Locator: loc, ID: "c2a", ParentID: "c2", Timestamp: ts(21)},
		{Locator: loc, ID: "c3", Timestamp: ts(3)},
		{Locator: loc, ID: "c4", Timestamp: ts(4)},
		{Locator: loc, ID: "c4a", ParentID: "c4", Timestamp: ts(41)},
		{Locator: loc, ID: "c4a1", ParentID: "c4a", Timestamp: ts(42)},
	}

	nodeIDs := func(nodes []*Node) []string {
		ids := make([]string, 0, len(nodes))
		for _, n := range nodes {
			ids = append(ids, n.Comment.ID)
		}
		return ids
	}

	tests := []struct {
		name      string
		limit     int
		offsetID  string
		wantNodes []string
		wantLeft  int
		wantLast  string
	}{
		{"no limit, no offset returns all", 0, "", []string{"c1", "c2", "c3", "c4"}, 0, ""},
		{"limit equals first subtree size", 3, "", []string{"c1"}, 6, "c1"},
		{"limit smaller than first subtree returns it whole", 2, "", []string{"c1"}, 6, "c1"},
		{"limit between first and second boundary stops after first", 4, "", []string{"c1"}, 6, "c1"},
		{"limit at exact two-subtree boundary includes both", 5, "", []string{"c1", "c2"}, 4, "c2"},
		{"limit reaches third subtree exactly", 6, "", []string{"c1", "c2", "c3"}, 3, "c3"},
		{"limit equal to total returns all", 9, "", []string{"c1", "c2", "c3", "c4"}, 0, "c4"},
		{"limit larger than total returns all", 100, "", []string{"c1", "c2", "c3", "c4"}, 0, "c4"},
		{"offset only, no limit slices remainder", 0, "c1", []string{"c2", "c3", "c4"}, 0, ""},
		{"offset at last node clears result", 0, "c4", []string{}, 0, ""},
		{"offset at last node with limit clears result", 5, "c4", []string{}, 0, ""},
		{"offset not found starts from beginning", 0, "missing", []string{"c1", "c2", "c3", "c4"}, 0, ""},
		{"offset plus limit returns single subtree", 2, "c1", []string{"c2"}, 4, "c2"},
		{"offset plus limit stops before last subtree", 3, "c2", []string{"c3"}, 3, "c3"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := MakeTree(comments, "+time", tc.limit, tc.offsetID, nonAdminUser, false)
			assert.Equal(t, tc.wantNodes, nodeIDs(res.Nodes), "top-level nodes")
			assert.Equal(t, tc.wantLeft, res.CountLeft(), "count left")
			assert.Equal(t, tc.wantLast, res.LastComment(), "last comment")
		})
	}
}

func TestCountReplies(t *testing.T) {
	loc := store.Locator{URL: "url", SiteID: "site"}
	ts := func(sec int) time.Time { return time.Date(2017, 12, 25, 19, 0, sec, 0, time.UTC) }
	comments := []store.Comment{
		{Locator: loc, ID: "c1", Timestamp: ts(1)},
		{Locator: loc, ID: "c1a", ParentID: "c1", Timestamp: ts(11)},
		{Locator: loc, ID: "c1b", ParentID: "c1", Timestamp: ts(12)},
		{Locator: loc, ID: "c4", Timestamp: ts(4)},
		{Locator: loc, ID: "c4a", ParentID: "c4", Timestamp: ts(41)},
		{Locator: loc, ID: "c4a1", ParentID: "c4a", Timestamp: ts(42)},
	}
	res := MakeTree(comments, "+time", 0, "", nonAdminUser, false)

	byID := map[string]*Node{}
	for _, n := range res.Nodes {
		byID[n.Comment.ID] = n
	}

	// guard presence and shape first so a regression in MakeTree fails with a clear
	// assertion instead of a nil-pointer panic on the map lookups below
	require.Contains(t, byID, "c1")
	require.Contains(t, byID, "c4")
	require.Len(t, byID["c1"].Replies, 2)
	require.Len(t, byID["c4"].Replies, 1)

	assert.Equal(t, 2, countReplies(byID["c1"]), "c1 has two direct replies, no nesting")
	assert.Equal(t, 2, countReplies(byID["c4"]), "c4 counts nested reply recursively")
	assert.Equal(t, 1, countReplies(byID["c4"].Replies[0]), "c4a has one nested reply")
	assert.Equal(t, 0, countReplies(byID["c1"].Replies[0]), "leaf reply has no replies")
}

func TestMakeTreePremodaration(t *testing.T) {
	loc := store.Locator{URL: "url", SiteID: "site"}
	ts := func(minute, second int) time.Time { return time.Date(2017, 12, 25, 19, minute, second, 0, time.UTC) }

	author := store.User{Admin: false, ID: "notTheViewer"}
	viewer := store.User{Admin: false, ID: "notTheAuthor"}
	var tests = []struct {
		name          string
		comments      []store.Comment
		expectedNodes int
		author        store.User
		viewer        store.User
		isAdmin       bool
	}{
		{
			// root
			//   - firstLevel A
			//   ---- secondLevel A
			//   ---- secondLevel B
			name:   "root its unapproved - simple case - premoderation active",
			viewer: viewer,
			comments: []store.Comment{
				{Locator: loc, ID: "1", User: author, Timestamp: ts(46, 1), Text: "rootComment", PendingApproval: true},
				{Locator: loc, ID: "2", User: author, ParentID: "1", Text: "firstLevel A", Timestamp: ts(46, 14), PendingApproval: false},
				{Locator: loc, ID: "3", User: author, ParentID: "2", Text: "secondLevel A", Timestamp: ts(47, 2), PendingApproval: false},
				{Locator: loc, ID: "4", User: author, ParentID: "2", Text: "secondLevel B", Timestamp: ts(47, 2), PendingApproval: false},
			},
			expectedNodes: 4, // the root is not hidden because it has comments
		},
		{
			// 	[1](pending)
			//  	|---- [2]  (approved)
			//    		|---- [3] (approved)
			//			|	|---- [4] (approved)
			//   		|	|---- [5] (approved)
			//   		|---- [6] (pending)
			name:   "root hidden, one comment beneath hidden as well - premoderation active",
			viewer: store.User{Admin: false, ID: "notTheAuthor"},
			comments: []store.Comment{
				{Locator: loc, ID: "1", User: author, Timestamp: ts(46, 1), Text: "[1]", PendingApproval: true},
				{Locator: loc, ID: "2", User: author, ParentID: "1", Text: "[2]", Timestamp: ts(46, 14), PendingApproval: false},
				{Locator: loc, ID: "3", User: author, ParentID: "2", Text: "[3]", Timestamp: ts(47, 2), PendingApproval: false},
				{Locator: loc, ID: "4", User: author, ParentID: "3", Text: "[4]", Timestamp: ts(47, 2), PendingApproval: false},
				{Locator: loc, ID: "5", User: author, ParentID: "3", Text: "[5]", Timestamp: ts(47, 2), PendingApproval: false},
				{Locator: loc, ID: "6", User: author, ParentID: "2", Text: "[6]", Timestamp: ts(47, 2), PendingApproval: true},
			},
			expectedNodes: 5, // [6] is hidden
		},
		{
			// 	[1](pending)
			//  	|---- [2]  (approved)
			//    		|---- [3] (pending)
			//			|	|---- [4] (approved)
			//   		|	|---- [5] (approved)
			//   		|---- [6] (pending)
			name:   "root hidden, top branch comment hidden - premoderation active",
			viewer: store.User{Admin: false, ID: "notTheAuthor"},
			comments: []store.Comment{
				{Locator: loc, ID: "1", Timestamp: ts(46, 1), Text: "[1]", PendingApproval: true}, // returned because it contains replies
				{Locator: loc, ID: "2", User: author, ParentID: "1", Text: "[2]", Timestamp: ts(46, 14), PendingApproval: false},
				{Locator: loc, ID: "3", User: author, ParentID: "2", Text: "[3]", Timestamp: ts(47, 2), PendingApproval: true}, // returned because it contains replies
				{Locator: loc, ID: "4", User: author, ParentID: "3", Text: "[4]", Timestamp: ts(47, 2), PendingApproval: false},
				{Locator: loc, ID: "5", User: author, ParentID: "3", Text: "[5]", Timestamp: ts(47, 2), PendingApproval: false},
				{Locator: loc, ID: "6", User: author, ParentID: "2", Text: "[6]", Timestamp: ts(47, 2), PendingApproval: true}, // skipped because it doen't contain replies
			},
			expectedNodes: 5, // [6] is hidden
		},
		{
			// 	[1](pending)
			//  	|---- [2]  (approved)
			//    		|---- [3] (pending)
			//			|	|---- [4] (approved)
			//   		|	|---- [5] (approved)
			//   		|---- [6] (pending)
			// 	[7](approved)
			//  	|---- [8]  (pending)
			name:   "2 roots one hidden - premoderation active",
			viewer: store.User{Admin: false, ID: "notTheAuthor"},
			comments: []store.Comment{
				{Locator: loc, ID: "1", Timestamp: ts(46, 1), Text: "[1]", PendingApproval: true}, // returned because it contains replies
				{Locator: loc, ID: "2", User: author, ParentID: "1", Text: "[2]", Timestamp: ts(46, 14), PendingApproval: false},
				{Locator: loc, ID: "3", User: author, ParentID: "2", Text: "[3]", Timestamp: ts(47, 2), PendingApproval: true}, // returned because it contains replies
				{Locator: loc, ID: "4", User: author, ParentID: "3", Text: "[4]", Timestamp: ts(47, 2), PendingApproval: false},
				{Locator: loc, ID: "5", User: author, ParentID: "3", Text: "[5]", Timestamp: ts(47, 2), PendingApproval: false},
				{Locator: loc, ID: "6", User: author, ParentID: "2", Text: "[6]", Timestamp: ts(47, 2), PendingApproval: true}, // skipped because it's unapproved leaf

				{Locator: loc, ID: "7", Text: "[7]", Timestamp: ts(47, 2), PendingApproval: false},
				{Locator: loc, ID: "8", User: author, ParentID: "7", Text: "[8]", Timestamp: ts(47, 2), PendingApproval: true}, // skipped because it's unapproved leaf
			},
			expectedNodes: 6, // [6] and [8] hidden
		},
		{
			// 	[1](pending)
			//  	|---- [2]  (approved)
			//    		|---- [3] (pending)
			//			|	|---- [4] (approved)
			//   		|	|---- [5] (approved)
			//   		|---- [6] (pending)
			// 	[7](pending)
			//  	|---- [8]  (pending)
			name:   "2 roots - one including comments - premoderation active",
			viewer: store.User{Admin: false, ID: "notTheAuthor"},
			comments: []store.Comment{
				{Locator: loc, ID: "1", Timestamp: ts(46, 1), Text: "[1]", PendingApproval: true}, // returned because it contains replies
				{Locator: loc, ID: "2", User: author, ParentID: "1", Text: "[2]", Timestamp: ts(46, 14), PendingApproval: false},
				{Locator: loc, ID: "3", User: author, ParentID: "2", Text: "[3]", Timestamp: ts(47, 2), PendingApproval: true}, // returned because it contains replies
				{Locator: loc, ID: "4", User: author, ParentID: "3", Text: "[4]", Timestamp: ts(47, 2), PendingApproval: false},
				{Locator: loc, ID: "5", User: author, ParentID: "3", Text: "[5]", Timestamp: ts(47, 2), PendingApproval: false},
				{Locator: loc, ID: "6", User: author, ParentID: "2", Text: "[6]", Timestamp: ts(47, 2), PendingApproval: true}, // skipped because it doen't contain replies

				{Locator: loc, ID: "7", Text: "[7]", Timestamp: ts(47, 2), PendingApproval: true},                              // skipped because it doen't contain replies
				{Locator: loc, ID: "8", User: author, ParentID: "7", Text: "[8]", Timestamp: ts(47, 2), PendingApproval: true}, // skipped because it doen't contain replies
			},
			expectedNodes: 5, // [6] [7] and [8] hidden
		},
		{
			// 	[1](pending)
			//  	|---- [2]  (pending)
			//    		|---- [3] (pending)
			//			|	|---- [4] (approved)
			//   		|	|---- [5] (approved)
			//   		|---- [6] (pending)
			// 	[7](pending)
			//  	|---- [8]  (pending)
			//  		|---- [9]  (approved)
			name:   "only leaves are approved - premoderation active ",
			viewer: store.User{Admin: false, ID: "notTheAuthor"},
			comments: []store.Comment{
				{Locator: loc, ID: "1", Timestamp: ts(46, 1), Text: "[1]", PendingApproval: true},                               // returned because it contains replies
				{Locator: loc, ID: "2", User: author, ParentID: "1", Text: "[2]", Timestamp: ts(46, 14), PendingApproval: true}, // returned because it contains replies
				{Locator: loc, ID: "3", User: author, ParentID: "2", Text: "[3]", Timestamp: ts(47, 2), PendingApproval: true},  // returned because it contains replies
				{Locator: loc, ID: "4", User: author, ParentID: "3", Text: "[4]", Timestamp: ts(47, 2), PendingApproval: false},
				{Locator: loc, ID: "5", User: author, ParentID: "3", Text: "[5]", Timestamp: ts(47, 2), PendingApproval: false},
				{Locator: loc, ID: "6", User: author, ParentID: "2", Text: "[6]", Timestamp: ts(47, 2), PendingApproval: true}, // skipped because it doen't contain replies

				{Locator: loc, ID: "7", Text: "[7]", Timestamp: ts(47, 2), PendingApproval: true},                              // returned because 2 levels below it contains a comment
				{Locator: loc, ID: "8", User: author, ParentID: "7", Text: "[8]", Timestamp: ts(47, 2), PendingApproval: true}, // returned because 2 levels below it contains a comment
				{Locator: loc, ID: "9", User: author, ParentID: "8", Text: "[9]", Timestamp: ts(47, 2), PendingApproval: false},
			},
			expectedNodes: 8, // [6] skipped
		},
		{
			// 	[1](pending)
			//  	|---- [2]  (approved)
			//    		|---- [3] (pending)
			//			|	|---- [4] (approved)
			//   		|	|---- [5] (approved)
			//   		|---- [6] (pending)
			// 	[7](pending)
			//  	|---- [8]  (pending)
			name:   "2 roots - one entirely pending - held whatever the premoderation mode",
			viewer: store.User{Admin: false, ID: "notTheAuthor"},
			comments: []store.Comment{
				{Locator: loc, ID: "1", Timestamp: ts(46, 1), Text: "[1]", PendingApproval: true},
				{Locator: loc, ID: "2", User: author, ParentID: "1", Text: "[2]", Timestamp: ts(46, 14), PendingApproval: false},
				{Locator: loc, ID: "3", User: author, ParentID: "2", Text: "[3]", Timestamp: ts(47, 2), PendingApproval: true},
				{Locator: loc, ID: "4", User: author, ParentID: "3", Text: "[4]", Timestamp: ts(47, 2), PendingApproval: false},
				{Locator: loc, ID: "5", User: author, ParentID: "3", Text: "[5]", Timestamp: ts(47, 2), PendingApproval: false},
				{Locator: loc, ID: "6", User: author, ParentID: "2", Text: "[6]", Timestamp: ts(47, 2), PendingApproval: true},

				{Locator: loc, ID: "7", Text: "[7]", Timestamp: ts(47, 2), PendingApproval: true},
				{Locator: loc, ID: "8", User: author, ParentID: "7", Text: "[8]", Timestamp: ts(47, 2), PendingApproval: true},
			},
			expectedNodes: 5, // [6], and [7] with [8], skipped
		},
		{
			// 	[1](pending)
			//  	|---- [2]  (approved)
			//    		|---- [3] (pending)
			//			|	|---- [4] (approved)
			//   		|	|---- [5] (approved)
			//   		|---- [6] (pending)
			// 	[7](pending)
			//  	|---- [8]  (pending)
			//  		|---- [9]  (approved)
			name:   "2 roots - held whatever the premoderation mode",
			viewer: store.User{Admin: false, ID: "notTheAuthor"},
			comments: []store.Comment{
				{Locator: loc, ID: "1", Timestamp: ts(46, 1), Text: "[1]", PendingApproval: true},
				{Locator: loc, ID: "2", User: author, ParentID: "1", Text: "[2]", Timestamp: ts(46, 14), PendingApproval: false},
				{Locator: loc, ID: "3", User: author, ParentID: "2", Text: "[3]", Timestamp: ts(47, 2), PendingApproval: true},
				{Locator: loc, ID: "4", User: author, ParentID: "3", Text: "[4]", Timestamp: ts(47, 2), PendingApproval: false},
				{Locator: loc, ID: "5", User: author, ParentID: "3", Text: "[5]", Timestamp: ts(47, 2), PendingApproval: false},
				{Locator: loc, ID: "6", User: author, ParentID: "2", Text: "[6]", Timestamp: ts(47, 2), PendingApproval: true},

				{Locator: loc, ID: "7", Text: "[7]", Timestamp: ts(47, 2), PendingApproval: true},
				{Locator: loc, ID: "8", User: author, ParentID: "7", Text: "[8]", Timestamp: ts(47, 2), PendingApproval: true},
				{Locator: loc, ID: "9", User: author, ParentID: "8", Text: "[9]", Timestamp: ts(47, 2), PendingApproval: false},
			},
			expectedNodes: 8, // [6] skipped
		},
		{
			// 	[1](pending)
			//  	|---- [2]  (approved)
			//    		|---- [3] (pending)
			//			|	|---- [4] (approved)
			//   		|	|---- [5] (approved)
			//   		|---- [6] (pending - but created from the viewing user)
			// 	[7](pending)
			//  	|---- [8]  (pending)
			//  		|---- [9]  (approved)
			name:   "2 roots - premoderation active - pending leaf from same author",
			viewer: store.User{Admin: false, ID: "notTheAuthor"},
			comments: []store.Comment{
				{Locator: loc, ID: "1", Timestamp: ts(46, 1), Text: "[1]", PendingApproval: true},
				{Locator: loc, ID: "2", User: author, ParentID: "1", Text: "[2]", Timestamp: ts(46, 14), PendingApproval: false},
				{Locator: loc, ID: "3", User: author, ParentID: "2", Text: "[3]", Timestamp: ts(47, 2), PendingApproval: true},
				{Locator: loc, ID: "4", User: author, ParentID: "3", Text: "[4]", Timestamp: ts(47, 2), PendingApproval: false},
				{Locator: loc, ID: "5", User: author, ParentID: "3", Text: "[5]", Timestamp: ts(47, 2), PendingApproval: false},
				{Locator: loc, ID: "6", User: viewer, ParentID: "2", Text: "[6]", Timestamp: ts(47, 2), PendingApproval: true}, // should be returned because is from the same author

				{Locator: loc, ID: "7", Text: "[7]", Timestamp: ts(47, 2), PendingApproval: true},
				{Locator: loc, ID: "8", User: author, ParentID: "7", Text: "[8]", Timestamp: ts(47, 2), PendingApproval: true},
				{Locator: loc, ID: "9", User: author, ParentID: "8", Text: "[9]", Timestamp: ts(47, 2), PendingApproval: false},
			},
			expectedNodes: 9, // NONE skipped
		},
		{
			// 	[1](pending - but created from the viewing user)
			//
			name:   "only 1 pending comment from the viewer - premoderation active",
			viewer: store.User{Admin: false, ID: "notTheAuthor"},
			comments: []store.Comment{
				{Locator: loc, ID: "1", User: viewer, Timestamp: ts(46, 1), Text: "[1]", PendingApproval: true},
			},
			expectedNodes: 1, // NONE skipped
		},
		{
			// 	[1](pending - but created from the viewing user)
			//
			name:   "only 1 pending comment NOT from the viewer - premoderation active",
			viewer: store.User{Admin: false, ID: "notTheAuthor"},
			comments: []store.Comment{
				{Locator: loc, ID: "1", User: author, Timestamp: ts(46, 1), Text: "[1]", PendingApproval: true},
			},
			expectedNodes: 0, // NONE skipped
		},
		{
			// 	[1](pending)
			//  	|---- [2]  (approved)
			//    		|---- [3] (pending)
			//			|	|---- [4] (approved)
			//   		|	|---- [5] (approved)
			//   		|---- [6] (pending - but created from the viewing user)
			// 	[7](pending)
			//  	|---- [8]  (pending)
			//  		|---- [9]  (approved)
			// 	[10](pending - but created from the viewing user)
			name:   "2 roots - premoderation active - pending leaf from same author",
			viewer: store.User{Admin: false, ID: "notTheAuthor"},
			comments: []store.Comment{
				{Locator: loc, ID: "1", Timestamp: ts(46, 1), Text: "[1]", PendingApproval: true},
				{Locator: loc, ID: "2", User: author, ParentID: "1", Text: "[2]", Timestamp: ts(46, 14), PendingApproval: false},
				{Locator: loc, ID: "3", User: author, ParentID: "2", Text: "[3]", Timestamp: ts(47, 2), PendingApproval: true},
				{Locator: loc, ID: "4", User: author, ParentID: "3", Text: "[4]", Timestamp: ts(47, 2), PendingApproval: false},
				{Locator: loc, ID: "5", User: author, ParentID: "3", Text: "[5]", Timestamp: ts(47, 2), PendingApproval: false},
				{Locator: loc, ID: "6", User: viewer, ParentID: "2", Text: "[6]", Timestamp: ts(47, 2), PendingApproval: true}, // should be returned because is from the same author

				{Locator: loc, ID: "7", Text: "[7]", Timestamp: ts(47, 2), PendingApproval: true},
				{Locator: loc, ID: "8", User: author, ParentID: "7", Text: "[8]", Timestamp: ts(47, 2), PendingApproval: true},
				{Locator: loc, ID: "9", User: author, ParentID: "8", Text: "[9]", Timestamp: ts(47, 2), PendingApproval: false},

				{Locator: loc, ID: "10", User: viewer, ParentID: "", Text: "[10]", Timestamp: ts(47, 2), PendingApproval: true},
			},
			expectedNodes: 10, // NONE skipped
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := MakeTree(tt.comments, "time", 0, "", tt.viewer, tt.isAdmin)
			_, err := json.Marshal(&res)
			require.NoError(t, err)
			tot := countNodes(res.Nodes, 0)
			assert.Equal(t, tt.expectedNodes, tot)
		})
	}
}

// a held reply hidden from the reader is no activity of its thread for that reader, while its author and the
// admins see it and the thread moves up for them
func TestMakeTreeActiveOrderIgnoresHiddenReplies(t *testing.T) {
	loc := store.Locator{URL: "url", SiteID: "site"}
	ts := func(minute int) time.Time { return time.Date(2017, 12, 25, 19, minute, 0, 0, time.UTC) }
	author, reader := store.User{ID: "author"}, store.User{ID: "reader"}
	comments := []store.Comment{
		{Locator: loc, ID: "older", User: author, Text: "older thread", Timestamp: ts(1)},
		{Locator: loc, ID: "newer", User: author, Text: "newer thread", Timestamp: ts(2)},
		{Locator: loc, ID: "held", ParentID: "older", User: author, Text: "held reply", Timestamp: ts(3), PendingApproval: true},
	}
	order := func(viewer store.User, isAdmin bool) []string {
		nodes := MakeTree(comments, "-active", 0, "", viewer, isAdmin).Nodes
		res := make([]string, 0, len(nodes))
		for _, n := range nodes {
			res = append(res, n.Comment.ID)
		}
		return res
	}
	assert.Equal(t, []string{"newer", "older"}, order(reader, false), "the hidden reply does not move its thread up")
	assert.Equal(t, []string{"older", "newer"}, order(author, false), "the author sees the reply and its activity")
	assert.Equal(t, []string{"older", "newer"}, order(reader, true), "an admin sees the reply and its activity")
}

// a deleted reply is no activity of its thread, even one newer than the replies under it, as an import can bring,
// while those replies are; a deleted top-level comment keeps its own time
func TestMakeTreeActiveOrderIgnoresDeletedReplies(t *testing.T) {
	ts := func(minute int) time.Time { return time.Date(2017, 12, 25, 19, minute, 0, 0, time.UTC) }
	nodes := MakeTree([]store.Comment{
		{ID: "a", Timestamp: ts(1)},
		{ID: "a-deleted", ParentID: "a", Timestamp: ts(9), Deleted: true},
		{ID: "a-reply", ParentID: "a-deleted", Timestamp: ts(3)},
		{ID: "b", Timestamp: ts(4)},
		{ID: "c", Timestamp: ts(6), Deleted: true},
		{ID: "c-reply", ParentID: "c", Timestamp: ts(2)},
	}, "-active", 0, "", store.User{}, false).Nodes
	require.Len(t, nodes, 3)
	assert.Equal(t, []string{"c", "b", "a"}, []string{nodes[0].Comment.ID, nodes[1].Comment.ID, nodes[2].Comment.ID})
	assert.Equal(t, ts(3), nodes[2].tsModified, "the reply under the deleted one")
}

// a held comment with a published reply is shown to other readers without what its author wrote, be it a top-level
// comment or a reply, and the comments the tree is made from stay as they are
func TestMakeTreeHidesTextOfHeldParent(t *testing.T) {
	ts := func(minute int) time.Time { return time.Date(2017, 12, 25, 19, minute, 0, 0, time.UTC) }
	author, reader := store.User{ID: "author"}, store.User{ID: "reader"}
	held := store.Comment{ID: "held", User: author, Text: "text", Orig: "orig", PostTitle: "title", Timestamp: ts(2),
		Edit: &store.Edit{Timestamp: ts(3), Summary: "summary"}, PendingApproval: true}
	hidden := held
	hidden.Text, hidden.Orig, hidden.PostTitle, hidden.Edit = "", "", "", &store.Edit{Timestamp: ts(3)}

	t.Run("top-level", func(t *testing.T) {
		comments := []store.Comment{held, {ID: "reply", ParentID: "held", Timestamp: ts(4)}}
		assert.Equal(t, hidden, MakeTree(comments, "time", 0, "", reader, false).Nodes[0].Comment, "reader")
		assert.Equal(t, held, MakeTree(comments, "time", 0, "", author, false).Nodes[0].Comment, "author")
		assert.Equal(t, held, MakeTree(comments, "time", 0, "", reader, true).Nodes[0].Comment, "admin")
		assert.Equal(t, "summary", comments[0].Edit.Summary, "the comment passed in")
	})
	t.Run("reply", func(t *testing.T) {
		held, hidden := held, hidden
		held.ParentID, hidden.ParentID = "root", "root"
		comments := []store.Comment{{ID: "root", Timestamp: ts(1)}, held, {ID: "reply", ParentID: "held", Timestamp: ts(4)}}
		assert.Equal(t, hidden, MakeTree(comments, "time", 0, "", reader, false).Nodes[0].Replies[0].Comment, "reader")
		assert.Equal(t, held, MakeTree(comments, "time", 0, "", author, false).Nodes[0].Replies[0].Comment, "author")
		assert.Equal(t, "summary", comments[1].Edit.Summary, "the comment passed in")
	})
}

func countNodes(nodes []*Node, count int) int {
	for _, node := range nodes {
		if node == nil {
			continue
		}
		count++
		count = countNodes(node.Replies, count)
	}
	return count
}

func BenchmarkTree(b *testing.B) {
	comments := []store.Comment{}
	data, err := os.ReadFile("testdata/tree_bench.json")
	assert.NoError(b, err)
	err = json.Unmarshal(data, &comments)
	assert.NoError(b, err)

	for i := 0; i < b.N; i++ {
		res := MakeTree(comments, "time", 0, "", nonAdminUser, false)
		assert.NotNil(b, res)
	}
}

func BenchmarkTreeLarge(b *testing.B) {
	comments := makeBenchForest(1000)
	b.ReportAllocs()
	for b.Loop() {
		res := MakeTree(comments, "-active", 50, "", nonAdminUser, false)
		assert.NotNil(b, res)
	}
}

// makeBenchForest generates n comments in shuffled order: every fifth is top-level, the rest reply to a random
// earlier comment, and every tenth is deleted
func makeBenchForest(n int) []store.Comment {
	rnd := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // deterministic input for a benchmark
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	comments := make([]store.Comment, n)
	for i := range comments {
		c := store.Comment{ID: fmt.Sprintf("c%d", i), Text: "text", Timestamp: base.Add(time.Duration(i) * time.Minute)}
		if i > 0 && i%5 != 0 {
			c.ParentID = fmt.Sprintf("c%d", rnd.IntN(i))
		}
		c.Deleted = i%10 == 9
		comments[i] = c
	}
	rnd.Shuffle(len(comments), func(i, j int) { comments[i], comments[j] = comments[j], comments[i] })
	return comments
}

// loadJsonFile read fixtrue file and clear any custom json formatting
func mustLoadJSONFile(t *testing.T, file string) []byte {
	expJSON, err := os.ReadFile(file)
	require.NoError(t, err)
	expTree := Tree{}
	err = json.Unmarshal(expJSON, &expTree)
	require.NoError(t, err)
	expJSON, err = json.Marshal(expTree)
	require.NoError(t, err)
	return expJSON
}
