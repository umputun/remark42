// Which comments came since the reader last read a page's thread on this device. The widget keeps,
// per site and page, the time of the newest comment the post had when the thread last loaded, and
// marks the comments posted after it. That time is the server's own, as the comments' times are,
// so a clock that is off on the reader's device moves nothing. It is kept in localStorage and
// nowhere else, as the comments the reader saw are nobody else's business.

import type { Comment, User } from '../common/types.ts';
import { IS_STORAGE_AVAILABLE, LS_LAST_VISIT_KEY } from '../common/constants.ts';
import { getJsonItem, setJsonItem } from '../common/local-storage.ts';
import { siteId, url } from '../common/settings.ts';
import { change, state } from './state.ts';

/** a page the reader read: its site, its url and the newest comment's time it had then */
export type Visit = [site: string, url: string, time: string];

/**
 * the pages remembered. Each page the reader reads adds one, so the oldest go first: a page left
 * for this many others since is read as if for the first time, and nothing on it is marked
 */
export const MAX_VISITS = 500;

/**
 * Coerces whatever storage held into a list of visits, the latest last. Anything else reads as no
 * visit at all: the reader then sees nothing marked once, which costs them nothing worth a migration.
 */
export function normalizeVisits(stored: unknown): Visit[] {
  if (!Array.isArray(stored)) return [];
  return stored.filter((v): v is Visit =>
    Array.isArray(v) && v.length === 3 && v.every((field: unknown) => typeof field === 'string')
  );
}

/** the time a visit to the page left, or null when the reader has not read the page's thread on this device */
export function lastVisitOf(visits: readonly Visit[], site: string, page: string): string | null {
  const visit = visits.find(([s, u]) => s === site && u === page);
  return visit ? visit[2] : null;
}

/**
 * The visits with one to the page at `time` as the latest. A time older than the one kept is not
 * taken: a load that left later than another can answer first.
 */
export function withVisit(visits: readonly Visit[], site: string, page: string, time: string): Visit[] {
  const kept = lastVisitOf(visits, site, page);
  const latest = kept !== null && compareTimes(kept, time) > 0 ? kept : time;
  const others = visits.filter(([s, u]) => s !== site || u !== page);
  return [...others, [site, page, latest] as Visit].slice(-MAX_VISITS);
}

const TIME = /^(\d{4,}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d{1,9}))?(Z|[+-]\d{2}:\d{2})$/i;

/** the instant a time of the server stands for, as milliseconds and the nanoseconds the milliseconds leave out */
function instant(time: string): [number, number] | null {
  const parts = TIME.exec(time);
  if (!parts) return null;
  const ms = Date.parse(parts[1] + parts[3]);
  if (Number.isNaN(ms)) return null;
  const fraction = (parts[2] || '').padEnd(9, '0');
  return [ms + Number(fraction.slice(0, 3)), Number(fraction.slice(3))];
}

/**
 * Below 0 when `a` is earlier than `b`, above 0 when later, 0 at the same instant, and NaN when
 * either is not a time of the server. The server gives times to the nanosecond, which a Date cuts
 * to the millisecond, and two comments can be posted within one.
 */
export function compareTimes(a: string, b: string): number {
  const x = instant(a);
  const y = instant(b);
  if (!x || !y) return NaN;
  return x[0] - y[0] || x[1] - y[1];
}

/**
 * Whether a comment came after the visit that left `since`: one that none of `readers` posted, and
 * that is still there to read. Nothing is new on the reader's first visit to a page. Nor is a comment
 * held for approval, which an administrator sees: the server leaves it out of the post's newest
 * comment until it is approved, so it would stay new on every visit
 */
export function isNewSince(comment: Comment, since: string | null, readers: ReadonlySet<User['id']>): boolean {
  if (since === null || comment.delete || comment.hidden || comment.pendingApproval) return false;
  if (readers.has(comment.user.id)) return false;
  return compareTimes(comment.time, since) > 0;
}

/**
 * the readers this document has shown. A reader who posts and then signs out, here or in another
 * frame, is still the one who wrote those comments
 */
const readers = new Set<User['id']>();

/** keeps the reader the widget shows now among the readers whose comments are never new */
export function noteReader(user: User | null): void {
  if (user) readers.add(user.id);
}

/** whether a comment of the thread came after the reader's last visit, by the state as it is now */
export function isNewComment(comment: Comment): boolean {
  return isNewSince(comment, state.lastVisit, readers);
}

/** whether this document reads a page's thread, the one kind of load that moves the mark */
let visiting = false;
/** the time this document stored last, so an answer that moved nothing writes nothing */
let written: string | undefined;

const stored = () => normalizeVisits(getJsonItem<unknown>(LS_LAST_VISIT_KEY));

/**
 * Takes the time the reader's last visit to this page left, once, before the thread's first load
 * moves it; from then on fetchComments and reloadComments move it, and nothing Show more loads does.
 * Null on the first visit, and when the browser keeps the widget from storing anything.
 */
export function startVisit(): string | null {
  if (!IS_STORAGE_AVAILABLE) return null;
  visiting = true;
  return lastVisitOf(stored(), siteId, url);
}

/** marks the comments that came after `since` */
export function showNewSince(since: string | null): void {
  change((s) => {
    s.lastVisit = since;
  });
}

/**
 * Stores the newest comment's time a load of fetchComments or reloadComments brought with it. A post
 * with no comment yet gives the zero time, so its first comments are new on the next visit. Nothing
 * Show more loads moves it: its time is the post's newest comment, which can be a reply to a thread
 * loaded before and never drawn.
 */
export function rememberVisit(time: string | undefined): void {
  if (!visiting || !time || time === written) return;
  setJsonItem(LS_LAST_VISIT_KEY, withVisit(stored(), siteId, url, time));
  written = time;
}
