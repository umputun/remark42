// The session this widget is signed in on: which of the two it is, the cookies script can read of it
// and the copy of the token kept in memory. A request asks here for the headers that carry it, and
// hands back the token its response brings.

import { clearAuthCookie, readCookies } from './cookies.ts';
import { BASE_URL, IS_THIRD_PARTY } from './constants.ts';
import {
  authHeaders,
  frameHeaders,
  JWT_HEADER,
  jwtLifetimeMs,
  jwtPayload,
  sameOrigin,
  xsrfToken,
} from './fetcher-core.ts';

/**
 * Cookie the backend keeps the JWT in. It is HttpOnly, so the widget never reads or writes it; the
 * name is here to clear what script can reach, which is the copy older versions of the widget wrote
 */
const JWT_COOKIE_NAME = 'JWT';
/** Cookie field with XSRF token */
export const XSRF_COOKIE = 'XSRF-TOKEN';
/**
 * The XSRF cookie of an embedded session: the session the backend gives a frame on another site
 * that does not see remark42's own, kept apart from the pair above. Its JWT is HttpOnly, like the
 * ordinary one
 */
export const EMBEDDED_XSRF_COOKIE = '__Host-XSRF-TOKEN-EMBEDDED';

/** The xsrf token of the named cookie a request carries, see xsrfToken */
export function readXsrfToken(name: string): string | undefined {
  return xsrfToken(readCookies(name));
}

/**
 * Whether this widget is framed by another host over https and calls its own origin: such a frame
 * says so to the backend, which gives it the embedded session
 */
function isFramed(): boolean {
  return Object.keys(framedHeaders()).length > 0;
}

/**
 * Whether this frame is on its embedded session. The backend serves a framed request from it unless
 * the request carries remark42's own session for the same account, and then expires it, so while its
 * XSRF cookie is here the frame is on it. Right after a sign-in in a frame that sees both, the two
 * XSRF cookies carry the same value, so either one matches the session the backend picks. A page that
 * is not framed is never served from it, though a browser may send it that cookie as well
 */
function isEmbeddedSession(): boolean {
  return isFramed() && Boolean(readCookies(EMBEDDED_XSRF_COOKIE)[0]);
}

/** Which session a request goes out on, or both of them for a sign-out */
export type SessionKind = 'embedded' | 'ordinary' | 'both';

/** The session the next request goes out on. Read it before the request: its response may expire it */
export function currentSession(): SessionKind {
  return isEmbeddedSession() ? 'embedded' : 'ordinary';
}

const xsrfCookie = (session: SessionKind) => (session === 'embedded' ? EMBEDDED_XSRF_COOKIE : XSRF_COOKIE);

/** The xsrf token of a session: all of it that script can see. A renewal keeps the token */
function sessionXsrf(session: SessionKind): string | undefined {
  return readXsrfToken(xsrfCookie(session));
}

/**
 * How many xsrf cookies of a session script can see. One fewer means that a session has ended, while their values also
 * change with a cookie of the same name that a site keeps on its parent domain
 */
export function countXsrfCookies(session: SessionKind): number {
  return readCookies(xsrfCookie(session)).filter(Boolean).length;
}

/** The header a framed widget sends with every request, see isFramed */
export function framedHeaders(): Record<string, string> {
  return frameHeaders(
    IS_THIRD_PARTY,
    window.location.protocol === 'https:',
    sameOrigin(BASE_URL, window.location.origin),
  );
}

/**
 * How long before its expiry the JWT in memory stops being sent beside a cookie session, in
 * milliseconds. The backend refuses an expired token sent in a header without looking at the
 * cookie, so stopping late ends the session and stopping early only hands the request to the cookie.
 */
export const JWT_HEADER_MARGIN_MS = 10 * 1000;

/** JWT token received from server and will be sent by each request, if it is present */
let activeJwtToken: string | undefined;
/** Client time after which `activeJwtToken` is left out of a request that has a cookie to go on */
let activeJwtStaleAt = Infinity;

/**
 * The headers that carry the session on a request.
 *
 * The jwt is kept in memory as well as in the backend's cookie, so a request still carries it where
 * storing cookies is disabled. Only the cookie can be renewed, so the copy in memory steps aside
 * before it expires and the request reaches the backend on the cookie alone. The xsrf cookie is the
 * sign that there is a cookie session to step aside for: without one the copy in memory is all the
 * request has, and it is sent for as long as it lasts. An embedded session has its own XSRF cookie,
 * and no token in memory: the backend sends none for it and would not read one.
 * @param session  the session the request goes out on, see currentSession
 * @param withToken  false leaves the copy in memory out, for a request about the cookies alone
 */
export function sessionHeaders(session: SessionKind, withToken = true): Record<string, string> {
  const xsrf = sessionXsrf(session);
  const stale = Boolean(xsrf) && Date.now() >= activeJwtStaleAt;
  const jwt = withToken && session !== 'embedded' && !stale ? activeJwtToken : undefined;
  return { ...framedHeaders(), ...authHeaders(jwt, xsrf) };
}

/**
 * Keeps the token a response brings, which the backend may do at any time. Nothing is written to a
 * cookie here: the cookies that carry the session across a reload are the backend's own, set with
 * the same response, the frame's own pair for a framed widget. The copy kept here only serves a
 * browser that stores no cookie
 * @param sentAt  when the request was sent. The token was issued after that moment, so it cannot
 *   expire sooner than its lifetime from there, however long the response took to arrive
 */
export function keepToken(res: Response, sentAt: number): void {
  const token = res.headers.get(JWT_HEADER);
  if (token === null) {
    return;
  }
  activeJwtToken = token;
  const lifetime = jwtLifetimeMs(jwtPayload(token));
  activeJwtStaleAt = lifetime === null ? Infinity : sentAt + lifetime - JWT_HEADER_MARGIN_MS;
}

/**
 * Forgets the session this document holds: the in-memory JWT and the auth cookies it can reach.
 * @param bothForms Clear the cookies in the form this context does not address as well, see
 * `clearAuthCookie`. For a sign-out, which has to hold whatever the backend answered
 */
export function dropSession(bothForms = false, session: SessionKind = 'both'): void {
  forgetToken();
  clearSessionCookies(bothForms, session);
}

/**
 * Forgets the JWT kept in memory, and nothing else. For the moment a frame moves to its embedded
 * session, when the token it holds is the other session's
 */
export function forgetToken(): void {
  activeJwtToken = undefined;
  activeJwtStaleAt = Infinity;
}

/**
 * Clears the auth cookies script can reach of the session that is gone, or of both a framed widget
 * may be on for a sign-out, which the backend answers by expiring both. A refusal names one session:
 * clearing the other would take the XSRF cookie of a session that is still live, in a browser that
 * files the frame's cookies as ordinary ones of the host. A page that is not framed leaves the
 * embedded one alone: it never reads it, and would otherwise take it from every frame on another site
 */
export function clearSessionCookies(bothForms = false, session: SessionKind = 'both'): void {
  if (isFramed() && session !== 'ordinary') {
    clearAuthCookie(EMBEDDED_XSRF_COOKIE, bothForms);
  }
  if (session === 'embedded') {
    return;
  }
  clearAuthCookie(JWT_COOKIE_NAME, bothForms);
  clearAuthCookie(XSRF_COOKIE, bothForms);
}
