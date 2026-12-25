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
	tsModified time.Time     // time of the newest comment of the thread the reader is shown
}

// MakeTree gets unsorted list of comments and produces Tree. isAdmin tells whether the viewer is an admin
// of the site the comments belong to, which the caller resolves, as admin status is per site. A held comment
// is shown to its author and the admins only, whatever the premoderation mode is, as one held before the mode
// changed to none stays held until an admin approves it
func MakeTree(comments []store.Comment, sortType string, limit int, offsetID string, user store.User, isAdmin bool) *Tree {
	if len(comments) == 0 {
		return &Tree{}
	}

	// index replies by parent once, keeping input order within each parent
	byParent := make(map[string][]*store.Comment)
	for i := range comments {
		byParent[comments[i].ParentID] = append(byParent[comments[i].ParentID], &comments[i])
	}

	res := Tree{Nodes: []*Node{}}
	for _, c := range byParent[""] {
		if node := makeNode(*c, byParent, user, isAdmin); node != nil {
			res.Nodes = append(res.Nodes, node)
		}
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

// makeNode makes the node of a comment with its replies, as the reader is shown them. It returns nil for a comment
// that is deleted, or held and not the reader's to see, when no reply under it is shown either
func makeNode(c store.Comment, byParent map[string][]*store.Comment, user store.User, isAdmin bool) *Node {
	masked := c.PendingApproval && !isAdmin && c.User.ID != user.ID
	if masked {
		c.HideText() // it is shown only as the parent of a reply
	}

	node := &Node{Comment: c}
	if !c.Deleted || c.ParentID == "" { // a deleted reply is no activity of its thread
		node.tsModified = c.Timestamp
	}
	for _, reply := range byParent[c.ID] {
		rnode := makeNode(*reply, byParent, user, isAdmin)
		if rnode == nil {
			continue
		}
		node.Replies = append(node.Replies, rnode)
		if rnode.tsModified.After(node.tsModified) {
			node.tsModified = rnode.tsModified
		}
	}
	if (c.Deleted || masked) && len(node.Replies) == 0 {
		return nil
	}

	// replies always sorted by time
	sort.Slice(node.Replies, func(i, j int) bool {
		return node.Replies[i].Comment.Timestamp.Before(node.Replies[j].Comment.Timestamp)
	})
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
