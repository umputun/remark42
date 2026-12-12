// What of a comment is described with schema.org microdata. Plain values only, so the rule has a
// test of its own.

import type { Comment } from '../../common/types.ts';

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
