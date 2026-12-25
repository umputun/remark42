import { afterEach, beforeEach, describe, it, mock } from 'node:test';
import assert from 'node:assert/strict';

// first, so the modules after it find a browser to read as they load
import '../../tests/browser-globals.ts';
import {
  anonymousSignin,
  emailSignin,
  logout,
  SIGNIN_SETTLE_MS,
  SIGNIN_SETTLE_POLL_MS,
  verifyEmailSignin,
  verifyTelegramSignin,
} from './auth.api.ts';
import { JWT_HEADER } from '../../common/fetcher-core.ts';
import { EMBEDDED_XSRF_COOKIE, forgetToken, XSRF_COOKIE } from '../../common/session.ts';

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

/**
 * WebKit can show script the XSRF cookie a moment after the sign-in's answer that set it. The backend
 * refuses requests without its token until then, and that refusal must neither fail the sign-in nor
 * clear the cookies as they arrive
 */
describe('a sign-in whose cookies arrive after its answer', () => {
  /** how many requests for the user are refused before the cookies are there */
  let refusals = 0;
  let offline = false;
  let loginHeaders: Record<string, string> = {};
  let sentTokens: Array<string | undefined> = [];

  beforeEach(() => {
    requests = [];
    cookieWrites = [];
    jar = {};
    sentTokens = [];
    loginHeaders = {};
    offline = false;
    mock.timers.enable({ apis: ['setTimeout', 'Date'], now: 1_000_000 });
    globalThis.fetch = (async (input: string, init?: { headers?: Record<string, string> }) => {
      const { pathname: path, searchParams: query } = new URL(String(input));
      requests.push({ path, query });
      const json = { 'Content-Type': 'application/json' };
      if (path.endsWith('/login')) {
        return new Response(JSON.stringify(user), { headers: { ...json, ...loginHeaders } });
      }
      sentTokens.push(init?.headers?.[JWT_HEADER]);
      if (offline) {
        throw new TypeError('Failed to fetch');
      }
      return calls('/api/v1/user') <= refusals
        ? new Response('Unauthorized', { status: 401 })
        : new Response(JSON.stringify({ ...user, admin: true }), { headers: json });
    }) as unknown as typeof fetch;
  });

  afterEach(() => {
    mock.timers.reset();
    forgetToken();
  });

  /** lets the requests in flight answer, then moves the clock, until this much time has passed */
  async function advance(ms: number) {
    for (let left = ms; left > 0; left -= SIGNIN_SETTLE_POLL_MS) {
      await new Promise((resolve) => setImmediate(resolve));
      mock.timers.tick(SIGNIN_SETTLE_POLL_MS);
    }
    await new Promise((resolve) => setImmediate(resolve));
  }

  (
    [
      ['anonymous', () => anonymousSignin('reader', false)],
      ['email', () => verifyEmailSignin('a.b.c', false)],
      ['Telegram', () => verifyTelegramSignin('token')],
    ] as const
  ).forEach(([name, signin]) => {
    it(`waits for the session of the ${name} sign-in and leaves its cookies alone`, async () => {
      refusals = 2;
      const signedIn = signin();
      await advance(SIGNIN_SETTLE_POLL_MS * 3);

      assert.deepEqual(await signedIn, { ...user, admin: true });
      assert.equal(calls('/api/v1/user'), 3);
      assert.deepEqual(cookieWrites, []);
    });
  });

  it('asks for the user once when the cookies are there', async () => {
    refusals = 0;
    assert.deepEqual(await anonymousSignin('reader', false), { ...user, admin: true });
    assert.equal(calls('/api/v1/user'), 1);
  });

  it('ends the session once the cookies have had their time to come', async () => {
    refusals = Infinity;
    let done = false;
    const failed = assert.rejects(anonymousSignin('reader', false), { status: 401 }).finally(() => (done = true));
    await advance(SIGNIN_SETTLE_MS - SIGNIN_SETTLE_POLL_MS);
    assert.equal(done, false);
    assert.equal(cookieWrites.length, 0);

    await advance(SIGNIN_SETTLE_POLL_MS * 2);
    await failed;
    assert.deepEqual(cookieWrites.map((c) => c.split('=')[0]).sort(), ['JWT', XSRF_COOKIE]);
  });

  it('reports a connection lost after the sign-in as such', async () => {
    offline = true;
    await assert.rejects(anonymousSignin('reader', false), { code: 'fetch-error' });
  });

  // a browser that stores no cookies has the token alone, and a frame on its embedded session is
  // refused with it until the cookies are there
  [0, 2].forEach((refused) => {
    it(`sends the token its answer brought, after ${refused} refusals`, async () => {
      refusals = refused;
      const token = `h.${btoa(JSON.stringify({ exp: 4_102_444_800 }))}.s`;
      loginHeaders = { [JWT_HEADER]: token };
      const signedIn = anonymousSignin('reader', false);
      await advance(SIGNIN_SETTLE_POLL_MS * (refused + 1));

      assert.deepEqual(await signedIn, { ...user, admin: true });
      assert.deepEqual(sentTokens, Array(refused + 1).fill(token));
      assert.deepEqual(cookieWrites, []);
    });
  });
});
