/**
 * A comment drawn with the props its owner gives it, and with what its owner takes from the store
 * for it, as the thread, the pinned block and a profile give them, for tests of the comment alone.
 */

import type { IntlShape } from 'common/intl';
import { putCommentVote } from 'common/api';
import { StaticStore } from 'common/static-store';
import type { Drawing } from 'tests/utils';
import { patchComment } from 'store/comments/actions';
import { formBase } from 'components/comment-form/form-deps';
import { mountComment } from 'components/comment/comment-element.js';

type Props = Parameters<typeof mountComment>[1];
type Deps = Parameters<typeof mountComment>[2];

/** what the owner gives a comment: its props, the store's actions it may call, and its locale */
export type CommentProps = Props &
  Deps['actions'] & {
    /** whether the comment draws its reply and edit forms */
    forms?: boolean;
    getPreview?: Deps['getPreview'];
    uploadImage?: Deps['uploadImage'];
    /** the locale of the comment's own text; the test's locale when not given */
    intl?: IntlShape;
  };

function commentArgs(props: CommentProps, { store, intl }: Drawing) {
  const commentProps: Props = {
    data: props.data,
    user: props.user,
    repliesCount: props.repliesCount,
    post_info: props.post_info,
    isUserBanned: props.isUserBanned,
    editMode: props.editMode,
    view: props.view,
    disabled: props.disabled,
    collapsed: props.collapsed,
    theme: props.theme,
    inView: props.inView,
    level: props.level,
    mix: props.mix,
  };
  const deps: Deps = {
    intl: props.intl ?? intl,
    partsIntl: intl,
    votes: {
      intl,
      putVote: (id, vote) => putCommentVote({ id, vote }),
      patch: (patch) => store.dispatch(patchComment(patch) as never),
      positiveScore: () => Boolean(StaticStore.config.positive_score),
    },
    actions: {
      addComment: props.addComment,
      updateComment: props.updateComment,
      removeComment: props.removeComment,
      setReplyEditState: props.setReplyEditState,
      setPinState: props.setPinState,
      blockUser: props.blockUser,
      unblockUser: props.unblockUser,
      hideUser: props.hideUser,
      setVerifiedStatus: props.setVerifiedStatus,
    },
    getPreview: props.getPreview,
    uploadImage: props.uploadImage,
    form: props.forms ? formBase(store.getState() as never, store.dispatch as never, intl) : undefined,
  };
  return [commentProps, deps] as const;
}

/** the comment in an article of its own; `update` gives it the props of an owner that draws again */
export function drawComment(props: CommentProps) {
  return (root: HTMLElement, drawing: Drawing) => {
    const comment = mountComment(root.appendChild(document.createElement('article')), ...commentArgs(props, drawing));
    return {
      update(next: CommentProps) {
        comment.update(...commentArgs(next, drawing));
      },
      destroy() {
        comment.destroy();
      },
    };
  };
}
