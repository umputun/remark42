import { getPreview, putCommentVote, uploadImage } from '../../common/api.ts';
import type { IntlShape } from '../../common/intl.ts';
import { StaticStore } from '../../common/static-store.ts';
import type { Comment } from '../../common/types.ts';
import { CommentMode } from '../../common/types.ts';
import {
  addComment,
  approveComment,
  patchComment,
  removeComment,
  setCommentMode,
  setPinState,
  updateComment,
} from '../../state/comments.ts';
import { shallowEqual } from '../../state/shallow-equal.ts';
import { state } from '../../state/state.ts';
import { isThreadCollapsed } from '../../state/thread.ts';
import { blockUser, hideUser, setVerifiedStatus, unblockUser } from '../../state/user.ts';
import { formBase } from '../comment-form/form-deps.ts';

import { mountComment } from './comment-element.js';

type CommentProps = Parameters<typeof mountComment>[1];
type CommentDeps = Parameters<typeof mountComment>[2];

/** what the thread, the pinned block and a profile say about a comment */
export type OwnProps = Pick<CommentProps, 'data' | 'repliesCount' | 'view' | 'disabled' | 'inView' | 'level' | 'mix'>;

/** what a comment takes from the state */
function provided(data: Comment) {
  const active = state.comments.activeComment;
  return {
    editMode: active !== null && active.id === data.id ? active.state : CommentMode.None,
    user: state.user,
    isUserBanned: data.user.block || state.bannedUsers.find((u) => u.id === data.user.id) !== undefined,
    post_info: state.info,
    collapsed: isThreadCollapsed(state, data),
  };
}

const actions: CommentDeps['actions'] = {
  addComment,
  updateComment,
  approveComment,
  removeComment,
  setReplyEditState: setCommentMode,
  setPinState,
  blockUser,
  unblockUser,
  hideUser,
  setVerifiedStatus,
};

/** what the votes of a comment need: the request, and the score it leaves put into the state */
export function votesDeps(intl: IntlShape): CommentDeps['votes'] {
  return {
    intl,
    putVote: (id, vote) => putCommentVote({ id, vote }),
    patch: patchComment,
    positiveScore: () => Boolean(StaticStore.config.positive_score),
  };
}

/**
 * Mounts the plain comment into an empty article, with what it says of the comment's reader, mode
 * and fold taken from the state. `update` gives it the latest state and what its owner says of it,
 * and leaves it as it is when neither changed anything it draws.
 */
export function mountConnectedComment(article: HTMLElement, initial: OwnProps, intl: IntlShape) {
  let own = initial;
  let taken = provided(own.data);
  // the sign-in in a guest's reply form draws the OAuth icons of the theme, so a switch draws again
  let theme = state.theme;
  const votes = votesDeps(intl);

  // the form's part is read from the state as the comment draws: the reader and the theme change
  const commentDeps = (): CommentDeps => ({
    intl,
    partsIntl: intl,
    votes,
    actions,
    getPreview,
    uploadImage,
    form: formBase(intl),
  });

  const comment = mountComment(article, { ...own, ...taken }, commentDeps());

  return {
    /** @param next  what the owner says of the comment now; the state is read again */
    update(next: OwnProps = own) {
      const nextTaken = provided(next.data);
      if (shallowEqual(next, own) && shallowEqual(nextTaken, taken) && theme === state.theme) {
        return;
      }
      own = next;
      taken = nextTaken;
      theme = state.theme;
      comment.update({ ...own, ...taken }, commentDeps());
    },
    destroy() {
      comment.destroy();
    },
  };
}
