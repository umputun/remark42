// The two things the widget does with cookies: it reads the ones the backend leaves in reach of
// script, and it expires them when the session is gone. It writes none of its own.

import { IS_THIRD_PARTY } from './constants.ts';

/**
 * Every cookie of a name the page can read, decoded, in the order the browser lists them.
 *
 * A page is given every cookie whose domain and path cover it, and two of them can share a name: a
 * site that sets a cookie on its parent domain hands it to a page on any of its subdomains as well,
 * listed beside that host's own cookie of the same name and, when it is older, ahead of it.
 *
 * A value that is not valid percent-encoding is handed back raw. `decodeURIComponent` throws on
 * one, and the caller reads the xsrf cookie while building a request: a throw there would fail every
 * API call for as long as the cookie is there, and anything else on the page can write it.
 */
export function readCookies(name: string, cookies = document.cookie): string[] {
  return cookies
    .split('; ')
    .filter((pair) => pair.startsWith(`${name}=`))
    .map((pair) => {
      const raw = pair.slice(name.length + 1);
      try {
        return decodeURIComponent(raw);
      } catch {
        return raw;
      }
    });
}

/**
 * Expires an auth cookie script can reach: the backend's XSRF cookies, and the pair older versions of
 * the widget wrote. The backend expires its HttpOnly cookies itself.
 * @param bothForms Expire the form this context does not address as well. A frame on another host
 * of the page's site holds the backend's cookie in both forms, and a sign-out the backend did not
 * answer has to leave neither
 */
export function clearAuthCookie(name: string, bothForms = false): void {
  const isSecure = window.location.protocol === 'https:';
  for (const attributes of authCookieForms(IS_THIRD_PARTY, isSecure, bothForms)) {
    document.cookie = `${name}=; ${attributes}; expires=${new Date(0).toUTCString()}`;
  }
}

/**
 * The attributes that address an auth cookie in the context the widget is running in. `Partitioned`
 * has to match the cookie being expired, or the browser treats the write as a different cookie and
 * leaves the original in place; it requires Secure, so over http a cookie has one form only.
 *
 * `SameSite` follows the embedding. Strict is right when the widget and the page share an origin. A
 * third-party frame needs `None`, which browsers only honour with `Secure`, plus `Partitioned` to
 * survive third-party cookie blocking. Over http in a third-party frame there is no combination that
 * works, and this returns the strict form instead of an unusable one.
 */
export function authCookieForms(isThirdParty: boolean, isSecure: boolean, bothForms: boolean): string[] {
  if (!isSecure) {
    return ['path=/; sameSite=Strict'];
  }
  const site = `path=/; sameSite=${isThirdParty ? 'None' : 'Strict'}; secure`;
  const [own, other] = isThirdParty ? [`${site}; partitioned`, site] : [site, `${site}; partitioned`];
  return bothForms ? [own, other] : [own];
}
