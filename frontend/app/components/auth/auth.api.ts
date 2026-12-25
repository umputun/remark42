import type { User } from '../../common/types.ts';

import { authFetcher, probeSignedInUser } from '../../common/fetcher.ts';
import { currentSession, dropSession } from '../../common/session.ts';
import { siteId } from '../../common/settings.ts';
import { getSignedInUser } from '../../common/api.ts';
import { RequestError } from '../../utils/errorUtils.ts';

const EMAIL_SIGNIN_ENDPOINT = '/email/login';
const TELEGRAM_SIGNIN_ENDPOINT = '/telegram/login';

/** How long a sign-in asks for the user again while its session is refused, and how often */
export const SIGNIN_SETTLE_MS = 3000;
export const SIGNIN_SETTLE_POLL_MS = 100;

/**
 * The user a sign-in endpoint answers with is the auth library's own shape, which carries the
 * admin flag under `attrs` rather than as `admin`, so storing it made an admin a regular user
 * until the next page load (#2205). Each sign-in loads the user from the API instead. It goes to
 * `/user` directly rather than through `getUser`, whose `/auth/status` probe has nothing to tell
 * straight after a sign-in has succeeded
 */
async function signin(endpoint: string, query: Record<string, string>): Promise<User> {
  await authFetcher.get(endpoint, query);

  // WebKit reads document.cookie from a copy it updates apart from this answer, so the next request
  // can go out without the XSRF token the answer has set. The backend refuses it with a 401, which
  // the fetcher would take for the end of the session and clear its cookies. The user is asked for
  // without that until the token is there. A JWT the answer brought is sent as well: it is all a
  // browser without cookies has, though a frame on its embedded session needs the XSRF token even so.
  // Any other failure is left to the last request, which reports it the usual way
  const deadline = Date.now() + SIGNIN_SETTLE_MS;
  while (Date.now() < deadline) {
    const { status, user } = await probeSignedInUser<User>(true).catch(() => ({ status: 0, user: undefined }));
    if (user) {
      return user;
    }
    if (status !== 401) {
      break;
    }
    await new Promise((resolve) => setTimeout(resolve, SIGNIN_SETTLE_POLL_MS));
  }
  return getSignedInUser();
}

/**
 * The query that sets how long a sign-in lasts. Unless the reader chose to stay signed in, the
 * server is asked for session cookies, which the browser drops when it ends the session; otherwise
 * the request is the one it always was, and the cookies last as long as the site configured
 */
function lifetime(stay: boolean): Record<string, string> {
  return stay ? {} : { session: '1' };
}

export function anonymousSignin(user: string, stay: boolean): Promise<User> {
  return signin('/anonymous/login', { user, aud: siteId, ...lifetime(stay) });
}

/**
 * First step of two of `email` authorization. The link in the email signs in for as long as this
 * request asked
 */
export function emailSignin(email: string, username: string, stay: boolean): Promise<unknown> {
  return authFetcher.get(EMAIL_SIGNIN_ENDPOINT, { address: email, user: username, ...lifetime(stay) });
}

/**
 * Second step of two of `email` authorization. The server takes the lifetime from this request
 * and not from the token, so it is given the choice the first step was sent with
 */
export function verifyEmailSignin(token: string, stay: boolean): Promise<User> {
  return signin(EMAIL_SIGNIN_ENDPOINT, { token, ...lifetime(stay) });
}

/**
 * First step of two of `telegram` authorization
 */
export function getTelegramSigninParams(): Promise<{
  bot: string;
  token: string;
}> {
  return authFetcher.get(TELEGRAM_SIGNIN_ENDPOINT);
}

/**
 * Second step of two of `telegram` authorization
 */
export function verifyTelegramSignin(token: string): Promise<User> {
  return signin(TELEGRAM_SIGNIN_ENDPOINT, { token });
}

/**
 * How long a sign-out request that failed waits before it is sent once more, in milliseconds. The
 * backend takes two requests a second on its auth routes from one address and answers the rest
 * with 429
 */
export const LOGOUT_RETRY_DELAY_MS = 1000;

/** A sign-out the backend refused is its answer. Anything else did not reach the logout handler */
function isRefused(e: unknown): boolean {
  return e instanceof RequestError && (e.code === 401 || e.code === 403);
}

/**
 * Signs out, and forgets the session locally whatever the server answers. With the JWT sent as a
 * header, an expired token is refused with 403, and a fetcher that kept it would sign the reader
 * back in on the next page load. The refusal is not passed on either: callers clear the signed-in
 * state only once this resolves, and the credentials are gone by then.
 *
 * Only the backend can expire its HttpOnly cookie, so a request that failed, on the network or at
 * the rate limit, is sent a second time. The cookie script can reach is cleared in both its forms
 * whatever came of the request. A frame on its own session leaves the site's alone: the backend
 * ends that one wherever the browser lets the frame reach it, and a script that cleared its XSRF
 * cookie where the browser keeps its JWT out of the frame would leave remark42's site half signed in
 */
export function logout(): Promise<void> {
  const request = () => authFetcher.get<void>('/logout');
  // read now: the response expires the frame's own pair
  const session = currentSession() === 'embedded' ? 'embedded' : 'both';

  return request()
    .catch((e) => {
      if (isRefused(e)) {
        return undefined;
      }
      return new Promise((resolve) => setTimeout(resolve, LOGOUT_RETRY_DELAY_MS)).then(request);
    })
    .catch(() => undefined)
    .finally(() => dropSession(true, session));
}
