// What the widget does with comments: each function talks to the server where it has to and then
// changes the state, which draws the widget again.

import * as api from '../common/api.ts';
import { LS_SORT_KEY } from '../common/constants.ts';
import { setItem } from '../common/local-storage.ts';
import type { Comment, Sorting, Tree, User } from '../common/types.ts';
import { CommentMode } from '../common/types.ts';
import { countPublished } from './comment-tree.ts';
import { insertComment, patchComment as patch, replaceComment } from './comments-data.ts';
import { createThreadLoading } from './loading.ts';
import { change, state } from './state.ts';
import type { CommentsState, State } from './state.ts';
import { rememberVisit } from './visits.ts';
import { offersAfterPosting } from './subscription-offer.ts';

/**
 * how many comments the widget asks for at a time. The server answers with whole top-level threads,
 * so a page can hold more, and a top-level comment with a long reply chain comes whole. At 100 a
 * typical thread loads in one request, and the first response of a long flat one is around 85 KB
 */
export const COMMENTS_PAGE_SIZE = 100;

/** keeps the order for the next page the reader opens */
function rememberSort(sort: Sorting) {
  setItem(LS_SORT_KEY, sort);
}

const loading = createThreadLoading({
  getPostComments: (sort, params) => api.getPostComments(sort, params),
  pageSize: COMMENTS_PAGE_SIZE,
  state,
  change,
  // a reload can bring the thread in the order the reader chose when the request of the choice itself fails
  onSortShown: rememberSort,
});

/** a load of fetchComments or reloadComments that succeeded moves the reader's visit to the post's info it brought */
function seen(data: Tree): Tree {
  rememberVisit(data.info.last_time);
  return data;
}

/** the first page; a preloader takes the place of the list until it arrives. With `keepLoaded`, the part of the thread that is loaded already */
export const fetchComments: typeof loading.fetchComments = (options) => loading.fetchComments(options).then(seen);

/** the loaded part again, kept on screen until the new tree replaces it */
export const reloadComments: typeof loading.reloadComments = () => loading.reloadComments().then(seen);

/** the threads after the loaded ones: a page of them, or with `rest` all that are left */
export const { loadMoreComments, threadSettled } = loading;

/** whether the server counts the comment in the post's count, which leaves out held and deleted ones */
function counted(comment: Pick<Comment, 'delete' | 'pendingApproval'> | undefined): number {
  return comment && !comment.delete && !comment.pendingApproval ? 1 : 0;
}

/**
 * Moves the post's count by what a change of one comment changes in the server's count, so the
 * count read out with the thread follows the reader's own changes until the next load brings the
 * server's. Called inside change()
 */
function recount(s: State, before: Comment | undefined, after: Comment | undefined) {
  const delta = counted(after) - counted(before);
  if (delta !== 0) {
    s.info = { ...s.info, count: Math.max(0, s.info.count + delta) };
  }
}

/** @returns the comment as the server took it, which says whether it waits for a moderator */
export async function addComment(text: string, title: string, pid?: Comment['id']): Promise<Comment> {
  const comment = await api.addComment({ text, title, pid });
  // a newer comment takes the offer over, and one posted after subscribing takes it away
  const offer = offersAfterPosting(state.user);
  change((s) => {
    // a load that answered before the post did has brought the comment, and counted it
    recount(s, s.comments.allComments[comment.id], comment);
    insertComment(s.comments, comment);
    s.subscriptionOffer = offer ? comment.id : null;
  });
  return comment;
}

/** @returns the comment as the server took it: an edit can hold a published comment again */
export async function updateComment(id: Comment['id'], text: string): Promise<Comment> {
  const comment = await api.updateComment({ id, text });
  change((s) => {
    const before = s.comments.allComments[id];
    replaceComment(s.comments, comment);
    recount(s, before, comment);
  });
  return comment;
}

export async function setPinState(id: Comment['id'], value: boolean): Promise<void> {
  await (value ? api.pinComment(id) : api.unpinComment(id));
  change((s) => replaceComment(s.comments, { ...s.comments.allComments[id], pin: value }));
}

/**
 * approves a held comment, or takes the approval back, as an admin does from the actions under it. Under
 * PREMODERATION=first an approval releases the other held comments of the author as well, which the answer does
 * not list, so when the thread shows another one the loaded part is read again. A release that fails part-way
 * answers with an error after releasing some comments, so the loaded part is read again on an error too
 */
export async function approveComment(id: Comment['id'], text: string, approved: boolean): Promise<void> {
  let res: Awaited<ReturnType<typeof api.approveComment>>;
  try {
    res = await api.approveComment({ id, text, approved: Number(approved) });
  } catch (e) {
    await reloadComments().catch(() => undefined);
    throw e;
  }
  const author = state.comments.allComments[res.id]?.user?.id;
  change((s) => {
    const before = s.comments.allComments[res.id];
    patch(s.comments, { id: res.id, pendingApproval: !res.approved });
    recount(s, before, s.comments.allComments[res.id]);
  });
  const othersHeld = Object.values(state.comments.allComments).some(
    (c) => c.id !== res.id && c.pendingApproval && !c.delete && author !== undefined && c.user?.id === author,
  );
  if (res.approved && othersHeld) {
    await reloadComments();
  }
}

export async function removeComment(id: Comment['id']): Promise<void> {
  if (!state.user) return;
  const { page } = state.comments;
  await (state.user.admin ? api.removeComment(id) : api.removeMyComment(id));
  // the count a load brought meanwhile can be from before the removal or from after it, so it is asked for again
  const loaded = state.comments.page !== page;
  change((s) => {
    const before = s.comments.allComments[id];
    // the server clears the pin of a deleted comment
    replaceComment(s.comments, { ...before, delete: true, pin: false });
    // a form open under it goes with it, and stays with its text when the server refuses
    if (s.comments.activeComment?.id === id) {
      s.comments.activeComment = null;
    }
    if (!loaded) {
      recount(s, before, s.comments.allComments[id]);
    }
  });
  if (loaded) {
    await reloadComments().catch(() => undefined);
  }
}

/**
 * Marks the loaded comments of a user as deleted, which a permanent block does to them on the server. The thread is
 * not loaded again for it: the server leaves a deleted comment with no replies out, and a reply being written under
 * it would go too. The score stays until the next load, since a lower one can fold the thread over an open form.
 * Called inside change()
 */
export function markAuthorDeleted(s: State, id: User['id']): void {
  const theirs = Object.values(s.comments.allComments).filter((comment) => comment.user.id === id);
  const before = countPublished(s.comments);
  theirs.forEach((comment) => replaceComment(s.comments, { ...comment, delete: true, pin: false }));
  const published = countPublished(s.comments);
  if (published !== before) {
    // a page that answered before the block did can have brought the count without them already
    s.info = { ...s.info, count: Math.max(published, s.info.count - (before - published)) };
  }
}

/** some fields of one comment, as a vote changes its score */
export function patchComment(fields: Pick<Comment, 'id'> & Partial<Comment>): void {
  change((s) => patch(s.comments, fields));
}

/** opens a reply or edit form under a comment, or closes the one open under it; a form under another comment stays */
export function setCommentMode(mode: NonNullable<CommentsState['activeComment']>): void {
  change((s) => {
    if (mode.state !== CommentMode.None) {
      s.comments.activeComment = mode;
    } else if (s.comments.activeComment?.id === mode.id) {
      s.comments.activeComment = null;
    }
  });
}

/**
 * closes the reply form that was open when its text was sent. The reader may have closed it before the answer and
 * opened another, under the same comment too, which stays with the text in it
 */
export function closeSentForm(sent: CommentsState['activeComment']): void {
  change((s) => {
    if (s.comments.activeComment === sent) {
      s.comments.activeComment = null;
    }
  });
}

/** shows the thread in another order; the order before stays when the comments fail to load, with the error in the state */
export async function updateSorting(sort: Sorting): Promise<void> {
  change((s) => {
    s.comments.sort = sort;
    s.comments.sortError = null;
  });
  // the order on screen by then, which a later choice may have brought
  await fetchComments().then(() => rememberSort(state.comments.sort), () => undefined);
}

/** opens or closes the post for new comments */
export async function setCommentsReadOnlyState(readOnly: boolean): Promise<void> {
  await (readOnly ? api.disableComments() : api.enableComments());
  change((s) => {
    // a closed post takes no reply, whose text is kept as a draft; an admin may still edit, and an edit has no draft
    if (readOnly && s.comments.activeComment?.state === CommentMode.Reply) {
      s.comments.activeComment = null;
    }
    // the info as it is by now, which a load that answered meanwhile has replaced, and the same
    // object when the post is in that state already: every comment draws from it
    // the server leaves the flag out of an open post
    if (Boolean(s.info.read_only) !== readOnly) {
      s.info = { ...s.info, read_only: readOnly };
    }
  });
}
