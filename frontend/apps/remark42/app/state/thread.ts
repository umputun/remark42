// Which threads the reader folded, kept in localStorage per site and page.

import type { Comment } from '../common/types.ts';
import { LS_COLLAPSE_KEY } from '../common/constants.ts';
import { getJsonItem, setItem } from '../common/local-storage.ts';
import { siteId, url } from '../common/settings.ts';
import { StaticStore } from '../common/static-store.ts';
import { normalizeCollapsed, readCollapsed, writeCollapsed } from './collapse-store.ts';
import { change, state } from './state.ts';
import type { State } from './state.ts';

// getJsonItem and not a bare parse: the value is whatever is in the browser's storage, and a
// throw here would leave the widget with no thread at all over a view preference
const stored = () => normalizeCollapsed(getJsonItem<unknown>(LS_COLLAPSE_KEY));

/** Whether a thread is folded: as the reader left it, or by its score when they never touched it. */
export function isThreadCollapsed(s: Pick<State, 'collapsedThreads'>, comment: Comment): boolean {
  const collapsed = s.collapsedThreads[comment.id];
  if (collapsed !== null && collapsed !== undefined) {
    return collapsed;
  }
  return (comment.score || 0) <= StaticStore.config.critical_score;
}

/** The folds as stored: every id in the list is folded, and anything folded before is forgotten. */
export function collapsedFrom(ids: Comment['id'][]): State['collapsedThreads'] {
  const collapsed: State['collapsedThreads'] = {};
  for (const id of ids) {
    collapsed[id] = true;
  }
  return collapsed;
}

/** The folds with one thread folded or unfolded. Unfolding stores false: the reader's choice outranks the score. */
export function withCollapse(
  folds: State['collapsedThreads'],
  id: Comment['id'],
  collapsed: boolean
): State['collapsedThreads'] {
  return { ...folds, [id]: collapsed };
}

/** takes the folds the reader left on this page before */
export function restoreCollapsedThreads(): void {
  const folds = collapsedFrom(readCollapsed(stored(), siteId, url));
  change((s) => {
    s.collapsedThreads = folds;
  });
}

export function setCollapse(id: Comment['id'], collapsed: boolean): void {
  change((s) => {
    s.collapsedThreads = withCollapse(s.collapsedThreads, id, collapsed);
  });
  // after the fold is drawn: a browser that refuses to store it loses the fold on the next visit only
  const folded = Object.keys(state.collapsedThreads).filter((key) => state.collapsedThreads[key]);
  setItem(LS_COLLAPSE_KEY, JSON.stringify(writeCollapsed(stored(), siteId, url, folded)));
}
