import { afterEach, beforeEach, describe, it, mock } from 'node:test';
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';

// first, so the modules after it find a browser to read as they load
import '../../tests/browser-globals.ts';
import {
  anonymousSignin,
  emailSignin,
  HANDOFF_RETRIES,
  HANDOFF_RETRY_DELAY_MS,
  HANDOFF_SETTLE_MS,
  HANDOFF_SETTLE_POLL_MS,
  logout,
  oauthSignin,
  POPUP_BLOCKED,
  verifyEmailSignin,
} from './auth.api.ts';
import { HANDOFF_ACK, HANDOFF_MESSAGE, prepareHandoff } from './auth.handoff.ts';
import { EMBEDDED_XSRF_COOKIE, XSRF_COOKIE } from '../../common/fetcher.ts';
import { PARTITIONED_COOKIE_HEADER } from '../../common/fetcher-core.ts';

/**
 * The handoff: the popup opened on the start page tells this frame its transaction, and from then
 * on the transaction alone decides how the sign-in ends. The frame is served over https, as the
 * handoff needs; over plain http it takes the login as it is.
 *
 * What the sign-in reads of the browser is stood in for here: the window it opens and listens on,
 * the document's focus, its cookies, and fetch, which answers each endpoint from a map
 */

const user = { id: 'email_1', name: 'John', picture: 'some_picture', admin: false, block: false, verified: false };
const txn = 'a'.repeat(32);
const origin = 'https://remark42.example.com';

let popupClosed = false;
let popupMessages: unknown[][] = [];
let popupCloses = 0;
const popup = {
  get closed() {
    return popupClosed;
  },
  postMessage: (...args: unknown[]) => popupMessages.push(args),
  close: () => popupCloses++,
};

let opened: unknown = popup;
let digesting: Promise<unknown> = Promise.resolve();
let openCalls: string[] = [];
const windowEvents = new EventTarget();
Object.assign(window, {
  open: (url: string) => {
    openCalls.push(url);
    return opened;
  },
  addEventListener: windowEvents.addEventListener.bind(windowEvents),
  removeEventListener: windowEvents.removeEventListener.bind(windowEvents),
  dispatchEvent: windowEvents.dispatchEvent.bind(windowEvents),
  // the real WebCrypto, with the digest it was last asked for kept, so a case can wait for the pair
  crypto: {
    getRandomValues: <T extends ArrayBufferView<ArrayBuffer>>(a: T) => globalThis.crypto.getRandomValues(a),
    subtle: {
      digest: (algorithm: AlgorithmIdentifier, data: BufferSource) => {
        digesting = globalThis.crypto.subtle.digest(algorithm, data);
        return digesting;
      },
    },
  },
});
Object.assign(window.location, { href: `${origin}/web/iframe.html` });

/** the cookies script can read in the frame; writes are recorded and not applied */
let jar: Record<string, string> = {};
let cookieWrites: string[] = [];
const documentEvents = new EventTarget();
Object.assign(globalThis, {
  document: {
    hidden: false,
    hasFocus: () => true,
    addEventListener: documentEvents.addEventListener.bind(documentEvents),
    removeEventListener: documentEvents.removeEventListener.bind(documentEvents),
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

type Answer = { status?: number; body?: unknown };
/** every request made, with its query, headers and body */
let requests: Array<{ path: string; query: URLSearchParams; headers: Record<string, string>; body?: string }> = [];
/**
 * answers each endpoint from the map, by the path the request goes to; anything else is 404. `first`
 * can answer a request itself, and leaves it to the map by returning undefined
 */
function serve(routes: Record<string, () => Answer>, first?: (path: string) => Promise<Response> | undefined) {
  globalThis.fetch = (async (input: string, init?: { headers?: Record<string, string>; body?: string }) => {
    const { pathname: path, searchParams: query } = new URL(String(input));
    requests.push({ path, query, headers: init?.headers ?? {}, body: init?.body });
    const own = first?.(path);
    if (own) {
      return own;
    }
    const route = Object.keys(routes).find((p) => path.endsWith(p));
    if (!route) {
      return new Response('', { status: 404 });
    }
    const { status = 200, body = {} } = routes[route]();
    return new Response(status === 204 ? null : JSON.stringify(body), {
      status,
      headers: { 'Content-Type': 'application/json' },
    });
  }) as unknown as typeof fetch;
}

const calls = (path: string) => requests.filter((r) => r.path.endsWith(path)).length;

/** a response held until the test lets it go */
function held(): { promise: Promise<Response>; release: (r: Response) => void } {
  let release: (r: Response) => void = () => undefined;
  const promise = new Promise<Response>((resolve) => {
    release = resolve;
  });
  return { promise, release };
}

function postFromPopup(data: unknown, source: unknown = popup, from = origin) {
  const evt = new MessageEvent('message', { data, origin: from });
  Object.defineProperty(evt, 'source', { value: source });
  window.dispatchEvent(evt);
}

/** lets every request answered and every promise waiting on one move on, with no time passing */
async function flush() {
  for (let i = 0; i < 30; i++) {
    await new Promise((resolve) => setImmediate(resolve));
  }
}

/** moves the clock on by ms, letting what each timer starts run before the next one fires */
async function advance(ms: number) {
  await flush();
  const step = ms > 20_000 ? 1000 : 50;
  for (let left = ms; left > 0; left -= step) {
    mock.timers.tick(Math.min(step, left));
    await flush();
  }
}

type Outcome = { value?: unknown; error?: unknown };
/** starts a sign-in, and records how it ends without leaving the rejection unhandled */
function signin(url = '/auth/github/login') {
  const outcome: Outcome & { done: boolean } = { done: false };
  const pending = oauthSignin(url);
  pending.then(
    (value) => Object.assign(outcome, { done: true, value }),
    (error) => Object.assign(outcome, { done: true, error }),
  );
  return outcome;
}

/** how the sign-in ended once what is in flight has moved on; it fails a case it has not ended */
async function ended(outcome: { done: boolean } & Outcome): Promise<Outcome> {
  await flush();
  assert.ok(outcome.done, 'the sign-in has not ended');
  return outcome;
}

describe('oauthSignin with the handoff', () => {
  beforeEach(async () => {
    popupClosed = false;
    popupMessages = [];
    popupCloses = 0;
    opened = popup;
    openCalls = [];
    requests = [];
    cookieWrites = [];
    jar = {};
    // the verifier is made ahead of the click, by WebCrypto; the pair is ready once its digest is
    prepareHandoff();
    await digesting;
    await flush();
    mock.timers.enable({ apis: ['setTimeout', 'Date'], now: 1_000_000 });
  });

  afterEach(async () => {
    // a sign-in still waiting gives up at its deadline, and takes its listeners with it
    for (let i = 0; i < 2; i++) {
      mock.timers.tick(5 * 60 * 1000);
      await flush();
    }
    mock.timers.reset();
  });

  /** the verifier the frame sent with a handoff request */
  const sentVerifier = (path: string) => JSON.parse(requests.find((r) => r.path.endsWith(path))?.body ?? '{}').verifier;

  it('opens a login on plain http as it is, with no start page', () => {
    serve({});
    const login = 'http://remark42.example.com/auth/github/login?from=x&site=remark';
    signin(login);
    assert.equal(openCalls[0], login);
  });

  it('opens the start page with the challenge, and answers the start page from its own popup only', async () => {
    serve({ '/handoff/status': () => ({ body: { status: 'pending' } }) });
    // left waiting, and given up on at the deadline after the case
    signin('https://remark42.example.com/auth/github/login?from=x&site=remark');
    const start = new URL(openCalls[0]);
    assert.equal(start.pathname, '/auth/handoff/start');
    assert.equal(start.searchParams.get('provider'), 'github');
    assert.equal(start.searchParams.get('from'), 'x');
    assert.equal(start.searchParams.get('site'), 'remark');

    postFromPopup({ type: HANDOFF_MESSAGE, txn }, {});
    postFromPopup({ type: HANDOFF_MESSAGE, txn }, popup, 'https://evil.example.com');
    postFromPopup({ type: 'other', txn });
    assert.deepEqual(popupMessages, []);

    postFromPopup({ type: HANDOFF_MESSAGE, txn });
    assert.deepEqual(popupMessages, [[{ type: HANDOFF_ACK, txn }, origin]]);
    // the challenge is the hash of the verifier the frame keeps and sends with the sign-in
    await flush();
    const verifier = sentVerifier('/handoff/status');
    assert.equal(start.searchParams.get('challenge'), createHash('sha256').update(verifier).digest('base64url'));
  });

  it('redeems the sign-in when the frame does not see the account', async () => {
    let redeemed = false;
    serve({
      '/handoff/status': () => ({ body: { status: 'done', user: user.id } }),
      '/api/v1/user': () => (redeemed ? { body: user } : { status: 401 }),
      '/handoff/redeem': () => {
        redeemed = true;
        return { body: { user: user.id } };
      },
    });
    const pending = signin();
    postFromPopup({ type: HANDOFF_MESSAGE, txn });

    assert.deepEqual((await ended(pending)).value, user);
    assert.equal(calls('/handoff/redeem'), 1);
    assert.equal(popupCloses, 1);
    // a 401 on the way must not clear the cookies the sign-in has just set
    assert.deepEqual(cookieWrites, []);
    const sent = requests.find((r) => r.path.endsWith('/handoff/redeem'));
    // the handoff calls say the frame is framed, as every other request of the widget does: the
    // backend goes by that header alone, and would serve a redeem without it as a page of its own
    assert.equal(sent?.headers[PARTITIONED_COOKIE_HEADER], '1');
    const redeem = JSON.parse(sent?.body ?? '{}');
    assert.equal(redeem.txn, txn);
    assert.equal(redeem.verifier, sentVerifier('/handoff/status'));
    assert.match(redeem.verifier, /^[A-Za-z0-9_-]{43}$/);
  });

  it('keeps the session the frame already sees when it is the account that signed in', async () => {
    serve({
      '/handoff/status': () => ({ body: { status: 'done', user: user.id } }),
      '/api/v1/user': () => ({ body: user }),
      '/handoff/cancel': () => ({ body: {} }),
    });
    const pending = signin();
    postFromPopup({ type: HANDOFF_MESSAGE, txn });

    assert.deepEqual((await ended(pending)).value, user);
    assert.equal(calls('/handoff/redeem'), 0);
    assert.equal(calls('/handoff/cancel'), 1);
  });

  it('redeems when the frame sees another account, and rejects when the redeemed one is not it either', async () => {
    serve({
      '/handoff/status': () => ({ body: { status: 'done', user: 'someone-else' } }),
      '/api/v1/user': () => ({ body: user }),
      '/handoff/redeem': () => ({ body: {} }),
    });
    const pending = signin();
    postFromPopup({ type: HANDOFF_MESSAGE, txn });

    assert.ok((await ended(pending)).error instanceof Error);
    assert.equal(calls('/handoff/redeem'), 1);
  });

  it('never takes an earlier session for the sign-in once the popup handed it over', async () => {
    serve({
      '/handoff/status': () => ({ body: { status: 'pending' } }),
      '/auth/status': () => ({ body: { status: 'logged in' } }),
      '/api/v1/user': () => ({ body: user }),
      '/handoff/cancel': () => ({ body: {} }),
    });
    const pending = signin();
    postFromPopup({ type: HANDOFF_MESSAGE, txn });
    await advance(0);

    // the provider cut the popup off, so it reads as closed while the reader is still signing in
    popupClosed = true;
    window.dispatchEvent(new Event('focus'));
    await advance(5 * 60 * 1000);
    const { error } = await ended(pending);
    assert.match(String(error), /authorization window/);
    // the code is what the panel shows a message for
    assert.equal((error as { code?: unknown }).code, 0);

    assert.equal(calls('/auth/status'), 0);
    assert.equal(calls('/api/v1/user'), 0);
    await advance(0);
    assert.equal(calls('/handoff/cancel'), 1);
  });

  it('waits as before when the popup gave the handoff up', async () => {
    serve({
      '/handoff/status': () => ({ body: { status: 'canceled' } }),
      '/auth/status': () => ({ body: { status: 'logged in' } }),
      '/api/v1/user': () => ({ body: user }),
    });
    const pending = signin();
    postFromPopup({ type: HANDOFF_MESSAGE, txn });
    await advance(0);
    assert.equal(calls('/handoff/status'), 1);

    popupClosed = true;
    window.dispatchEvent(new Event('focus'));
    assert.deepEqual((await ended(pending)).value, user);
    assert.equal(calls('/handoff/redeem'), 0);
  });

  for (const failure of [429, 500]) {
    it(`asks for the user again after a ${failure} and does not redeem on it`, async () => {
      let first = true;
      serve({
        '/handoff/status': () => ({ body: { status: 'done', user: user.id } }),
        '/api/v1/user': () => {
          if (first) {
            first = false;
            return { status: failure };
          }
          return { body: user };
        },
        '/handoff/cancel': () => ({ body: {} }),
      });
      const pending = signin();
      postFromPopup({ type: HANDOFF_MESSAGE, txn });
      await advance(HANDOFF_RETRY_DELAY_MS);

      assert.deepEqual((await ended(pending)).value, user);
      assert.equal(calls('/handoff/redeem'), 0);
    });
  }

  it('takes the session it sees when the backend refuses the redeem for that reason', async () => {
    let userCalls = 0;
    serve({
      '/handoff/status': () => ({ body: { status: 'done', user: user.id } }),
      // the first answer is lost on the way, the backend then sees the frame's cookie for the account
      '/api/v1/user': () => (++userCalls === 1 ? { status: 401 } : { body: user }),
      '/handoff/redeem': () => ({ status: 409, body: { code: 3, error: 'signed in already' } }),
      '/handoff/cancel': () => ({ body: {} }),
    });
    const pending = signin();
    postFromPopup({ type: HANDOFF_MESSAGE, txn });

    assert.deepEqual((await ended(pending)).value, user);
    assert.equal(calls('/handoff/redeem'), 1);
  });

  it('waits for the session the callback sets when the backend refuses the redeem before it arrives', async () => {
    let userCalls = 0;
    serve({
      '/handoff/status': () => ({ body: { status: 'done', user: user.id } }),
      // the callback response that sets the session reaches the browser a few probes later; until then
      // the frame may still see the account it was signed in as before
      '/api/v1/user': () => {
        userCalls++;
        if (userCalls === 1) {
          return { status: 401 };
        }
        return userCalls <= 3 ? { body: { ...user, id: 'previous' } } : { body: user };
      },
      '/handoff/redeem': () => ({ status: 409, body: { code: 3, error: 'signed in already' } }),
      '/handoff/cancel': () => ({ body: {} }),
    });
    const pending = signin();
    postFromPopup({ type: HANDOFF_MESSAGE, txn });
    await advance(HANDOFF_SETTLE_POLL_MS * 3);

    assert.deepEqual((await ended(pending)).value, user);
    assert.equal(calls('/handoff/redeem'), 1);
  });

  it('gives the refused redeem up once the session never arrives', async () => {
    serve({
      '/handoff/status': () => ({ body: { status: 'done', user: user.id } }),
      '/api/v1/user': () => ({ status: 401 }),
      '/handoff/redeem': () => ({ status: 409, body: { code: 3, error: 'signed in already' } }),
    });
    const pending = signin();
    postFromPopup({ type: HANDOFF_MESSAGE, txn });
    await advance(HANDOFF_SETTLE_MS + HANDOFF_SETTLE_POLL_MS * 2);

    assert.equal(((await ended(pending)).error as { status?: number }).status, 409);
    assert.equal(calls('/handoff/redeem'), 1);
  });

  it('gives up without redeeming when the user cannot be loaded at all', async () => {
    serve({
      '/handoff/status': () => ({ body: { status: 'done', user: user.id } }),
      '/api/v1/user': () => ({ status: 500 }),
    });
    const pending = signin();
    postFromPopup({ type: HANDOFF_MESSAGE, txn });
    await advance(HANDOFF_RETRY_DELAY_MS * (HANDOFF_RETRIES + 1));

    assert.ok((await ended(pending)).error);
    assert.equal(calls('/handoff/redeem'), 0);
  });

  (
    [
      ['a network failure as Firefox and Safari throw it', () => Promise.reject(new TypeError('Load failed'))],
      ['a gateway timeout', () => Promise.resolve(new Response('<html>504</html>', { status: 504 }))],
    ] as const
  ).forEach(([name, failure]) => {
    it(`waits through ${name} on the status`, async () => {
      let first = true;
      serve(
        {
          '/handoff/status': () => ({ body: { status: 'done', user: user.id } }),
          '/api/v1/user': () => ({ body: user }),
          '/handoff/cancel': () => ({ status: 204 }),
        },
        (path) => {
          if (first && path.endsWith('/handoff/status')) {
            first = false;
            return failure();
          }
          return undefined;
        },
      );
      const pending = signin();
      postFromPopup({ type: HANDOFF_MESSAGE, txn });
      await advance(HANDOFF_RETRY_DELAY_MS);

      assert.deepEqual((await ended(pending)).value, user);
    });
  });

  it("redeems when the frame's session is for another site served from this host", async () => {
    let redeemed = false;
    serve({
      '/handoff/status': () => ({ body: { status: 'done', user: user.id } }),
      // the backend's own code for a refusal, with 403 as the status
      '/api/v1/user': () => (redeemed ? { body: user } : { status: 403, body: { code: 3, error: 'site mismatch' } }),
      '/handoff/redeem': () => {
        redeemed = true;
        return { status: 204 };
      },
    });
    const pending = signin();
    postFromPopup({ type: HANDOFF_MESSAGE, txn });

    assert.deepEqual((await ended(pending)).value, user);
    assert.equal(calls('/handoff/redeem'), 1);
  });

  it('leaves the redeem to a newer attempt started while it looked the account up', async () => {
    const userAnswer = held();
    serve(
      {
        '/handoff/status': () => ({ body: { status: 'done', user: user.id } }),
        '/handoff/redeem': () => ({ status: 204 }),
        '/handoff/cancel': () => ({ status: 204 }),
      },
      (path) => (path.includes('/api/v1/user') ? userAnswer.promise : undefined),
    );
    signin();
    postFromPopup({ type: HANDOFF_MESSAGE, txn });
    await advance(0);

    // the reader clicks again while the first attempt waits for /user
    signin();
    userAnswer.release(new Response('', { status: 401 }));
    await advance(0);
    assert.equal(calls('/handoff/redeem'), 0);
  });

  it('asks for the redeemed account again after a request that did not get through', async () => {
    let redeemed = false;
    let afterRedeem = 0;
    serve({
      '/handoff/status': () => ({ body: { status: 'done', user: user.id } }),
      '/api/v1/user': () => {
        if (!redeemed) {
          return { status: 401 };
        }
        return ++afterRedeem === 1 ? { status: 429 } : { body: user };
      },
      '/handoff/redeem': () => {
        redeemed = true;
        return { status: 204 };
      },
    });
    const pending = signin();
    postFromPopup({ type: HANDOFF_MESSAGE, txn });
    await advance(HANDOFF_RETRY_DELAY_MS);

    assert.deepEqual((await ended(pending)).value, user);
  });

  it('redeems again after the rate limit refused it', async () => {
    let redeems = 0;
    serve({
      '/handoff/status': () => ({ body: { status: 'done', user: user.id } }),
      '/api/v1/user': () => (redeems >= 2 ? { body: user } : { status: 401 }),
      '/handoff/redeem': () => (++redeems === 1 ? { status: 429 } : { status: 204 }),
    });
    const pending = signin();
    postFromPopup({ type: HANDOFF_MESSAGE, txn });
    await advance(HANDOFF_RETRY_DELAY_MS);

    assert.deepEqual((await ended(pending)).value, user);
    assert.equal(redeems, 2);
  });

  it('does not redeem again for an attempt a new click replaced while it waited out the rate limit', async () => {
    serve({
      '/handoff/status': () => ({ body: { status: 'done', user: user.id } }),
      '/api/v1/user': () => ({ status: 401 }),
      '/handoff/redeem': () => ({ status: 429 }),
      '/handoff/cancel': () => ({ status: 204 }),
    });
    signin();
    postFromPopup({ type: HANDOFF_MESSAGE, txn });
    await advance(0);
    assert.equal(calls('/handoff/redeem'), 1);

    signin();
    await advance(HANDOFF_RETRY_DELAY_MS);
    assert.equal(calls('/handoff/redeem'), 1);
  });

  it('reports a request that never got an answer as the fetcher does', async () => {
    serve(
      {
        '/handoff/status': () => ({ body: { status: 'done', user: user.id } }),
        '/api/v1/user': () => ({ status: 401 }),
      },
      (path) => (path.endsWith('/handoff/redeem') ? Promise.reject(new TypeError('Load failed')) : undefined),
    );
    const pending = signin();
    postFromPopup({ type: HANDOFF_MESSAGE, txn });

    assert.equal(((await ended(pending)).error as { code?: unknown }).code, 'fetch-error');
  });

  it('looks at a popup that closed while its cancelled handoff was still reported', async () => {
    const statusAnswer = held();
    serve(
      {
        '/auth/status': () => ({ body: { status: 'logged in' } }),
        '/api/v1/user': () => ({ body: user }),
      },
      (path) => (path.endsWith('/handoff/status') ? statusAnswer.promise : undefined),
    );
    const pending = signin();
    postFromPopup({ type: HANDOFF_MESSAGE, txn });
    await advance(0);

    // the popup closes and the frame regains focus while the cancel is not reported yet
    popupClosed = true;
    window.dispatchEvent(new Event('focus'));
    await advance(0);
    statusAnswer.release(
      new Response(JSON.stringify({ status: 'canceled' }), { headers: { 'Content-Type': 'application/json' } }),
    );

    assert.deepEqual((await ended(pending)).value, user);
  });

  it("reports a proxy's page that is not JSON with a code the panel has a message for", async () => {
    serve(
      {},
      (path) =>
        path.endsWith('/handoff/status') ? Promise.resolve(new Response('<html>maintenance</html>')) : undefined,
    );
    const pending = signin();
    postFromPopup({ type: HANDOFF_MESSAGE, txn });

    assert.equal(((await ended(pending)).error as { code?: unknown }).code, 0);
  });

  it('reports a failed handoff with the general message', async () => {
    serve({ '/handoff/status': () => ({ status: 404, body: {} }) });
    const pending = signin();
    postFromPopup({ type: HANDOFF_MESSAGE, txn });

    assert.equal(
      ((await ended(pending)).error as { error?: unknown }).error,
      'Something went wrong. Please try again a bit later.',
    );
  });

  it('closes the popup only once the frame is signed in', async () => {
    serve({
      '/handoff/status': () => ({ body: { status: 'done', user: 'someone-else' } }),
      '/api/v1/user': () => ({ body: user }),
      '/handoff/redeem': () => ({ status: 204 }),
    });
    const pending = signin();
    postFromPopup({ type: HANDOFF_MESSAGE, txn });

    assert.ok((await ended(pending)).error);
    assert.equal(popupCloses, 0);
  });

  it('asks again after a request that did not get through', async () => {
    let first = true;
    serve({
      '/handoff/status': () => {
        if (first) {
          first = false;
          return { status: 429 };
        }
        return { body: { status: 'done', user: user.id } };
      },
      '/api/v1/user': () => ({ body: user }),
      '/handoff/cancel': () => ({ body: {} }),
    });
    const pending = signin();
    postFromPopup({ type: HANDOFF_MESSAGE, txn });
    await advance(HANDOFF_RETRY_DELAY_MS);

    assert.deepEqual((await ended(pending)).value, user);
    assert.equal(calls('/handoff/status'), 2);
  });

  (
    [
      ['null', null],
      ['a window closed from the start', { closed: true }],
    ] as const
  ).forEach(([name, blocked]) => {
    it(`rejects at once when the browser blocks the window: ${name}`, async () => {
      serve({});
      opened = blocked;
      const pending = signin();

      assert.equal(((await ended(pending)).error as { code?: unknown }).code, POPUP_BLOCKED);
      assert.deepEqual(requests, []);
    });
  });
});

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
      serve({ '/auth/logout': () => ({ body: {} }) }, () => {
        // the response expires the frame's own pair, so the session has to be read before the request
        delete jar[EMBEDDED_XSRF_COOKIE];
        return undefined;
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
      '/auth/anonymous/login': () => ({ body: user }),
      '/auth/email/login': () => ({ body: user }),
      '/api/v1/user': () => ({ body: user }),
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
