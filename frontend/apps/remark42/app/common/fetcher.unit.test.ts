import { afterEach, beforeEach, describe, it, mock } from 'node:test';
import assert from 'node:assert/strict';

// first, so the modules after it find a browser to read as they load
import '../tests/browser-globals.ts';
import {
  apiFetcher,
  dropSession,
  EMBEDDED_MARKER_COOKIE,
  EMBEDDED_XSRF_COOKIE,
  JWT_HEADER,
  JWT_HEADER_MARGIN_MS,
  XSRF_COOKIE,
  XSRF_HEADER,
} from './fetcher.ts';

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
      ['JWT', 'XSRF-TOKEN']
    );

    answer();
    await apiFetcher.get('/anything');
    assert.equal(lastHeaders()[JWT_HEADER], undefined);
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

/**
 * A frame on its embedded session, the one the backend hands it after an OAuth sign-in in a popup,
 * reads that session's XSRF cookie and nothing of the ordinary pair, which belongs to remark42's own
 * site and may be the site's other account
 */
describe('the embedded session', () => {
  beforeEach(() => {
    sent = [];
    cookieWrites = [];
    jar = {};
  });

  (
    [
      ['the marker', { [EMBEDDED_MARKER_COOKIE]: '1', [EMBEDDED_XSRF_COOKIE]: 'embedded-id' }, 'embedded-id'],
      ['its xsrf cookie alone', { [EMBEDDED_XSRF_COOKIE]: 'embedded-id' }, 'embedded-id'],
      ['the marker alone', { [EMBEDDED_MARKER_COOKIE]: '1' }, undefined],
    ] as const
  ).forEach(([told, cookies, sentXsrf]) => {
    it(`sends the embedded xsrf token and no token from memory, told by ${told}`, async () => {
      // a token in memory from before the frame moved over, and the site's own pair beside it
      answer(200, { [JWT_HEADER]: token('site', { jti: 'site-id' }) });
      await apiFetcher.get('/anything');
      jar = { [XSRF_COOKIE]: 'site-id', ...cookies };

      answer();
      await apiFetcher.get('/anything');
      assert.equal(lastHeaders()[JWT_HEADER], undefined);
      assert.equal(lastHeaders()[XSRF_HEADER], sentXsrf);
      dropSession();
    });
  });

  it('clears only its own xsrf cookie, and keeps the marker', () => {
    jar = { [EMBEDDED_MARKER_COOKIE]: '1', [EMBEDDED_XSRF_COOKIE]: 'embedded-id', [XSRF_COOKIE]: 'site-id' };
    // in both forms, partitioned and not, as a sign-out over https does
    dropSession(true);
    assert.deepEqual(
      cookieWrites.map((c) => c.split('=')[0]),
      [EMBEDDED_XSRF_COOKIE, EMBEDDED_XSRF_COOKIE]
    );
  });

  it('clears the ordinary pair as before without one', () => {
    jar = { [XSRF_COOKIE]: 'site-id' };
    dropSession(true);
    assert.deepEqual(
      cookieWrites.map((c) => c.split('=')[0]),
      ['JWT', 'JWT', XSRF_COOKIE, XSRF_COOKIE]
    );
  });
});
