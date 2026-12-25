/**
 * The OAuth sign-in of a frame on another site. The popup is a page of its own, and the session its
 * callback sets is remark42's own site's, which a browser keeping third-party cookies apart never
 * shows to the frame. The popup therefore opens on the backend's start page, which tells this frame
 * the id of a sign-in bound to a verifier only this frame holds. Once the provider has brought the
 * reader back, the frame either sees the new account already, or redeems the sign-in for a session
 * of its own. See backend/app/rest/api/handoff.go.
 *
 * What is here is the exchange with the backend and the start page. The window itself, and the wait
 * for the reader to come back to it, are in oauth-signin.ts.
 */

import { BASE_URL } from '../../common/constants.config.ts';
import { probeSignedInUser } from '../../common/fetcher.ts';
import { forgetToken, framedHeaders } from '../../common/session.ts';
import type { User } from '../../common/types.ts';
import { errorMessages, RequestError } from '../../utils/errorUtils.ts';

/** What the start page posts to the frame, and what the frame answers it with */
export const HANDOFF_MESSAGE = 'remark42-handoff';
export const HANDOFF_ACK = 'remark42-handoff-ack';

export type HandoffPair = { verifier: string; challenge: string };

let ready: HandoffPair | null = null;
let making = false;

function base64url(bytes: Uint8Array): string {
  let s = '';
  bytes.forEach((b) => {
    s += String.fromCharCode(b);
  });
  return btoa(s).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

/**
 * Makes the verifier for the next sign-in ahead of the click. Its hash is computed asynchronously, and
 * a popup opened after waiting for it is no longer opened by the reader's click, so a browser blocks
 * it. Without WebCrypto, which needs https, nothing is made and the sign-in goes as it always did
 */
export function prepareHandoff(): void {
  if (ready || making || !window.crypto?.subtle || typeof TextEncoder === 'undefined') {
    return;
  }
  making = true;
  const verifier = base64url(window.crypto.getRandomValues(new Uint8Array(32)));
  window.crypto.subtle
    .digest('SHA-256', new TextEncoder().encode(verifier))
    .then(
      (digest) => {
        ready = { verifier, challenge: base64url(new Uint8Array(digest)) };
      },
      () => undefined,
    )
    .finally(() => {
      making = false;
    });
}

/** Takes the prepared verifier, one per sign-in, and starts making the next */
export function takeHandoff(): HandoffPair | null {
  const pair = ready;
  ready = null;
  prepareHandoff();
  return pair;
}

/**
 * The start page for the provider login the widget links to, or null for a link that is not one, or
 * one on plain http, where the frame cannot keep a session of its own and the login is used as it is.
 * It takes the same `from` and `site`, and goes on to exactly that login when it cannot hand over
 */
export function handoffStartURL(loginURL: string, challenge: string): string | null {
  let u: URL;
  try {
    u = new URL(loginURL, window.location.href);
  } catch {
    return null;
  }
  const m = u.pathname.match(/^(.*)\/auth\/([^/]+)\/login$/);
  if (!m || u.protocol !== 'https:') {
    return null;
  }
  u.pathname = `${m[1]}/auth/handoff/start`;
  u.searchParams.set('provider', decodeURIComponent(m[2]));
  u.searchParams.set('challenge', challenge);
  return u.toString();
}

/** The longest transaction id taken from the start page; the id is the server's, and opaque here */
const HANDOFF_TXN_MAX = 128;

/** The transaction id a message from the start page carries, or null for any other message */
export function handoffTxn(data: unknown): string | null {
  if (typeof data !== 'object' || data === null) {
    return null;
  }
  const { type, txn } = data as { type?: unknown; txn?: unknown };
  return type === HANDOFF_MESSAGE && typeof txn === 'string' && txn.length > 0 && txn.length <= HANDOFF_TXN_MAX
    ? txn
    : null;
}

/** How long a request of the handoff that did not get through waits before it is sent again */
export const HANDOFF_RETRY_DELAY_MS = 2000;
/** How many times it is sent again */
export const HANDOFF_RETRIES = 4;

/**
 * The shortest time between two status requests. The backend holds a pending one for a while, so
 * this only matters for an answer that comes back at once, as one through a proxy that does not
 * wait might, which would otherwise be asked again as fast as it answers
 */
export const HANDOFF_POLL_MIN_MS = 1000;

/**
 * How long the frame looks for the session of a sign-in it has redeemed, and how often: WebKit can show
 * script the XSRF cookie a moment after the answer that set it. The same goes for a redeem refused
 * because the frame shares the site's cookies, which also comes while the popup's callback response,
 * which sets that session, is still on its way to the browser
 */
export const HANDOFF_SETTLE_MS = 5000;
export const HANDOFF_SETTLE_POLL_MS = 250;

/** The start page gave the sign-in up before this frame answered, and went to the ordinary login */
export class HandoffCanceled extends Error {}

/** A sign-in the start page handed over: its transaction, and the verifier this frame holds for it */
export type Handoff = { txn: string; verifier: string };

type HandoffStatus = { status: 'pending' | 'done' | 'canceled'; user?: string };

const pause = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

/** What a sign-in fails with when nothing more is known: the reader sees the general message */
export function generalError(status?: number): RequestError {
  return new RequestError(errorMessages[0].defaultMessage as string, 0, status);
}

/** What a newer click makes of the attempt before it; nobody is shown this */
const left = () => new Error('Sign-in left');

/**
 * A call to the handoff routes. They answer the frame on its own origin and need nothing the fetcher
 * adds but the header saying the frame is framed, and their status code is the answer, which the
 * fetcher folds away for most codes.
 * A status that is not 2xx rejects with a RequestError carrying it
 */
async function call<T>(name: 'status' | 'redeem' | 'cancel', handoff: Handoff): Promise<T> {
  const res = await fetch(`${BASE_URL}/auth/handoff/${name}`, {
    method: 'POST',
    credentials: 'same-origin',
    headers: { ...framedHeaders(), 'Content-Type': 'application/json' },
    body: JSON.stringify(handoff),
  });
  if (!res.ok) {
    throw generalError(res.status);
  }
  return (res.status === 204 ? null : await res.json()) as T;
}

/** Tells the backend this frame will not redeem the sign-in. It forgets the sign-in by itself in time */
export function cancelHandoff(handoff: Handoff): void {
  call('cancel', handoff).catch(() => undefined);
}

/** Whether the backend answered a call with this status */
const isStatus = (e: unknown, status: number) => e instanceof RequestError && e.status === status;

/**
 * Whether the request did not get through, and can be sent again: a network failure, which fetch
 * throws as a TypeError, the rate limit, or a server or gateway error
 */
function isTransient(e: unknown): boolean {
  if (e instanceof TypeError) {
    return true;
  }
  return e instanceof RequestError && e.status !== undefined && (e.status === 429 || e.status >= 500);
}

/** Sends a request again while `passes` says its failure will pass and nothing replaced the attempt */
async function retried<T>(send: () => Promise<T>, passes: (e: unknown) => boolean, live: () => boolean): Promise<T> {
  for (let retries = 0;; retries++) {
    try {
      return await send();
    } catch (e) {
      if (!passes(e) || retries >= HANDOFF_RETRIES || !live()) {
        throw e;
      }
    }
    await pause(HANDOFF_RETRY_DELAY_MS);
    if (!live()) {
      throw left();
    }
  }
}

/** Waits for the provider to bring the reader back, and gives the id of the account they signed in as */
async function signedInAs(handoff: Handoff, live: () => boolean): Promise<string | undefined> {
  while (live()) {
    const asked = Date.now();
    let answer: HandoffStatus;
    try {
      answer = await call<HandoffStatus>('status', handoff);
    } catch (e) {
      if (!isTransient(e)) {
        throw e;
      }
      await pause(HANDOFF_RETRY_DELAY_MS);
      continue;
    }
    if (answer.status === 'pending') {
      await pause(Math.max(0, asked + HANDOFF_POLL_MIN_MS - Date.now()));
      continue;
    }
    if (!live()) {
      break;
    }
    if (answer.status === 'canceled') {
      throw new HandoffCanceled();
    }
    return answer.user;
  }
  throw left();
}

/**
 * The reader this frame's cookies are signed in as, null for none. Only a refusal says there is no
 * session for this site: 401 for none, 403 for one of another site served from this host. A request
 * that did not get through says nothing, and redeeming on it would move a frame that shares the
 * site's session onto one of its own
 */
function seenUser(live: () => boolean): Promise<User | null> {
  return retried(
    async () => {
      const { status, user } = await probeSignedInUser<User>();
      if (user) {
        return user;
      }
      if (status === 401 || status === 403) {
        return null;
      }
      throw generalError(status);
    },
    isTransient,
    live,
  );
}

/**
 * Signs this frame in as the account a handed over sign-in ends with. The session the frame sees
 * already is used when it is that account: on the same site, and wherever the browser sends
 * remark42's own cookies to the frame. Otherwise the sign-in is redeemed for a session of the
 * frame's own. An earlier session, of whoever, never counts
 *
 * @param live  whether this is still the reader's latest attempt
 */
export async function completeHandoff(handoff: Handoff, live: () => boolean): Promise<User> {
  const account = await signedInAs(handoff, live);
  const isAccount = (user: User | null): user is User => user !== null && user.id === account;

  const seen = await seenUser(live);
  if (isAccount(seen)) {
    // the frame goes on with the session its cookies carry; a token in memory is read ahead of
    // them and may be a session of another site
    forgetToken();
    cancelHandoff(handoff);
    return seen;
  }
  // a second click while the account was being looked up makes a new attempt, which this one
  // leaves to it instead of putting its own session in place
  if (!live()) {
    throw left();
  }

  /** Looks for the account until its session has had the time to arrive */
  const settled = async (): Promise<User | null> => {
    // the token in memory, if any, is the other session's
    forgetToken();
    const deadline = Date.now() + HANDOFF_SETTLE_MS;
    for (;;) {
      const user = await seenUser(live);
      if (isAccount(user) || Date.now() >= deadline || !live()) {
        return user;
      }
      await pause(HANDOFF_SETTLE_POLL_MS);
    }
  };

  try {
    // the rate limit answers ahead of the handler, so the transaction is still there to redeem
    await retried(() => call('redeem', handoff), (e) => isStatus(e, 429), live);
  } catch (e) {
    // the backend saw this frame send remark42's own session for the account, and gives no session
    // of the frame's own where that one is seen: the frame takes it
    if (!isStatus(e, 409)) {
      throw e;
    }
    const user = await settled();
    if (!isAccount(user)) {
      throw e;
    }
    cancelHandoff(handoff);
    return user;
  }
  const user = await settled();
  if (!isAccount(user)) {
    throw generalError();
  }
  return user;
}
