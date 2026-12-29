// The edit form on the page. The text in it is kept nowhere else, so what would take the form away without the reader
// closing it waits until they do.

import type { Comment } from '../common/types.ts';

let open: { id: Comment['id'] } | null = null;
let closed: () => void = () => {};

/** the comment whose edit form is on the page, if any */
export function editedComment(): Comment['id'] | undefined {
  return open?.id;
}

/** Sets what is done each time an edit form is off the page and no other has taken its place */
export function onEditClosed(fn: () => void): void {
  closed = fn;
}

/** A comment says that its edit form is on the page. Returns what the comment calls once the form is off it */
export function editOpened(id: Comment['id']): () => void {
  const form = { id };
  open = form;
  return () => {
    if (open !== form) {
      return;
    }
    open = null;
    // the form goes while the widget is being drawn
    queueMicrotask(() => {
      if (!open) {
        closed();
      }
    });
  };
}
