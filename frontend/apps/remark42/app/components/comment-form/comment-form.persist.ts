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

export function updatePersistedComments(id: string, value: string) {
  setJsonItem(LS_SAVED_COMMENT_VALUE, { ...getPersistedComments(), [id]: value });
}

export function removePersistedComment(id: string) {
  const comments = getPersistedComments() || null;
  if (comments) {
    delete comments[id];
  }
  setJsonItem(LS_SAVED_COMMENT_VALUE, comments);
}
