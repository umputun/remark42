import { beforeEach, describe, it } from 'node:test';
import assert from 'node:assert/strict';

// first, so the modules after it find a browser to read as they load
import '../../tests/browser-globals.ts';
import { anonymousSignin, emailSignin, logout, verifyEmailSignin } from './auth.api.ts';
import { EMBEDDED_XSRF_COOKIE, XSRF_COOKIE } from '../../common/session.ts';

const user = { id: 'email_1', name: 'John', picture: 'some_picture', admin: false, block: false, verified: false };

/** the cookies script can read in the frame; writes are recorded and not applied */
let jar: Record<string, string> = {};
let cookieWrites: string[] = [];
Object.assign(globalThis, {
  document: {
    get cookie() {
      return Object.entries(jar)
        .map(([name, value]) => `${name}=${value}`)
        .join('; ');
    },
    set cookie(value: string) {
      cookieWrites.push(value);
    },
  },
});

/** every request made, with its query */
let requests: Array<{ path: string; query: URLSearchParams }> = [];
/** answers each endpoint from the map, by the path the request goes to; anything else is 404 */
function serve(routes: Record<string, () => unknown>) {
  globalThis.fetch = (async (input: string) => {
    const { pathname: path, searchParams: query } = new URL(String(input));
    requests.push({ path, query });
    const route = Object.keys(routes).find((p) => path.endsWith(p));
    if (!route) {
      return new Response('', { status: 404 });
    }
    return new Response(JSON.stringify(routes[route]()), { headers: { 'Content-Type': 'application/json' } });
  }) as unknown as typeof fetch;
}

const calls = (path: string) => requests.filter((r) => r.path.endsWith(path)).length;

/**
 * A framed widget signs out of the session it is on. On its own pair it leaves the site's cookies
 * alone: where the browser files the frame's cookies with the host's, its script can reach the
 * site's XSRF cookie, and clearing it would leave the site's other reader with a JWT and no XSRF
 */
describe('logout in a framed widget', () => {
  beforeEach(() => {
    requests = [];
    cookieWrites = [];
  });

  (
    [
      ['its own session', { [EMBEDDED_XSRF_COOKIE]: 'embedded-id', [XSRF_COOKIE]: 'site-id' }, [EMBEDDED_XSRF_COOKIE]],
      ['the site session', { [XSRF_COOKIE]: 'site-id' }, [EMBEDDED_XSRF_COOKIE, 'JWT', XSRF_COOKIE]],
    ] as const
  ).forEach(([session, cookies, expected]) => {
    it(`clears the cookies of ${session} when the frame signs out`, async () => {
      jar = { ...cookies };
      serve({
        '/auth/logout': () => {
          // the response expires the frame's own pair, so the session has to be read before the request
          delete jar[EMBEDDED_XSRF_COOKIE];
          return {};
        },
      });

      await logout();
      assert.equal(calls('/auth/logout'), 1);
      // each in both forms, partitioned and not: the browser keeps the two apart, and the frame
      // cannot tell which one holds the cookie
      const partitioned = (write: string) => /;\s*partitioned\b/i.test(write);
      assert.deepEqual(
        cookieWrites.map((c) => `${c.split('=')[0]}${partitioned(c) ? ' partitioned' : ''}`).sort(),
        expected.flatMap((name) => [name, `${name} partitioned`]).sort(),
      );
    });
  });
});

/**
 * How long a sign-in through the email and anonymous forms lasts. Unless the reader chose to stay
 * signed in, each request asks for session cookies; with the choice made, the request is the one
 * it was before the choice existed, so the site's configured lifetime applies
 */
describe('the lifetime of a form sign-in', () => {
  beforeEach(() => {
    requests = [];
    serve({
      '/auth/anonymous/login': () => user,
      '/auth/email/login': () => user,
      '/api/v1/user': () => user,
    });
  });

  const sent = (path: string) => {
    const found = requests.filter((r) => r.path.endsWith(path));
    assert.equal(found.length, 1, `one request to ${path}`);
    return found[0].query;
  };

  (
    [
      ['the anonymous sign-in', '/auth/anonymous/login', (stay: boolean) => anonymousSignin('reader', stay)],
      [
        'the request for the email',
        '/auth/email/login',
        (stay: boolean) => emailSignin('r@example.com', 'reader', stay),
      ],
      ['the token from the email', '/auth/email/login', (stay: boolean) => verifyEmailSignin('a.b.c', stay)],
    ] as const
  ).forEach(([name, path, call]) => {
    it(`asks for session cookies in ${name} unless the reader stays signed in`, async () => {
      await call(false);
      assert.equal(sent(path).get('session'), '1');

      requests = [];
      await call(true);
      assert.equal(sent(path).has('session'), false, 'a reader who stays signed in gets the lifetime of the site');
    });
  });

  it('keeps the rest of each request as it was', async () => {
    await anonymousSignin('reader', true);
    await emailSignin('r@example.com', 'reader', true);
    await verifyEmailSignin('a.b.c', true);
    const [anonymous, email, token] = requests.filter((r) => r.path.startsWith('/auth/')).map((r) => r.query);
    assert.deepEqual(Object.fromEntries(anonymous), { site: 'remark', user: 'reader', aud: 'remark' });
    assert.deepEqual(Object.fromEntries(email), { site: 'remark', address: 'r@example.com', user: 'reader' });
    assert.deepEqual(Object.fromEntries(token), { site: 'remark', token: 'a.b.c' });
  });
});
