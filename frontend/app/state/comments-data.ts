// The changes a thread goes through, as plain functions over the comments part of the state. They
// talk to nobody and draw nothing: comments.ts, user.ts and loading.ts call them inside change().
//
// Two rules hold for every function here, and comments-data.unit.test.ts fails for one that breaks
// either:
// - it counts itself in `revision` when it changed anything, so a load that was on its way knows
//   the comments it asked for are not the ones in the state any more
// - it replaces a comment or a list and never edits one in place, so a part that was given the
//   same object as last time has nothing to draw. `allComments` is the one container edited in
//   place: nothing draws from the map itself

import type { Comment, Node, User } from '../common/types.ts';
import { cmpRef } from '../utils/cmpRef.ts';
import { getPinnedComments, walkTree } from './comment-tree.ts';
import type { CommentsState } from './state.ts';

// keeps the stored object when the fetched one carries the same data, so unchanged comments are
// not drawn again. The whole comment is compared and not only its edit time: a reader's own vote,
// the score and the controversy change with no edit, and the thread fetched after signing in
// differs from the one fetched before it in exactly those fields
const cmpComment = (a: Comment | undefined, b: Comment): Comment => (a ? cmpRef(a, b) : b);

function addToTree(c: CommentsState, nodes: Node[], children: CommentsState['childComments']) {
  walkTree(nodes, ({ comment, replies }) => {
    c.allComments[comment.id] = cmpComment(c.allComments[comment.id], comment);
    if (!replies) return;
    const ids = replies.map((reply) => reply.comment.id);
    // a reply the reader posted before the page of its parent came is listed already. It stays
    // first, the page adds the replies not listed yet, and the list it was in is left as it was
    const listed = children[comment.id] || [];
    children[comment.id] = [...listed, ...ids.filter((id) => listed.indexOf(id) === -1)];
  });
}

/**
 * The thread as the server sent it from its start. `pinned` is the post's pinned comments when
 * the server listed them; otherwise the pinned ones are those found in the tree.
 */
export function setThread(c: CommentsState, nodes: Node[], pinned?: Comment[]): void {
  c.topComments = cmpRef(
    c.topComments,
    nodes.map((x) => x.comment.id),
  );
  c.childComments = {};
  addToTree(c, nodes, c.childComments);
  // a pin on a page not loaded yet is shown from the server's list until its page comes
  for (const comment of pinned || []) {
    c.allComments[comment.id] = cmpComment(c.allComments[comment.id], comment);
  }
  c.pinnedComments = (pinned || getPinnedComments(nodes)).map((x) => x.id);
  c.revision++;
}

/** top-level threads of a later page, none of them loaded yet */
export function appendPage(c: CommentsState, nodes: Node[]): void {
  if (nodes.length === 0) return;
  c.topComments = [...c.topComments, ...nodes.map((x) => x.comment.id)];
  c.childComments = { ...c.childComments };
  addToTree(c, nodes, c.childComments);
  // a pin the server listed before its page came can have been taken off by then
  const pins = c.pinnedComments.filter((id) => c.allComments[id].pin);
  const added = getPinnedComments(nodes).map((x) => x.id).filter((id) => pins.indexOf(id) === -1);
  c.pinnedComments = cmpRef(c.pinnedComments, [...pins, ...added]);
  c.revision++;
}

/**
 * a comment the reader has just posted: first among the replies to its parent, or first in the thread. A load that
 * answered before the post did has listed it already, and it moves from its place there
 */
export function insertComment(c: CommentsState, comment: Comment): void {
  const first = (ids: Comment['id'][] = []) => [comment.id, ...ids.filter((id) => id !== comment.id)];
  if (comment.pid) {
    c.childComments = { ...c.childComments, [comment.pid]: first(c.childComments[comment.pid]) };
  } else {
    c.topComments = first(c.topComments);
  }
  c.allComments[comment.id] = comment;
  c.revision++;
}

/** a comment as it is after an edit or a change of its pin */
export function replaceComment(c: CommentsState, comment: Comment): void {
  c.allComments[comment.id] = comment;
  const index = c.pinnedComments.indexOf(comment.id);
  if (comment.pin && index === -1) {
    c.pinnedComments = [...c.pinnedComments, comment.id];
  } else if (!comment.pin && index !== -1) {
    c.pinnedComments = c.pinnedComments.filter((id) => id !== comment.id);
  }
  c.revision++;
}

/** comments as the server leaves them once they are deleted: without the pin and the votes */
export function markDeleted(c: CommentsState, ids: Comment['id'][]): void {
  for (const id of ids) {
    c.allComments[id] = { ...c.allComments[id], delete: true, pin: false, score: 0, controversy: 0 };
  }
  c.pinnedComments = cmpRef(c.pinnedComments, c.pinnedComments.filter((id) => ids.indexOf(id) === -1));
  c.revision++;
}

/** some fields of one comment, as a vote changes its score */
export function patchComment(c: CommentsState, patch: Pick<Comment, 'id'> & Partial<Comment>): void {
  c.allComments[patch.id] = { ...c.allComments[patch.id], ...patch };
  c.revision++;
}

/** the same change to an author on each of their comments, which keeps the name and picture it was posted with */
export function patchAuthor(c: CommentsState, id: User['id'], fields: Partial<User>): void {
  const theirs = Object.values(c.allComments).filter((comment) => comment.user.id === id);
  for (const comment of theirs) {
    c.allComments[comment.id] = { ...comment, user: { ...comment.user, ...fields } };
  }
  // comments on their way can be from before the change, even when the author has none loaded, so each of these makes
  // the loading ask again: the revision for the thread, the page for a further one
  c.revision++;
  c.page = { ...c.page };
}

/** the same fields on several comments, as hiding their author changes all of them */
export function patchComments(
  c: CommentsState,
  ids: Comment['id'][],
  patch: Partial<Pick<Comment, 'hidden'>>,
): void {
  let changed = false;
  for (const id of ids) {
    if (!Object.prototype.hasOwnProperty.call(c.allComments, id)) continue;
    c.allComments[id] = { ...c.allComments[id], ...patch };
    changed = true;
  }
  if (changed) c.revision++;
}
