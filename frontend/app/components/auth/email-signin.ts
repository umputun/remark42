// The email sign-in from the address to the account. It sends the email, then the reader does one of
// two things with it: pastes the token into the form, or opens the link, which signs the browser in
// on a page of its own.

import { getSignedInUser, getUser } from '../../common/api.ts';
import { readXsrfToken, XSRF_COOKIE } from '../../common/session.ts';
import { sha1Hex } from '../../common/sha1.ts';
import type { User } from '../../common/types.ts';
import { takeSigninFirst } from '../../state/waiting-signins.ts';
import { RequestError, USER_MISMATCH } from '../../utils/errorUtils.ts';
import { emailSignin, verifyEmailSignin } from './auth.api.ts';
import { persistEmail, tokenStaysSignedIn } from './auth.utils.ts';

/** how often the cookie the link sets is looked for */
export const LINK_POLL_MS = 1000;

/**
 * The email sign-in of one form; `signin` shows the reader and is told whether this form signed them in, or rejects when
 * they can't be shown. After the link, which nothing in the form waits for, `refused` is told why
 */
export function createEmailSignin(
  signin: (user: User, made: boolean) => void | Promise<void>,
  refused: (reason: unknown) => void,
) {
  /** the address the last email went to */
  let sentTo = '';
  /** a request that may sign the reader in is on its way: a token signs in once */
  let confirming = false;
  let signedIn = false;
  /** stops looking for the link's cookie, null while nothing looks */
  let stopWatching: (() => void) | null = null;

  async function send(address: string, name: string, stay: boolean): Promise<void> {
    sentTo = address;
    await emailSignin(address, name, stay);
  }

  /**
   * Signs in with the token from the email, and rejects with why it was refused. A token signs in
   * once, so a second request with the same one is refused, and the events that can ask twice come
   * before the form is disabled: a call while one is under way does nothing
   */
  async function confirm(token: string): Promise<void> {
    if (confirming || signedIn) {
      return;
    }
    confirming = true;

    try {
      const { user, refusal } = await confirmedUser(token);
      try {
        await signin(user, refusal === undefined);
      } catch (e) {
        throw refusal ?? e;
      }
      signedIn = true;
    } finally {
      confirming = false;
    }
  }

  /** the reader signed in, and why the token was refused when the session is from before it */
  async function confirmedUser(token: string): Promise<{ user: User; refusal?: unknown }> {
    try {
      const user = await verifyEmailSignin(token, tokenStaysSignedIn(token));
      persistEmail(sentTo);
      return { user };
    } catch (e) {
      // a token refused as used may be the one that signed this browser in: its first request
      // went through and the user was not loaded after it. The session is what tells. It can
      // also belong to another account signed in from another tab, so the address typed here
      // is not kept for it
      const user = await getUser();
      if (user === null) {
        throw e;
      }
      return { user, refusal: e };
    }
  }

  /**
   * Looks for the sign-in the link makes, for as long as `on`. The link signs the browser in on a
   * page of its own, and this frame shares that page's cookies wherever the browser lets it. A new
   * XSRF cookie is the sign it happened: reading the cookie costs no request, so the user is loaded
   * only once it has changed. A browser keeps a hidden tab's timers slow, so the check also runs
   * when the reader comes back to it. That page also tells the open tabs, and then the user is
   * loaded whatever the cookie reads: a browser may show it to this frame a little later.
   */
  function watchLink(on: boolean): void {
    if (!on) {
      stopWatching?.();
      stopWatching = null;
      return;
    }
    if (stopWatching) {
      return;
    }

    let seen = readXsrfToken(XSRF_COOKIE);

    /** says whether it signed the reader in, which a check that finds that done already did not */
    async function check(told: boolean): Promise<boolean> {
      const current = readXsrfToken(XSRF_COOKIE);

      if (confirming || signedIn || (!told && (!current || current === seen))) {
        return false;
      }

      const previous = seen;
      // a cookie that does not lead to a user is not looked at again
      seen = current;
      confirming = true;

      try {
        const user = await getSignedInUser();
        // the link in the email signed in the account of the address typed here; a session from
        // another tab is another account, and the address is not kept for it
        if (sentTo && user.id === `email_${sha1Hex(sentTo)}`) {
          persistEmail(sentTo);
        }
        await signin(user, false);
        signedIn = true;
        return true;
      } catch (e) {
        // a refusal is the answer for this cookie, and the token from the email still works. A
        // request that did not get through, on the network or at the rate limit, is made again on
        // the next check
        if (e instanceof RequestError && e.code === USER_MISMATCH) {
          refused(e);
        } else if (!(e instanceof RequestError && (e.code === 401 || e.code === 403))) {
          seen = previous;
        }
        return false;
      } finally {
        confirming = false;
      }
    }

    /** the check under way, which a notice waits for instead of making a second one beside it */
    let checking: Promise<boolean> | null = null;
    const run = (told: boolean) => {
      checking ??= check(told).finally(() => {
        checking = null;
      });
      return checking;
    };
    const look = () => {
      run(false);
    };

    const timer = setInterval(look, LINK_POLL_MS);
    document.addEventListener('visibilitychange', look);
    window.addEventListener('focus', look);
    const stopTaking = takeSigninFirst(() => run(true));
    stopWatching = () => {
      clearInterval(timer);
      document.removeEventListener('visibilitychange', look);
      window.removeEventListener('focus', look);
      stopTaking();
    };
  }

  return { send, confirm, watchLink, confirming: () => confirming };
}
