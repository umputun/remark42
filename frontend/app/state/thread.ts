// Which threads the reader folded, kept in localStorage per site and page.

import type { Comment } from '../common/types.ts';
import { LS_COLLAPSE_KEY } from '../common/constants.ts';
import { getJsonItem, setItem } from '../common/local-storage.ts';
import { siteId, url } from '../common/settings.ts';
import { StaticStore } from '../common/static-store.ts';
import { change, state } from './state.ts';
import type { State } from './state.ts';

/**
 * The shape of the collapsed-threads record kept in localStorage.
 *
 * Collapsed comment ids are keyed by site and then by page url, nested instead of joined into one
 * string: any separator can also occur inside a site id or a url, and then "site_url_id" cannot be
 * taken apart again. Joined, a page whose url contains the separator loses its collapsed threads
 * on reload, and one page's entries can be read or deleted as another's.
 */
export type CollapsedComments = Record<string, Record<string, Comment['id'][]>>;

/**
 * Coerces whatever storage held into the nested shape.
 *
 * Anything else, a flat list included, reads as empty: collapsed threads are a view preference, so
 * re-expanding them once costs the reader nothing worth a migration.
 */
export function normalizeCollapsed(stored: unknown): CollapsedComments {
  if (typeof stored !== 'object' || stored === null || Array.isArray(stored)) {
    return {};
  }

  return stored as CollapsedComments;
}

/** The ids collapsed on one page. */
export function readCollapsed(stored: CollapsedComments, siteId: string, url: string): Comment['id'][] {
  const ids = stored[siteId]?.[url];

  // normalizeCollapsed checks the top level only, and a leaf of another type would otherwise
  // reach collapsedFrom, which iterates over it
  return Array.isArray(ids) ? ids : [];
}

/**
 * The record to store after collapsing `info` on one page.
 *
 * An empty list is dropped instead of stored: every page a reader collapses and expands again
 * would otherwise keep an entry of its own for good, and so would every site.
 */
export function writeCollapsed(
  stored: CollapsedComments,
  siteId: string,
  url: string,
  info: Comment['id'][],
): CollapsedComments {
  const site = { ...stored[siteId], [url]: info };
  const next = { ...stored, [siteId]: site };

  if (info.length === 0) {
    delete site[url];
  }
  if (Object.keys(site).length === 0) {
    delete next[siteId];
  }

  return next;
}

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

/** How many replies are under a comment, at every depth: what folding its thread hides. */
export function countReplies(
  childComments: Readonly<Record<string, readonly Comment['id'][] | undefined>>,
  id: Comment['id'],
): number {
  let count = 0;
  // the comments still to visit; a reply the state holds twice is counted once
  const pending = [...(childComments[id] ?? [])];
  const seen = new Set<Comment['id']>();
  while (pending.length > 0) {
    const replyId = pending.pop() as Comment['id'];
    if (seen.has(replyId) || replyId === id) continue;
    seen.add(replyId);
    count++;
    pending.push(...(childComments[replyId] ?? []));
  }
  return count;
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
  collapsed: boolean,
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

/** the threads the reader folded that a link opened for this page view; they stay folded in storage */
const openedForLink = new Set<Comment['id']>();

/**
 * Unfolds a linked comment and the threads it is inside, for this page view only: the reader's folds
 * stay stored, and the next visit shows them folded again.
 *
 * @param ids  the comment and its ancestors, or the comment alone when it is on the page already
 */
export function unfoldForLink(ids: readonly Comment['id'][]): void {
  const folded = ids.filter((id) => {
    const comment = state.comments.allComments[id];
    return comment !== undefined && isThreadCollapsed(state, comment);
  });
  if (folded.length === 0) {
    return;
  }
  for (const id of folded) {
    if (state.collapsedThreads[id] === true) {
      openedForLink.add(id);
    }
  }
  change((s) => {
    for (const id of folded) {
      s.collapsedThreads = withCollapse(s.collapsedThreads, id, false);
    }
  });
}

export function setCollapse(id: Comment['id'], collapsed: boolean): void {
  // the reader's own choice from now on, stored as they make it
  openedForLink.delete(id);
  change((s) => {
    s.collapsedThreads = withCollapse(s.collapsedThreads, id, collapsed);
  });
  // after the fold is drawn: a browser that refuses to store it loses the fold on the next visit only
  const folded = Object.keys(state.collapsedThreads).filter((key) => state.collapsedThreads[key]);
  folded.push(...openedForLink);
  setItem(LS_COLLAPSE_KEY, JSON.stringify(writeCollapsed(stored(), siteId, url, folded)));
}
