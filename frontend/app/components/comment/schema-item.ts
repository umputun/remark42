// What of the thread is described with schema.org microdata. No page is needed to tell, so the rules
// have tests of their own.

import type { Comment } from '../../common/types.ts';
import type { ReadState } from '../../state/state.ts';
import { isThreadCollapsed } from '../../state/thread.ts';

export const SCHEMA_WEB_PAGE = 'https://schema.org/WebPage';
export const SCHEMA_COMMENT = 'https://schema.org/Comment';
export const SCHEMA_PERSON = 'https://schema.org/Person';

/**
 * Whether a comment is described as a schema.org Comment: one whose text the page shows as the
 * author wrote it. A deleted comment shows a sentence of the widget's own, a held one waits for a
 * moderator, and the comment of an author the reader hid shows nothing of itself
 */
export function isSchemaItem(comment: Pick<Comment, 'delete' | 'pendingApproval' | 'hidden'>): boolean {
  return !comment.delete && !comment.pendingApproval && !comment.hidden;
}

/**
 * The comments the page's own item names, out of those drawn in these threads: the described ones
 * that answer no described comment, which would name them as its replies. So each described comment
 * on the page is named once
 */
export function pageComments(
  s: Pick<ReadState, 'comments' | 'collapsedThreads'>,
  threads: readonly string[],
): string[] {
  const { allComments, childComments } = s.comments;
  // a comment the state holds twice is drawn once
  const named = new Set<string>();
  // the comments still to visit, the next one last
  const pending = threads.map((id) => ({ id, answersItem: false })).reverse();

  while (pending.length > 0) {
    const { id, answersItem } = pending.pop() as (typeof pending)[number];
    const comment = allComments[id];
    if (!comment) continue;
    const item = isSchemaItem(comment);
    if (item && !answersItem) named.add(id);
    // a folded thread draws no replies
    if (isThreadCollapsed(s, comment)) continue;
    const replies = childComments[id] ?? [];
    for (let i = replies.length - 1; i >= 0; i--) {
      pending.push({ id: replies[i], answersItem: item });
    }
  }

  return Array.from(named);
}
