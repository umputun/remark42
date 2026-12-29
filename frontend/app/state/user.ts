// What the widget does with the reader and with the users they block or hide: each function talks
// to the server where it has to and then changes the state, which draws the widget again.

import * as api from '../common/api.ts';
import { LS_HIDDEN_USERS_KEY } from '../common/constants.ts';
import { setJsonItem } from '../common/local-storage.ts';
import { watchReader } from '../common/fetcher.ts';
import { currentSession, dropSession, type SessionKind, sessionXsrf } from '../common/session.ts';
import { type BlockDuration, type BlockedUser, CommentMode, type Theme, type User } from '../common/types.ts';
import { logout } from '../components/auth/auth.api.ts';
import { resetPersistedEmail } from '../components/auth/auth.utils.ts';
import { getHiddenUsers } from '../utils/hidden-users.ts';
import { reloadComments } from './comments.ts';
import { patchAuthor, patchComments } from './comments-data.ts';
import { noteReader } from './visits.ts';
import { createReaderSync } from './reader-sync.ts';
import { change, type CommentsPage, state } from './state.ts';
import { addHidden, removeHidden, setSubscribed } from './user-data.ts';
import { takeSignin } from './waiting-signins.ts';

/** the page loaded last as the session of the reader shown ended: every load of comments puts another in its place */
let pageAtEnd: CommentsPage | undefined;

/**
 * Shows another reader. The comments are loaded again, since votes and the actions offered on a
 * comment depend on who reads them. Nothing waits for that: the reader has changed either way, and
 * a failed request leaves the comments loaded before it on screen.
 *
 * An edit left open when its author's session ended goes on once they sign in again, over the comments
 * already loaded for them, unless a guest's were loaded since. Loaded again, the comments can leave the
 * edited one out of those shown first
 */
function showReader(user: User | null, closeForm: boolean) {
  noteReader(user);
  const form = state.comments.activeComment;
  const isEdit = form?.state === CommentMode.Edit;
  const goesOn = isEdit && !closeForm && state.comments.allComments[form.id]?.user.id === user?.id;
  change((s) => {
    s.user = user;
    if (closeForm || (isEdit && !goesOn)) s.comments.activeComment = null;
    // the offer was made to the reader who posted the comment
    s.subscriptionOffer = null;
  });
  if (goesOn && state.comments.page === pageAtEnd) {
    return;
  }
  reloadComments().catch((e: unknown) => {
    console.error('Remark42: failed to reload comments', e);
  });
}

/**
 * Shows nobody once the reader's session has ended. The open form keeps its text for when they sign in again, and so
 * the comments are not loaded for a guest: the edit of a comment held for a moderator would go with the comment
 */
function showSessionEnded() {
  // told once more, it would take a guest's comments for the reader's
  if (state.user) {
    pageAtEnd = state.comments.page;
  }
  noteReader(null);
  change((s) => {
    s.user = null;
    s.subscriptionOffer = null;
  });
}

const readerSync = createReaderSync({
  channel: () => (typeof BroadcastChannel === 'function' ? BroadcastChannel : undefined),
  getUser: () => api.getUser(),
  takeSignin,
  dropSession: () => dropSession(),
  shown: () => state.user,
  end: showSessionEnded,
  show(user, before, reason) {
    const same = user?.id === before?.id;
    if (same && (state.user?.id === user?.id || state.comments.page === pageAtEnd)) {
      noteReader(user);
      change((s) => {
        s.user = user;
      });
      return;
    }
    const { activeComment: form, allComments } = state.comments;
    const othersEdit = form?.state === CommentMode.Edit && allComments[form.id]?.user.id !== user?.id;
    // the text of an edit is kept nowhere else, so once its author's session ended it waits for them
    if ((reason === 'expired' || reason === 'replaced') && (user === null || othersEdit)) {
      return;
    }
    // with nobody shown before, a form waits for a sign-in, and the one whose request was refused says why
    showReader(user, !same && before !== null && reason !== 'replaced');
  },
});

/** Makes this frame show the reader that signed in or out in another one, and tell the others */
export const followReaderAcrossFrames = readerSync.follow;

/** the session this frame loaded with, and its xsrf token */
let loadedWith: { session: SessionKind; xsrf: string | undefined } | undefined;

/**
 * Shows nobody once the server refuses the reader's session. The browser may hold another one, of another account,
 * and the next request would go out on it; a request refused for that has the reader looked up. Called before the
 * configuration is asked for, as the answer to that may already end the session
 */
export function followSessionEnd(): void {
  const session = currentSession();
  loadedWith = { session, xsrf: sessionXsrf(session) };
  watchReader({
    shown: () => state.user?.id,
    ended() {
      if (state.user) {
        showSessionEnded();
        readerSync.announce('expired');
      }
    },
    replaced: () => readerSync.lookUp('replaced'),
  });
}

/**
 * Finds out who is signed in as the widget loads. When the session it loaded with is gone by then, a tab that still
 * shows its reader has to know: its next request would go out on another session the browser holds
 */
export async function fetchUser(): Promise<User | null> {
  const user = await api.getUser();
  if (loadedWith?.xsrf && sessionXsrf(loadedWith.session) !== loadedWith.xsrf) {
    readerSync.announce('expired');
  }
  noteReader(user);
  change((s) => {
    s.user = user;
  });
  return user;
}

/** how many sign-ins this frame completed itself, as opposed to one another frame reported */
let signInsHere = 0;

export function signInsCompletedHere(): number {
  return signInsHere;
}

export async function signin(user: User): Promise<void> {
  signInsHere += 1;
  showReader(user, false);
  readerSync.announce('signin');
}

/**
 * Ends the session and then shows the reader as signed out. The same for the button above the
 * comments and for a sign-out asked for in the profile: the profile is a document of its own, which
 * is removed as it closes, and it leaves the request to this one
 */
export async function signout(): Promise<void> {
  await logout();
  resetPersistedEmail();
  showReader(null, true);
  readerSync.announce('signout');
}

/** @param reader  the id of the reader who asked, see setSubscribed */
export function setUserSubscribed(
  reader: User['id'] | undefined,
  channel: 'email' | 'telegram',
  subscribed: boolean,
): void {
  change((s) => setSubscribed(s, reader, channel, subscribed));
}

export function setTheme(theme: Theme): void {
  change((s) => {
    s.theme = theme;
  });
}

/** how many blocks and unblocks this frame has sent, and their answers: a list from before one of them lacks it */
let blocksSent = 0;
let blocksAnswered: Promise<void> = Promise.resolve();

function sendBlock(request: Promise<unknown>): Promise<unknown> {
  blocksSent += 1;
  blocksAnswered = Promise.all([blocksAnswered, request.catch(() => undefined)]).then(() => undefined);
  return request;
}

/**
 * the users blocked on the site, for the settings. The loaded comments say whether their author is blocked as it was
 * when they were loaded, and someone else may have blocked or unblocked users since, so they are brought up to date
 */
export async function fetchBlockedUsers(): Promise<BlockedUser[]> {
  let blocked: BlockedUser[];
  let sentBefore: number;
  do {
    sentBefore = blocksSent;
    await blocksAnswered;
    blocked = (await api.getBlocked()) || [];
  } while (blocksSent !== sentBefore);
  const listed = new Set(blocked.map((user) => user.id));
  change((s) => {
    const authors = Object.values(s.comments.allComments).map((comment) => comment.user);
    const outdated = authors.filter((user) => Boolean(user.block) !== listed.has(user.id)).map((user) => user.id);
    new Set(outdated).forEach((id) => patchAuthor(s.comments, id, { block: listed.has(id) }));
  });
  return blocked;
}

export async function blockUser(id: User['id'], ttl: BlockDuration): Promise<void> {
  await sendBlock(api.blockUser(id, ttl));
  change((s) => patchAuthor(s.comments, id, { block: true }));
}

export async function unblockUser(id: User['id']): Promise<void> {
  await sendBlock(api.unblockUser(id));
  change((s) => patchAuthor(s.comments, id, { block: false }));
}

export async function setVerifiedStatus(id: User['id'], verified: boolean): Promise<void> {
  await (verified ? api.setVerifiedStatus(id) : api.removeVerifiedStatus(id));
  change((s) => patchAuthor(s.comments, id, { verified }));
}

/** takes the users the reader hid before, from the browser's storage */
export function fetchHiddenUsers(): void {
  const hidden = getHiddenUsers();
  change((s) => {
    s.hiddenUsers = hidden;
  });
}

/**
 * Makes this frame follow the hidden users another one changes: the reader's profile, a document of
 * its own, or the widget in another tab. The browser tells every other frame of the origin when the
 * record changes, and the comments are loaded again, since loading is what marks the hidden ones
 */
export function followHiddenUsersAcrossFrames(): void {
  window.addEventListener('storage', (event) => {
    // a key of null is the whole storage cleared
    if (event.key !== LS_HIDDEN_USERS_KEY && event.key !== null) {
      return;
    }
    fetchHiddenUsers();
    reloadComments().catch((e: unknown) => {
      console.error('Remark42: failed to reload comments', e);
    });
  });
}

export function hideUser(user: User): void {
  setJsonItem(LS_HIDDEN_USERS_KEY, { ...getHiddenUsers(), [user.id]: user });
  change((s) => {
    addHidden(s, user);
    const theirs = Object.values(s.comments.allComments).filter((comment) => comment.user.id === user.id);
    patchComments(
      s.comments,
      theirs.map((comment) => comment.id),
      { hidden: true },
    );
  });
}

/** their comments come back when the thread is loaded again, as closing the settings does */
export function unhideUser(id: User['id']): void {
  const hidden = getHiddenUsers();
  if (Object.prototype.hasOwnProperty.call(hidden, id)) {
    delete hidden[id];
  }
  setJsonItem(LS_HIDDEN_USERS_KEY, hidden);
  change((s) => removeHidden(s, id));
}
