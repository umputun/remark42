// Signing in with a provider in a window of its own. The widget cannot see what happens in it, so it
// waits for one of two things: the window hands the sign-in over by a message, and auth.handoff.ts
// takes it from there, or the window closes, and the reader is asked for again.

import { getUser } from '../../common/api.ts';
import type { User } from '../../common/types.ts';
import { RequestError } from '../../utils/errorUtils.ts';
import {
  cancelHandoff,
  completeHandoff,
  generalError,
  type Handoff,
  HANDOFF_ACK,
  HandoffCanceled,
  handoffStartURL,
  handoffTxn,
  takeHandoff,
} from './auth.handoff.ts';

/** The code of the error a blocked sign-in window rejects with */
export const POPUP_BLOCKED = 'popup-blocked';

/** How long after a closed window that signed nobody in the reader is asked for again */
const RETRY_MS = 60 * 1000;
/** How long a sign-in is waited for */
const GIVE_UP_MS = 5 * 60 * 1000;

/**
 * One click on a provider. With a verifier the popup opens on the handoff start page, and once that
 * page has told this frame its transaction, the transaction decides the outcome. A second click makes
 * a new attempt and leaves the earlier one
 */
type Attempt = { popup: Window; verifier: string | null; txn: string | null; handedOver: boolean };
let attempt: Attempt | null = null;
/** whether a click is waited for already: that wait then goes on with the newest attempt */
let waiting = false;

/** what the page a completed login ends on, iframe.html?selfClose, tells the frame that opened its window */
export const SIGNED_IN_MESSAGE = 'remark42-signed-in';

/** who the sign-in ended with, and whether a window signed them in or the browser was found signed in once it closed */
export type OauthResult = { user: User; made: boolean };

/** Opens the provider's login and gives the user it ended with, or null when an earlier click's promise will */
export function oauthSignin(url: string): Promise<OauthResult | null> {
  const pair = takeHandoff();
  const start = pair ? handoffStartURL(url, pair.challenge) : null;
  const popup = window.open(start ?? url);

  // a browser that blocks the window says so with null, or with a window closed from the start
  if (!popup || popup.closed) {
    return Promise.reject(new RequestError(POPUP_BLOCKED));
  }
  attempt = { popup, verifier: start && pair ? pair.verifier : null, txn: null, handedOver: false };

  return waiting ? Promise.resolve(null) : waitForUser();
}

/** Waits for the newest attempt to end, however many clicks that takes, and gives up after GIVE_UP_MS */
function waitForUser(): Promise<OauthResult> {
  waiting = true;

  return new Promise((resolve, reject) => {
    // of this wait alone: another can start while a request of this one is still on its way
    let stopped = false;
    let retry: ReturnType<typeof setTimeout> | undefined;
    let signedIn = false;

    function stop() {
      stopped = true;
      waiting = false;
      document.removeEventListener('visibilitychange', lookAtWindow);
      window.removeEventListener('focus', lookAtWindow);
      window.removeEventListener('message', handleMessage);
      clearTimeout(retry);
      clearTimeout(giveUp);
    }

    function handleMessage(evt: MessageEvent) {
      // the source is not checked, since the window is closing: it can be gone, and only a window opened here says this
      if (evt.origin === window.location.origin && evt.data?.type === SIGNED_IN_MESSAGE) {
        signedIn = true;
        return;
      }
      const a = attempt;
      if (!a?.verifier || a.txn || evt.source !== a.popup || evt.origin !== window.location.origin) {
        return;
      }
      const txn = handoffTxn(evt.data);
      if (!txn) {
        return;
      }
      a.txn = txn;
      a.handedOver = true;
      a.popup.postMessage({ type: HANDOFF_ACK, txn }, window.location.origin);
      takeOver(a, { txn, verifier: a.verifier });
    }

    async function takeOver(a: Attempt, handoff: Handoff) {
      const live = () => !stopped && attempt === a;
      try {
        const user = await completeHandoff(handoff, live);
        if (!live()) {
          return;
        }
        // only now: the popup may still be storing the callback's cookies until the sign-in
        // is through, and the done page closes itself anyway
        closePopup(a.popup);
        resolve({ user, made: true });
        stop();
      } catch (e) {
        if (!live()) {
          cancelHandoff(handoff);
          return;
        }
        if (e instanceof HandoffCanceled) {
          // the popup went on to the ordinary login without this frame, which waits for it as
          // before. The popup may have closed already, while this frame was not looking
          a.handedOver = false;
          lookAtWindow();
          return;
        }
        reject(withCode(e));
        stop();
      }
    }

    /** asks who is signed in once the reader is back from a window that closed */
    async function lookAtWindow() {
      // once the popup has handed the sign-in over, the sign-in alone says how it ended
      if (attempt?.handedOver || !document.hasFocus() || document.hidden || !attempt?.popup.closed) {
        return;
      }
      const user = await getUser();
      // the deadline can pass, or a newer window hand its sign-in over, while the request is on its way
      if (stopped || attempt?.handedOver) {
        return;
      }
      clearTimeout(retry);
      if (user === null) {
        retry = setTimeout(lookAtWindow, RETRY_MS);
        return;
      }
      resolve({ user, made: signedIn });
      stop();
    }

    // the retry above goes on for as long as nobody is signed in, which is for good where the widget
    // is embedded cross-domain and never sees the cookie: without a deadline it would ask
    // /auth/status, and /api/v1/user once signed in, for the life of the page
    const giveUp = setTimeout(() => {
      stop();
      reject(generalError());
    }, GIVE_UP_MS);

    document.addEventListener('visibilitychange', lookAtWindow);
    window.addEventListener('focus', lookAtWindow);
    window.addEventListener('message', handleMessage);
  });
}

function closePopup(popup: Window) {
  try {
    popup.close();
  } catch {
    // the provider may have cut the popup off from this frame
  }
}

/**
 * The error with a code, which the panel shows a message for. A request that never got an answer gets
 * the one the fetcher gives it, and anything else, such as a proxy's page that is not JSON, the
 * general one
 */
function withCode(e: unknown): RequestError {
  if (e instanceof RequestError) {
    return e;
  }
  if (e instanceof TypeError) {
    return new RequestError('fetch-error');
  }
  return generalError();
}
