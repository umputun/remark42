// What the widget knows right now, in one plain object. The widget's parts read `state`. The
// functions in comments.ts, user.ts and thread.ts change it through change(), which draws the
// widget again from it.
//
// `state` is typed read-only: its fields, its lists and its maps cannot be assigned outside
// change(), and the functions of comments-data.ts and user-data.ts do not take it. The type goes
// no further than that. It stops at the records, so `state.info.read_only = true` compiles, and
// the next rule is what forbids it. And TypeScript refuses a read-only list where a function
// wants one to change, but not a read-only field, so a function that changed a part of the state
// with no list in it would take `state`; thread.ts has none, its withCollapse returns the folds.
//
// One rule keeps redrawing cheap: a record is replaced and never edited in place. A comment, the
// reader, the post's info, a list of ids: each is a new object once it differs, so a part that
// was given the same object as last time knows it has nothing to draw.

import type { BlockedUser, Comment, CommentMode, PostInfo, Sorting, Theme, User } from '../common/types.ts';
import { LS_SORT_KEY } from '../common/constants.ts';
import { defaultSort } from '../common/settings.ts';
import { getItem } from '../common/local-storage.ts';
import { parseSorting } from '../common/sorting.ts';

/** where the loaded part of the thread ends */
export interface CommentsPage {
  /** comments on the server after the loaded ones, 0 when the whole thread is loaded */
  countLeft: number;
  /** the last loaded top-level comment, where the next page starts */
  lastComment: string;
  /** comments the server returned so far, replies and the comments of hidden users included */
  loaded: number;
  /** of those, the ones not deleted, which the server's count of the thread counts too */
  undeleted: number;
}

export interface CommentsState {
  sort: Sorting;
  /** the thread is being loaded with a preloader in its place */
  isFetching: boolean;
  /** why the last load with a preloader failed, until a load of the thread succeeds */
  loadError: unknown;
  /** why the last change of sort order failed, until the next one; the thread is on screen in the order before */
  sortError: unknown;
  page: CommentsPage;
  /** the top-level comments, in thread order */
  topComments: Comment['id'][];
  /** the replies to each comment that has any, in thread order */
  childComments: Record<Comment['id'], Comment['id'][]>;
  /** every comment the widget holds, by id. Edited in place: `revision` says when it changed */
  allComments: Record<Comment['id'], Comment>;
  /** the comment with a reply or edit form open */
  activeComment: null | { id: Comment['id']; state: CommentMode };
  pinnedComments: Comment['id'][];
  /** counts the changes to the comments, so a request can tell that its answer is out of date */
  revision: number;
}

export interface State {
  /** the reader, null when nobody is signed in */
  user: User | null;
  bannedUsers: BlockedUser[];
  hiddenUsers: Record<User['id'], User>;
  theme: Theme;
  info: PostInfo;
  /** threads the reader collapsed (true) or expanded (false) by hand */
  collapsedThreads: Record<Comment['id'], boolean>;
  /**
   * the newest comment's time the post had when the reader last read its thread on this device;
   * the comments after it are new. Null on the first visit and until the reader is known
   */
  lastVisit: string | null;
  comments: CommentsState;
  /** the comment the reader has just posted that holds the offer of a subscription to replies */
  subscriptionOffer: Comment['id'] | null;
}

export function createState(): State {
  return {
    user: null,
    bannedUsers: [],
    hiddenUsers: {},
    // remark.ts sets the document's before the first draw
    theme: 'light',
    info: { url: '', count: 0, read_only: false, first_time: '', last_time: '' },
    collapsedThreads: {},
    lastVisit: null,
    comments: {
      // the stored value is whatever the browser holds, and one the picker does not offer would go
      // to the server as it is
      sort: parseSorting(getItem(LS_SORT_KEY)) ?? defaultSort,
      isFetching: false,
      loadError: null,
      sortError: null,
      page: { countLeft: 0, lastComment: '', loaded: 0, undeleted: 0 },
      topComments: [],
      childComments: {},
      allComments: {},
      activeComment: null,
      pinnedComments: [],
      revision: 0,
    },
    subscriptionOffer: null,
  };
}

/** T with no field, list or map in it assignable, down to the records, which stay as the server types them */
type Shut<T> = T extends Comment | User | BlockedUser | PostInfo ? T
  : T extends (infer U)[] ? readonly Shut<U>[]
  : T extends object ? { readonly [K in keyof T]: Shut<T[K]> }
  : T;

/** the state as it is read */
export type ReadState = Shut<State>;

/** what changes the state: `fn` gets it to change, and the widget is drawn again once it returns */
export type Change = (fn: (s: State) => void) => void;

const live = createState();

/** the widget's state, to read */
export const state: ReadState = live;

let draw: () => void = () => undefined;

/** The widget's root says how it is drawn. Until then, and in the profile, a change draws nothing. */
export function setRedraw(fn: () => void): void {
  draw = fn;
}

/**
 * The one way to change the state: `fn` changes it, and then the widget is drawn again from it.
 * `fn` only changes the state, so it has nothing to throw: it waits for nothing, stores nothing in
 * the browser and calls no function that changes the state itself. If it throws all the same, what
 * it had changed stays in the state, the error goes to the caller and nothing is drawn.
 */
export const change: Change = (fn) => {
  fn(live);
  draw();
};
