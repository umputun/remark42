package service

import (
	"sort"
	"time"

	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/engine"
)

// Tree is formatter making tree from the list of comments
type Tree struct {
	Nodes []*Node `json:"comments"`

	countLeft          int
	lastLimitedComment string
}

// Node is a comment with optional replies
type Node struct {
	Comment    store.Comment `json:"comment"`
	Replies    []*Node       `json:"replies,omitempty"`
	tsModified time.Time
}

// recurData wraps all fields used in recursive processing as intermediate results
type recurData struct {
	tsModified time.Time
	visible    bool
}

// MakeTree gets unsorted list of comments and produces Tree. isAdmin tells whether the viewer is an admin
// of the site the comments belong to, which the caller resolves, as admin status is per site. A held comment
// is shown to its author and the admins only, whatever the premoderation mode is, as one held before the mode
// changed to none stays held until an admin approves it
func MakeTree(comments []store.Comment, sortType string, limit int, offsetID string, user store.User, isAdmin bool) *Tree {
	if len(comments) == 0 {
		return &Tree{}
	}

	res := Tree{}

	// index replies by parent once, keeping input order within each parent
	byParent := make(map[string][]*store.Comment)
	for i := range comments {
		byParent[comments[i].ParentID] = append(byParent[comments[i].ParentID], &comments[i])
	}

	res.Nodes = []*Node{}
	for _, rootPtr := range byParent[""] {
		rootComment := *rootPtr // a copy, so masking below leaves the caller's slice intact

		authorOrAdmin := isAdmin || rootComment.User.ID == user.ID
		if rootComment.PendingApproval && !authorOrAdmin {
			rootComment = maskHeld(rootComment)
		}

		node := Node{Comment: rootComment}

		rd := recurData{visible: true}
		commentsTree := res.proc(byParent, &node, &rd, user, isAdmin)

		// skip deleted with no sub-comments and all sub-comments deleted, and held ones the viewer may not see
		hide := rootComment.Deleted || (!authorOrAdmin && rootComment.PendingApproval)

		if (hide && len(commentsTree.Replies) == 0) || !rd.visible {
			continue
		}

		res.Nodes = append(res.Nodes, commentsTree)
	}

	res.sortNodes(sortType)
	res.limit(limit, offsetID)
	return &res
}

// CountLeft returns number of comments left after limit, 0 if no limit was set
func (t *Tree) CountLeft() int {
	return t.countLeft
}

// LastComment returns ID of the last comment in the tree after limit, empty string if no limit was set
func (t *Tree) LastComment() string {
	return t.lastLimitedComment
}

// maskHeld clears what the author of a held comment wrote, for a reader who sees the comment only as the parent
// of a reply: its text, the summary of its edit and the post title it carries
func maskHeld(c store.Comment) store.Comment {
	c.Text, c.Orig, c.PostTitle = "", "", ""
	if c.Edit != nil {
		c.Edit = &store.Edit{Timestamp: c.Edit.Timestamp} // a copy, as the comment shares the edit with the caller's
	}
	return c
}

// proc makes tree for one top-level comment recursively
func (t *Tree) proc(byParent map[string][]*store.Comment, node *Node, rd *recurData, user store.User,
	isAdmin bool) (result *Node) {
	if rd.tsModified.IsZero() {
		rd.tsModified = node.Comment.Timestamp
	}

	for _, rcPtr := range byParent[node.Comment.ID] {
		rc := *rcPtr // a copy, so masking below leaves the caller's slice intact

		authorOrAdmin := isAdmin || rc.User.ID == user.ID
		if rc.PendingApproval && !authorOrAdmin {
			rc = maskHeld(rc)
		}

		if !rc.Deleted {
			rd.visible = true // indicates top-level should be visible
		}
		rnode := &Node{Comment: rc, Replies: []*Node{}}

		node.Replies = append(node.Replies, rnode)

		t.proc(byParent, rnode, rd, user, isAdmin)

		// if the comment is not approved AND the user is not admin AND it's a leaf, hide it
		shouldHide := !authorOrAdmin && len(rnode.Replies) == 0 && rc.PendingApproval

		if shouldHide || !rd.visible || (len(rnode.Replies) == 0 && rc.Deleted) { // clean all-deleted subtree
			node.Replies = node.Replies[:len(node.Replies)-1]
			continue
		}
		// only a reply the reader is shown is activity of the thread
		if !rc.Timestamp.IsZero() && rc.Timestamp.After(rd.tsModified) && !rc.Deleted {
			rd.tsModified = rc.Timestamp
		}
	}
	// replies always sorted by time
	sort.Slice(node.Replies, func(i, j int) bool {
		return node.Replies[i].Comment.Timestamp.Before(node.Replies[j].Comment.Timestamp)
	})
	node.tsModified = rd.tsModified
	return node
}

// sort list of nodes, i.e. top-level comments
// active sort uses tsModified from latest reply
func (t *Tree) sortNodes(sortType string) {
	active := sortType == "+active" || sortType == "-active" || sortType == "active"
	sort.Slice(t.Nodes, func(i, j int) bool {
		a, b := t.Nodes[i], t.Nodes[j]
		if !active {
			return engine.LessComments(&a.Comment, &b.Comment, sortType)
		}
		if sortType == "-active" {
			return a.tsModified.After(b.tsModified)
		}
		return a.tsModified.Before(b.tsModified)
	})
}

// limit limits number of comments in tree and sets countLeft and lastLimitedComment,
// starting with comment next after offsetID.
//
// If offsetID is empty or invalid, it starts from the beginning. If limit is 0, it doesn't limit anything.
//
// Limit is applied to top-level comments only, so top-level comments only returned with all replies,
// and lastLimitedComment is set to the last top-level comment and not last reply in it.
//
// In case limit is less than the number of replies to first comment after given offset, that first comment is
// returned completely with all replies.
func (t *Tree) limit(limit int, offsetID string) {
	if offsetID == "" && limit <= 0 {
		return
	}

	start := 0
	if offsetID != "" {
		for i, n := range t.Nodes {
			if n.Comment.ID == offsetID {
				start = i + 1
				break
			}
		}
	}

	if start == len(t.Nodes) { // if the start index is beyond the available nodes, clear the nodes
		t.Nodes = []*Node{}
		return
	}

	t.Nodes = t.Nodes[start:]

	// if there is only offset and no limit, there are no comments left and no point in returning
	// the last comment ID as there are no comments beyond it.
	if limit <= 0 {
		return
	}

	// keep the longest prefix of top-level nodes whose subtrees fit the limit, counting each node with its replies;
	// a subtree that fits exactly is still included, and the first node is always returned in full.
	// everything after the first node that does not fit counts as left.
	keep, used := 0, 0
	for i, node := range t.Nodes {
		size := countReplies(node) + 1
		if i == 0 || (i == keep && used+size <= limit) {
			keep++
			used += size
			continue
		}
		t.countLeft += size
	}
	t.Nodes = t.Nodes[:keep]
	t.lastLimitedComment = t.Nodes[keep-1].Comment.ID
}

// countReplies counts the total number of replies recursively for a given node.
func countReplies(node *Node) int {
	count := 0
	for _, reply := range node.Replies {
		count++                      // count the reply itself
		count += countReplies(reply) // recursively count its replies
	}
	return count
}
