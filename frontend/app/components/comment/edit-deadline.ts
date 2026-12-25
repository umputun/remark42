// Until when the reader can edit a comment, and the wait for that moment.

import { StaticStore } from '../../common/static-store.ts';
import type { Comment, User } from '../../common/types.ts';

// a delay past 2^31-1 ms fires at once, so a longer edit window is waited out in steps
const LONGEST_TIMEOUT = 2 ** 31 - 1;

/** @returns the moment the reader's edits stop being taken, or undefined when they are not taken now */
export function editDeadlineFor(comment: Pick<Comment, 'user' | 'time'>, reader: User | null): number | undefined {
  if (reader === null || comment.user.id !== reader.id) {
    return undefined;
  }
  if (reader.admin && StaticStore.config.admin_edit) {
    return Infinity;
  }
  const editDuration = StaticStore.config.edit_duration;
  // the server allows no edit with a zero window, however the clock correction moves the deadline
  if (!(editDuration > 0)) {
    return undefined;
  }
  const timeDiff = StaticStore.serverClientTimeDiffMs || 0;
  const deadline = new Date(comment.time).getTime() + timeDiff + editDuration * 1000;
  return deadline > Date.now() ? deadline : undefined;
}

/**
 * How many replies keep a commenter from editing or deleting the comment: the server counts neither a deleted reply nor
 * one held for a moderator
 */
export function lockingReplies(replies: readonly (Pick<Comment, 'delete' | 'pendingApproval'> | undefined)[]): number {
  return replies.filter((reply) => reply && !reply.delete && !reply.pendingApproval).length;
}

/** Calls onPassed when the deadline it was given last passes. */
export function deadlineTimer(onPassed: () => void) {
  let watched: number | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;

  function wait(deadline: number) {
    timer = setTimeout(
      () => (Date.now() < deadline ? wait(deadline) : onPassed()),
      Math.min(deadline - Date.now(), LONGEST_TIMEOUT),
    );
  }

  return {
    watch(deadline: number | undefined) {
      if (deadline === watched) {
        return;
      }
      watched = deadline;
      clearTimeout(timer);
      if (deadline !== undefined && Number.isFinite(deadline)) {
        wait(deadline);
      }
    },
    stop: () => clearTimeout(timer),
  };
}
