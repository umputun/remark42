import { afterEach, beforeEach, describe, it, mock } from 'node:test';
import assert from 'node:assert/strict';

// first, so the modules after it find a browser to read as they load
import '../tests/browser-globals.ts';
import { RequestError } from '../utils/errorUtils.ts';
import { apiFetcher, probeSignedInUser, watchReader } from './fetcher.ts';
import { JWT_HEADER, PARTITIONED_COOKIE_HEADER, SHOWN_USER_HEADER, XSRF_HEADER } from './fetcher-core.ts';
import { dropSession, EMBEDDED_XSRF_COOKIE, JWT_HEADER_MARGIN_MS, XSRF_COOKIE } from './session.ts';

/** a token whose payload holds the claims given, which is all the fetcher reads of it */
function token(name: string, claims: Record<string, unknown>) {
  const payload = Buffer.from(JSON.stringify(claims)).toString('base64url');
  return `${name}.${payload}.signature`;
}

/**
 * the cookies script can read in the frame. The xsrf cookie is how the fetcher knows a cookie session
 * exists; writes are recorded and not applied, since a case asserts what was cleared, not after it
 */
let jar: Record<string, string> = {};
let cookieWrites: string[] = [];
/** runs after each read of the cookies, for a case in which another tab changes them in between */
let afterRead = () => {};
Object.assign(globalThis, {
  document: {
    get cookie() {
      const cookies = Object.entries(jar)
        .map(([name, value]) => `${name}=${value}`)
        .join('; ');
      afterRead();
      return cookies;
    },
    set cookie(value: string) {
      cookieWrites.push(value);
    },
  },
});

/** the requests sent, each with its headers */
let sent: Array<Record<string, string>> = [];
/** answers the next requests with the status and headers given */
function answer(status = 200, headers: Record<string, string> = {}) {
  globalThis.fetch = (async (_url: unknown, init: { headers: Record<string, string> }) => {
    sent.push(init.headers);
    return {
      status,
      headers: new Headers(headers),
      json: async () => ({}),
      text: async () => '{}',
    };
  }) as unknown as typeof fetch;
}
const lastHeaders = () => sent[sent.length - 1];

/** the token lives at module level, so each case ends it the way the fetcher does: with a 401 */
async function endSession() {
  answer(401);
  await apiFetcher.get('/anything').catch(() => undefined);
}

describe('the token the fetcher holds', () => {
  let now: ReturnType<typeof mock.method>;

  beforeEach(() => {
    sent = [];
    cookieWrites = [];
    jar = { [XSRF_COOKIE]: 'test-jti-id' };
    now = mock.method(Date, 'now', () => 50_000_000);
  });

  afterEach(async () => {
    await endSession();
    now.mock.restore();
  });

  const at = (ms: number) => now.mock.mockImplementation(() => ms);

  it('stops sending the token in memory shortly before it expires, when a cookie can carry the request', async () => {
    // five minutes, the backend's default: only the distance between the two claims counts
    answer(200, { [JWT_HEADER]: token('fresh', { jti: 'test-jti-id', iat: 1000, exp: 1300 }) });
    await apiFetcher.get('/anything');

    at(50_000_000 + 300_000 - JWT_HEADER_MARGIN_MS - 1);
    answer();
    await apiFetcher.get('/anything');
    assert.match(lastHeaders()[JWT_HEADER] ?? '', /^fresh\./);

    // the backend refuses an expired token in a header without looking at the cookie, and only the
    // cookie is renewed, so from here the request has to go on the cookie alone
    at(50_000_000 + 300_000 - JWT_HEADER_MARGIN_MS);
    await apiFetcher.get('/anything');
    assert.equal(lastHeaders()[JWT_HEADER], undefined);
    assert.equal(lastHeaders()[XSRF_HEADER], 'test-jti-id');

    // the renewed token the backend then sends is used again
    answer(200, { [JWT_HEADER]: token('renewed', { jti: 'test-jti-id', iat: 1300, exp: 1600 }) });
    await apiFetcher.get('/anything');
    answer();
    await apiFetcher.get('/anything');
    assert.match(lastHeaders()[JWT_HEADER] ?? '', /^renewed\./);
  });

  it("counts the token's lifetime from when its request was sent, not from when the answer arrived", async () => {
    // the answer takes 20 seconds to arrive, twice the margin: a slow connection, or a page
    // suspended in between. the token was issued somewhere in those 20 seconds
    globalThis.fetch = (async (_url: unknown, init: { headers: Record<string, string> }) => {
      sent.push(init.headers);
      at(50_000_000 + 20_000);
      return {
        status: 200,
        headers: new Headers({ [JWT_HEADER]: token('slow', { jti: 'test-jti-id', iat: 1000, exp: 1300 }) }),
        text: async () => '',
      };
    }) as unknown as typeof fetch;
    await apiFetcher.get('/anything');

    // counted from the arrival this would still be inside the token's life, and the backend
    // would be sent a token that may have expired
    at(50_000_000 + 300_000 - JWT_HEADER_MARGIN_MS);
    answer();
    await apiFetcher.get('/anything');
    assert.equal(lastHeaders()[JWT_HEADER], undefined);
  });

  it('never sends beside a cookie a token that had expired when it was issued', async () => {
    // what the backend writes when it sets new claims on an expired token: the old expiry and a
    // new issue time
    answer(200, { [JWT_HEADER]: token('expired', { jti: 'test-jti-id', iat: 1300, exp: 1000 }) });
    await apiFetcher.get('/anything');

    answer();
    await apiFetcher.get('/anything');
    assert.equal(lastHeaders()[JWT_HEADER], undefined);
  });

  it('keeps sending the token in memory to its end when there is no cookie session', async () => {
    // a browser that stores no cookie: the token in memory is the whole session, and leaving it
    // out early would end that session before the token does
    jar = {};
    answer(200, { [JWT_HEADER]: token('only', { jti: 'test-jti-id', iat: 1000, exp: 1300 }) });
    await apiFetcher.get('/anything');

    at(50_000_000 + 300_000 - 1);
    answer();
    await apiFetcher.get('/anything');
    assert.match(lastHeaders()[JWT_HEADER] ?? '', /^only\./);
  });

  it('forgets the session on a 401', async () => {
    answer(200, { [JWT_HEADER]: token('ended', { jti: 'test-jti-id' }) });
    await apiFetcher.get('/anything');

    answer(401);
    await assert.rejects(apiFetcher.get('/anything'), { code: 401 });
    // both cookies expired, in the one form this document addresses
    assert.deepEqual(
      cookieWrites.map((c) => c.split('=')[0]),
      ['JWT', 'XSRF-TOKEN'],
    );

    answer();
    await apiFetcher.get('/anything');
    assert.equal(lastHeaders()[JWT_HEADER], undefined);
  });

  it('is left out of the question who the cookies are signed in as, and kept whatever the answer', async () => {
    answer(200, { [JWT_HEADER]: token('kept', { jti: 'test-jti-id' }) });
    await apiFetcher.get('/anything');

    globalThis.fetch = (async (_url: unknown, init: { headers: Record<string, string> }) => {
      sent.push(init.headers);
      return new Response('', { status: 401 });
    }) as unknown as typeof fetch;
    assert.deepEqual(await probeSignedInUser(), { status: 401 });
    assert.equal(lastHeaders()[JWT_HEADER], undefined);
    assert.equal(lastHeaders()[XSRF_HEADER], 'test-jti-id');
    assert.deepEqual(cookieWrites, []);

    answer();
    await apiFetcher.get('/anything');
    assert.match(lastHeaders()[JWT_HEADER] ?? '', /^kept\./);
  });

  it('keeps the session on a 403', async () => {
    answer(200, { [JWT_HEADER]: token('kept', { jti: 'test-jti-id' }) });
    await apiFetcher.get('/anything');

    // a session for another site asking about this one, or an anonymous user, is refused, not signed out
    answer(403);
    await assert.rejects(apiFetcher.get('/anything'), { code: 403 });
    assert.deepEqual(cookieWrites, []);

    answer();
    await apiFetcher.get('/anything');
    assert.match(lastHeaders()[JWT_HEADER] ?? '', /^kept\./);
  });
});

/** the names of the cookies the fetcher cleared, one entry for each form it cleared them in */
const cleared = () => cookieWrites.map((c) => c.split('=')[0]);

/**
 * A widget framed by another host over https, which is what the stub page is: the backend serves it
 * from the embedded session, a cookie pair of the frame's own, unless the frame sends remark42's own
 * session for the same account
 */
describe('the embedded session of a framed widget', () => {
  beforeEach(() => {
    sent = [];
    cookieWrites = [];
    jar = {};
  });

  it('sends the embedded xsrf token and no token from memory while its xsrf cookie is there', async () => {
    // a token in memory from before the frame moved over, and the site's own pair beside it
    answer(200, { [JWT_HEADER]: token('site', { jti: 'site-id' }) });
    await apiFetcher.get('/anything');
    jar = { [XSRF_COOKIE]: 'site-id', [EMBEDDED_XSRF_COOKIE]: 'embedded-id' };

    answer();
    await apiFetcher.get('/anything');
    assert.equal(lastHeaders()[PARTITIONED_COOKIE_HEADER], '1');
    assert.equal(JWT_HEADER in lastHeaders(), false);
    assert.equal(lastHeaders()[XSRF_HEADER], 'embedded-id');

    // the backend expired the embedded pair: the frame is on the site's session
    jar = { [XSRF_COOKIE]: 'site-id' };
    await apiFetcher.get('/anything');
    assert.equal(lastHeaders()[XSRF_HEADER], 'site-id');
    dropSession();
  });

  (
    [
      [
        'the embedded session',
        { [EMBEDDED_XSRF_COOKIE]: 'embedded-id', [XSRF_COOKIE]: 'site-id' },
        [EMBEDDED_XSRF_COOKIE],
      ],
      ['the ordinary session', { [XSRF_COOKIE]: 'site-id' }, ['JWT', XSRF_COOKIE]],
    ] as const
  ).forEach(([session, cookies, expected]) => {
    it(`clears only the cookies of ${session} on a 401`, async () => {
      jar = { ...cookies };
      globalThis.fetch = (async () => {
        // the response that refuses the embedded session expires its pair before script sees it, so
        // which session was refused has to be read before the request
        delete jar[EMBEDDED_XSRF_COOKIE];
        return { status: 401, headers: new Headers(), json: async () => ({}), text: async () => '{}' };
      }) as unknown as typeof fetch;

      await assert.rejects(apiFetcher.get('/anything'), { code: 401 });
      // the other session is still live, and in a browser that files the frame's cookies with the
      // host's its xsrf cookie is in reach
      assert.deepEqual(cleared(), expected);
    });
  });

  it('sends and clears one session when another tab ends the embedded one meanwhile', async () => {
    jar = { [EMBEDDED_XSRF_COOKIE]: 'embedded-id', [XSRF_COOKIE]: 'site-id' };
    afterRead = () => delete jar[EMBEDDED_XSRF_COOKIE];

    answer(401);
    await assert.rejects(apiFetcher.get('/anything'), { code: 401 });
    afterRead = () => {};
    assert.equal(XSRF_HEADER in lastHeaders(), false);
    assert.deepEqual(cleared(), [EMBEDDED_XSRF_COOKIE]);
  });

  (
    [
      ['on the embedded session', { [EMBEDDED_XSRF_COOKIE]: 'embedded-id', [XSRF_COOKIE]: 'site-id' }],
      ['on the ordinary one', { [XSRF_COOKIE]: 'site-id' }],
    ] as const
  ).forEach(([on, cookies]) => {
    it(`clears the cookies of both sessions for a sign-out ${on}`, () => {
      jar = { ...cookies };
      // each in both forms, partitioned and not, as a sign-out over https does
      dropSession(true);
      const partitioned = (write: string) => /;\s*partitioned\b/i.test(write);
      assert.deepEqual(
        cookieWrites.map((c) => `${c.split('=')[0]}${partitioned(c) ? ' partitioned' : ''}`).sort(),
        [EMBEDDED_XSRF_COOKIE, 'JWT', XSRF_COOKIE].flatMap((name) => [name, `${name} partitioned`]).sort(),
      );
    });
  });
});

/**
 * A page that is not framed by another host is never served from the embedded session, though a
 * browser may send it that cookie. The stub page stops being framed once it is on plain http
 */
describe('a page that is not framed', () => {
  beforeEach(() => {
    sent = [];
    cookieWrites = [];
    jar = { [XSRF_COOKIE]: 'site-id', [EMBEDDED_XSRF_COOKIE]: 'embedded-id' };
    window.location.protocol = 'http:';
  });

  afterEach(() => {
    window.location.protocol = 'https:';
  });

  it('reads the ordinary xsrf cookie, embedded cookie or not', async () => {
    answer();
    await apiFetcher.get('/anything');
    assert.equal(PARTITIONED_COOKIE_HEADER in lastHeaders(), false);
    assert.equal(lastHeaders()[XSRF_HEADER], 'site-id');
  });

  it('leaves the embedded xsrf cookie alone on a sign-out', () => {
    // it never reads that cookie, and clearing it would take it from every frame on another site
    dropSession(true);
    assert.deepEqual(cleared(), ['JWT', XSRF_COOKIE]);
  });
});

describe('a request of a widget', () => {
  it('names the reader shown, in characters a header can carry', async () => {
    let shown: string | undefined = 'dev_команда/1';
    watchReader({ shown: () => shown, ended: () => {}, replaced: () => {} });
    answer();
    await apiFetcher.get('/anything');
    assert.equal(decodeURIComponent(new Headers(lastHeaders()).get(SHOWN_USER_HEADER) ?? ''), shown);

    shown = undefined;
    await apiFetcher.get('/anything');
    assert.equal(SHOWN_USER_HEADER in lastHeaders(), false);
  });
});

describe('a request that gets no answer', () => {
  // Chrome, Firefox and Safari
  for (const wording of ['Failed to fetch', 'NetworkError when attempting to fetch resource.', 'Load failed']) {
    it(`is a lost connection when the browser says "${wording}"`, async () => {
      globalThis.fetch = () => Promise.reject(new TypeError(wording));
      await assert.rejects(apiFetcher.get('/anything'), { code: 'fetch-error' });
    });
  }
});

describe('a refused request', () => {
  const html = '<html><body>Bad Gateway</body></html>';
  const cases: Array<[what: string, status: number, body: string, expected: Record<string, unknown>]> = [
    [
      'the code of the body, when it has a message',
      403,
      '{"code":7,"error":"rejected","details":"user blocked"}',
      { code: 7, body: { code: 7, error: 'rejected', details: 'user blocked' } },
    ],
    ['the status, when the body is no JSON', 403, html, { code: 403, body: undefined }],
    [
      'the status, when the code of the body says nothing',
      500,
      '{"code":0,"error":"failed"}',
      { code: 500, body: { code: 0, error: 'failed' } },
    ],
    [
      'the text of the body and no code, when neither has a message',
      400,
      '{"error":"invalid address"}',
      { code: 0, body: { error: 'invalid address' } },
    ],
    ['no code, when a page of a gateway answers', 502, html, { code: 0, body: undefined }],
    ['no code, when the body is null', 502, 'null', { code: 0, body: undefined }],
    ['no code, when the body is a JSON string', 502, '"down"', { code: 0, body: undefined }],
    ['no code, when the body is empty', 404, '', { code: 0, body: undefined }],
  ];

  for (const [what, status, body, expected] of cases) {
    it(`rejects with ${what}`, async () => {
      globalThis.fetch = () => Promise.resolve(new Response(body, { status }));

      await assert.rejects(apiFetcher.get('/anything'), (error: unknown) => {
        assert.ok(error instanceof RequestError);
        assert.deepEqual({ code: error.code, status: error.status, body: error.body }, { status, ...expected });
        return true;
      });
    });
  }
});
