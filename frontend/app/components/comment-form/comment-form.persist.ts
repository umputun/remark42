import { getJsonItem, setJsonItem } from '../../common/local-storage.ts';
import { LS_SAVED_COMMENT_VALUE } from '../../common/constants.ts';

export function getPersistedComments() {
  return getJsonItem<Record<string, string>>(LS_SAVED_COMMENT_VALUE);
}

export function getPersistedComment(id: string | undefined): string | undefined {
  const comments = getPersistedComments();
  if (!comments || !id) {
    return;
  }

  return comments[id];
}

export function updatePersistedComments(id: string | undefined, value: string) {
  if (!id) {
    return;
  }

  setJsonItem(LS_SAVED_COMMENT_VALUE, { ...getPersistedComments(), [id]: value });
}

export function removePersistedComment(id: string | undefined) {
  if (!id) {
    return;
  }

  const comments = getPersistedComments() || null;
  if (comments) {
    delete comments[id];
  }
  setJsonItem(LS_SAVED_COMMENT_VALUE, comments);
}

/**
 * The unsaved text of each edit, with the published one it was made from. It is not stored: kept for longer than the
 * page is open, it could take back what was published since
 */
const edits = new Map<string, { published: string | undefined; text: string }>();

/**
 * What an edit starts from: its unsaved text, unless the comment has changed since.
 * @param published  undefined where the server leaves the text out, as it does for a guest when a comment is held
 */
export function editText(id: string, published: string | undefined): string | undefined {
  const edit = edits.get(id);
  if (edit && (published === undefined || edit.published === published)) {
    return edit.text;
  }
  edits.delete(id);
  return published;
}

export function keepEdit(id: string, published: string | undefined, text: string): void {
  edits.set(id, { published: edits.get(id)?.published ?? published, text });
}

/** Once an edit is saved, a text typed meanwhile into a form opened again is an edit of the saved one */
export function editSaved(id: string, published: string | undefined): void {
  const edit = edits.get(id);
  if (edit) {
    edit.published = published;
  }
}

export function dropEdit(id: string): void {
  edits.delete(id);
}
