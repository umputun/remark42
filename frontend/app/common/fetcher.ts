import { asApiError, backendErrorCode, errorMessages, RequestError } from '../utils/errorUtils.ts';

import { siteId } from './settings.ts';
import { StaticStore } from './static-store.ts';
import { API_BASE, BASE_URL, MAX_CLOCK_SKEW_MS } from './constants.ts';
import { clockSkewMs, type Payload, type QueryParams, requestBody, requestURL } from './fetcher-core.ts';
import { currentSession, dropSession, keepToken, sessionHeaders } from './session.ts';

type BodylessMethod = <T>(url: string, query?: QueryParams) => Promise<T>;
type BodyMethod = <T>(url: string, query?: QueryParams, body?: Payload) => Promise<T>;
type Methods = {
  get: BodylessMethod;
  put: BodyMethod;
  post: BodyMethod;
  delete: BodylessMethod;
};

const createFetcher = (baseUrl: string = ''): Methods => {
  /**
   * Fetcher is abstraction on top of fetch
   *
   * @method - a string to set http method
   * @uri – uri to API endpoint
   * @query - collection of query params. They will be concatenated to URL. `siteId` will be added automatically.
   * @body - data for sending to the server. If you pass object it will be stringified. If you pass form data it will be sent as is. Content type headers will be added automatically.
   */
  const request = async (method: string, uri: string, query: QueryParams = {}, body?: Payload) => {
    const url = requestURL(baseUrl, uri, query, siteId);
    const sending = requestBody(body, siteId);
    // read before the request: its response may expire the session it went out on
    const session = currentSession();
    const headers = { ...sessionHeaders(session), ...sending.headers };
    const sentAt = Date.now();

    try {
      const res = await fetch(url, { method, body: sending.body, headers });
      const skew = clockSkewMs(res.headers.get('date'), new Date().getTime(), MAX_CLOCK_SKEW_MS);

      if (skew !== null) {
        StaticStore.serverClientTimeDiffMs = skew;
      }

      keepToken(res, sentAt);

      // only 401 says the session itself is gone. A 403 comes with a valid session that may not do
      // this, such as one belonging to another site served from the same remark42 host, and
      // clearing on it signs the reader out of every site sharing these cookies
      if (res.status === 401) {
        dropSession(false, session);
      }

      if (res.status >= 400) {
        throw await responseError(res);
      }

      if (res.headers.get('Content-Type')?.indexOf('application/json') === 0) {
        return res.json();
      }

      return res.text();
    } catch (e) {
      if (e instanceof Error && e.message === 'Failed to fetch') {
        throw new RequestError(e.message, 'fetch-error');
      }

      throw e;
    }
  };

  return {
    get: (uri: string, query: QueryParams, body: Payload) => request('get', uri, query, body),
    put: (uri: string, query: QueryParams, body: Payload) => request('put', uri, query, body),
    post: (uri: string, query: QueryParams, body: Payload) => request('post', uri, query, body),
    delete: (uri: string, query: QueryParams, body: Payload) => request('delete', uri, query, body),
  } as Methods;
};

/**
 * What a failed request rejects with.
 *
 * The body is read first, since the backend explains most failures with a code of its own, and a
 * code the catalogue has a message for wins over the HTTP status: a blocked user, a read-only
 * thread and a refused token all arrive as 403, and only the code tells them apart. Without one,
 * a status the catalogue knows picks the message, and any other status rejects with the parsed
 * body, which is how the auth endpoints, which send no code, get their own text shown.
 */
async function responseError(res: Response): Promise<unknown> {
  let body: unknown;
  let isJSON = false;

  try {
    body = JSON.parse(await res.text());
    isJSON = true;
  } catch {
    // not JSON, or the body could not be read: the status is all there is to go on
  }

  const code = backendErrorCode(body);
  const apiError = asApiError(body);

  if (code !== undefined) {
    return new RequestError(errorMessages[code].defaultMessage as string, code, res.status, apiError);
  }

  const descriptor = errorMessages[res.status];

  if (descriptor) {
    return new RequestError(descriptor.defaultMessage as string, res.status, res.status, apiError);
  }

  if (!isJSON) {
    return new RequestError(errorMessages[500].defaultMessage as string, 0, res.status);
  }

  return body;
}

/**
 * Asks the API who is signed in, and leaves the session alone whatever the answer: a refusal clears
 * nothing. For a sign-in that is still settling, where a 401 that comes back late would clear the
 * XSRF cookie the sign-in has just set. The status says how it went; the user comes with a 2xx
 * @param withToken  whether the token in memory is sent, which may be another session's
 */
export async function probeSignedInUser<T>(withToken = false): Promise<{ status: number; user?: T }> {
  const url = requestURL(`${BASE_URL}${API_BASE}`, '/user', {}, siteId);
  const res = await fetch(url, { headers: sessionHeaders(currentSession(), withToken) });
  if (!res.ok) {
    return { status: res.status };
  }
  return { status: res.status, user: (await res.json()) as T };
}

export const apiFetcher = createFetcher(`${BASE_URL}${API_BASE}`);
export const authFetcher = createFetcher(`${BASE_URL}/auth`);
export const adminFetcher = createFetcher(`${BASE_URL}${API_BASE}/admin`);
