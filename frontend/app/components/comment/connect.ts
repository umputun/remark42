import type { Comment } from '../../common/types.ts';
import { CommentMode } from '../../common/types.ts';
import { shallowEqual } from '../../state/shallow-equal.ts';
import { state } from '../../state/state.ts';
import { countReplies, isThreadCollapsed } from '../../state/thread.ts';
import { isHidden } from '../../utils/hidden-users.ts';
import { isNewComment } from '../../state/visits.ts';

import { mountComment } from './comment-element.ts';

type CommentProps = Parameters<typeof mountComment>[1];

/** what the thread, the pinned block and a profile say about a comment */
export type OwnProps = Pick<
  CommentProps,
  'data' | 'repliesCount' | 'view' | 'disabled' | 'level' | 'mix' | 'replyIds'
>;

/** what a comment takes from the state */
function provided(data: Comment) {
  const active = state.comments.activeComment;
  const collapsed = isThreadCollapsed(state, data);
  return {
    editMode: active !== null && active.id === data.id ? active.state : CommentMode.None,
    user: state.user,
    isUserBanned: data.user.block,
    isHidden: isHidden(state.hiddenUsers, data),
    post_info: state.info,
    collapsed,
    collapsedReplies: collapsed ? countReplies(state.comments.childComments, data.id) : 0,
    isNew: isNewComment(data),
    subscriptionOffer: state.subscriptionOffer === data.id,
  };
}

/**
 * Mounts the plain comment into an empty article, with what it says of the comment's reader, mode
 * and fold taken from the state. `update` gives it the latest state and what its owner says of it,
 * and leaves it as it is when neither changed anything it draws.
 */
export function mountConnectedComment(article: HTMLElement, initial: OwnProps) {
  let own = initial;
  let taken = provided(own.data);
  // the sign-in in a guest's reply form draws the OAuth icons of the theme, so a switch draws again
  let theme = state.theme;

  const comment = mountComment(article, { ...own, ...taken });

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
      comment.update({ ...own, ...taken });
    },
    destroy() {
      comment.destroy();
    },
  };
}
