// Until when the reader can edit a comment.

import { StaticStore } from '../../common/static-store.ts';
import type { Comment, User } from '../../common/types.ts';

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
