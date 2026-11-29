import type { IntlShape } from 'common/intl';
import type { Comment } from 'common/types';
import { getPreview, putCommentVote, uploadImage } from 'common/api';
import { StaticStore } from 'common/static-store';
import type { Store, StoreState } from 'store';
import { shallowEqual } from 'store/shallow-equal';
import {
  addComment,
  approveComment,
  patchComment,
  removeComment,
  setCommentMode,
  setPinState,
  updateComment,
} from 'store/comments/actions';
import { getCommentMode } from 'store/comments/getters';
import { getThreadIsCollapsed } from 'store/thread/getters';
import { blockUser, hideUser, setVerifiedStatus, unblockUser } from 'store/user/actions';
import { formBase } from 'components/comment-form/form-deps';

import { mountComment } from './comment-element.js';

type CommentProps = Parameters<typeof mountComment>[1];
type CommentDeps = Parameters<typeof mountComment>[2];

/** what the thread, the pinned block and a profile say about a comment */
export type OwnProps = Pick<CommentProps, 'data' | 'repliesCount' | 'view' | 'disabled' | 'inView' | 'level' | 'mix'>;

export type ConnectedCommentDeps = {
  store: Store;
  intl: IntlShape;
  /** whether the comment draws its reply and edit forms */
  forms: boolean;
};

/** what a comment takes from the store */
function provided(state: StoreState, data: Comment) {
  return {
    editMode: getCommentMode(data.id)(state),
    user: state.user,
    isUserBanned: data.user.block || state.bannedUsers.find((u) => u.id === data.user.id) !== undefined,
    post_info: state.info,
    theme: state.theme,
    collapsed: getThreadIsCollapsed(data)(state),
  };
}

/** the store's actions a comment takes, each dispatched as it is called */
function actions(store: Store): CommentDeps['actions'] {
  const { dispatch } = store;
  return {
    addComment: (text, title, pid) => dispatch(addComment(text, title, pid)),
    updateComment: (id, text) => dispatch(updateComment(id, text)),
    removeComment: (id) => dispatch(removeComment(id)),
    setReplyEditState: (state) => dispatch(setCommentMode(state)),
    setPinState: (id, value) => dispatch(setPinState(id, value)),
    blockUser: (id, name, ttl) => dispatch(blockUser(id, name, ttl)),
    unblockUser: (id) => dispatch(unblockUser(id)),
    hideUser: (user) => dispatch(hideUser(user)),
    setVerifiedStatus: (id, value) => dispatch(setVerifiedStatus(id, value)),
    approveComment: (id, text, approved) => dispatch(approveComment(id, text, approved)),
  };
}

/**
 * Mounts the plain comment into an empty article, with what it says of the comment's reader, mode
 * and fold taken from the store. `update` gives it the latest store and what its owner says of it,
 * and leaves it as it is when neither changed anything it draws.
 */
export function mountConnectedComment(article: HTMLElement, initial: OwnProps, deps: ConnectedCommentDeps) {
  const { store, intl } = deps;
  const bound = actions(store);
  let own = initial;
  let taken = provided(store.getState(), own.data);

  const commentDeps = (): CommentDeps => ({
    intl,
    partsIntl: intl,
    votes: {
      intl,
      putVote: (id, vote) => putCommentVote({ id, vote }),
      patch: (patch) => store.dispatch(patchComment(patch) as never),
      positiveScore: () => Boolean(StaticStore.config.positive_score),
    },
    actions: bound,
    // each call goes through the module at the moment it is made
    getPreview: (text) => getPreview(text),
    uploadImage: (image) => uploadImage(image),
    // read from the store as the comment draws, so no comment holds a subscription of its own
    form: deps.forms ? formBase(store.getState(), store.dispatch, intl) : undefined,
  });

  const comment = mountComment(article, { ...own, ...taken }, commentDeps());

  return {
    /** @param next  what the owner says of the comment now; the store is read again */
    update(next: OwnProps = own) {
      const nextTaken = provided(store.getState(), next.data);
      if (shallowEqual(next, own) && shallowEqual(nextTaken, taken)) {
        return;
      }
      own = next;
      taken = nextTaken;
      comment.update({ ...own, ...taken }, commentDeps());
    },
    destroy() {
      comment.destroy();
    },
  };
}
