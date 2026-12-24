import { FOCUSABLE, focusLost } from '../../common/dom.ts';

/**
 * Returns the keyboard, when it has been lost, to the control a question was asked from or a form was opened with,
 * or, when that is gone, to the first control left in the comment's actions, or to the nearest control beside the
 * comment. Focus the reader has put anywhere meanwhile stays where it is
 *
 * @param opener  that control, or null when it is not known
 * @param actions  the comment's row of actions, or null when it shows none
 */
export function returnFocus(comment: HTMLElement, opener: HTMLElement | null, actions: HTMLElement | null) {
  if (!focusLost(comment.ownerDocument)) {
    return;
  }
  const target = opener?.isConnected && comment.contains(opener)
    ? opener
    : actions?.querySelector<HTMLElement>(FOCUSABLE) ?? nearestControl(comment);
  target?.focus();
}

/**
 * the control just before or just after the comment, whichever is nearer on the page. Comments hidden around it have
 * no controls, so either side can be far away
 */
function nearestControl(comment: HTMLElement): HTMLElement | null {
  const outside = Array.from(comment.ownerDocument.querySelectorAll<HTMLElement>(FOCUSABLE))
    .filter((el) => !comment.contains(el));
  const before = outside.filter((el) => comment.compareDocumentPosition(el) & Node.DOCUMENT_POSITION_PRECEDING).pop();
  const after = outside.find((el) => comment.compareDocumentPosition(el) & Node.DOCUMENT_POSITION_FOLLOWING);
  if (!before || !after) {
    return before ?? after ?? null;
  }
  const at = comment.getBoundingClientRect();
  return at.top - before.getBoundingClientRect().bottom <= after.getBoundingClientRect().top - at.bottom
    ? before
    : after;
}
