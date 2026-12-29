import { afterEach, beforeEach, describe, it, mock } from 'node:test';
import assert from 'node:assert/strict';

// first, so the modules after it find a browser to read as they load
import '../../tests/browser-globals.ts';
import { sha1Hex } from '../../common/sha1.ts';
import type { User } from '../../common/types.ts';
import { takeSignin } from '../../state/waiting-signins.ts';
import { RequestError, USER_MISMATCH } from '../../utils/errorUtils.ts';
import { getPersistedEmail, resetPersistedEmail } from './auth.utils.ts';
import { createEmailSignin, LINK_POLL_MS } from './email-signin.ts';

const address = 'reader@example.com';
const reader = { id: `email_${sha1Hex(address)}`, name: 'reader' };
const token = `e30.${btoa('{}')}.signature`;
const mismatch = new RequestError(USER_MISMATCH);

const page = Object.assign(new EventTarget(), { cookie: '' });
const events = new EventTarget();
Object.assign(globalThis, { document: page });
Object.assign(window, {
  addEventListener: events.addEventListener.bind(events),
  removeEventListener: events.removeEventListener.bind(events),
});

/** the requests made, by the end of their path, and what each path is answered with; a missing one is 404 */
let requests: string[] = [];
let answers: Record<string, () => { status?: number; body?: unknown } | Promise<never>> = {};
globalThis.fetch = (async (input: string) => {
  const url = new URL(input);
  const path = url.pathname.replace(/^\/api\/v1/, '');
  requests.push(path + (url.searchParams.has('token') ? '?token' : ''));
  const { status = 200, body = {} } = await (answers[path]?.() ?? { status: 404 });
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
}) as unknown as typeof fetch;
const asked = (path: string) => requests.filter((r) => r === path).length;

/** lets every request answered and every promise waiting on one move on, with no time passing */
async function flush() {
  for (let i = 0; i < 20; i++) {
    await new Promise((resolve) => setImmediate(resolve));
  }
}

/** one more look at the cookie, and what it starts */
async function look() {
  mock.timers.tick(LINK_POLL_MS);
  await flush();
}

/** the reader the widget shows */
let shownId: string | undefined;
/** whether the form said it signed them in itself */
let madeHere: boolean | undefined;
const shown = () => shownId;
const signin = (user: User, made: boolean) => {
  shownId = user.id;
  madeHere = made;
};

/** why the link did not show the reader it signed in */
let refusals: unknown[] = [];
const refused = (reason: unknown) => refusals.push(reason);

let byEmail: ReturnType<typeof createEmailSignin>;

beforeEach(() => {
  mock.timers.enable({ apis: ['setInterval'] });
  requests = [];
  answers = {
    '/auth/email/login': () => ({}),
    '/auth/status': () => ({ body: { status: 'not logged in' } }),
    '/user': () => ({ body: reader }),
  };
  page.cookie = 'XSRF-TOKEN=before';
  resetPersistedEmail();
  shownId = undefined;
  refusals = [];
  byEmail = createEmailSignin(signin, refused);
});

afterEach(() => {
  byEmail.watchLink(false);
  mock.timers.reset();
});

describe('the token from the email', () => {
  it('signs its reader in and keeps the address', async () => {
    await byEmail.send(address, 'reader', false);
    await byEmail.confirm(token);

    assert.equal(shown(), reader.id);
    assert.equal(madeHere, true);
    assert.equal(getPersistedEmail(), address);
  });

  it('is sent once, however often it is asked for', async () => {
    const first = byEmail.confirm(token);
    assert.equal(byEmail.confirming(), true);
    await Promise.all([first, byEmail.confirm(token)]);
    await byEmail.confirm(token);

    assert.equal(asked('/auth/email/login?token'), 1);
    assert.equal(byEmail.confirming(), false);
  });

  it('refused as used signs in whoever the session is of, and keeps no address for them', async () => {
    await byEmail.send(address, 'reader', false);
    answers['/auth/email/login'] = () => ({ status: 403 });
    answers['/auth/status'] = () => ({ body: { status: 'logged in' } });
    answers['/user'] = () => ({ body: { id: 'github_1' } });
    await byEmail.confirm(token);

    assert.equal(shown(), 'github_1');
    assert.equal(madeHere, false);
    assert.equal(getPersistedEmail(), '');
  });

  it('refused with nobody signed in rejects with the refusal, and can be sent again', async () => {
    answers['/auth/email/login'] = () => ({ status: 403 });
    await assert.rejects(byEmail.confirm(token), { code: 403 });
    assert.equal(shown(), undefined);

    answers['/auth/email/login'] = () => ({});
    await byEmail.confirm(token);
    assert.equal(shown(), reader.id);
  });

  it('rejects when its account cannot be shown, with the refusal of the token if there was one', async () => {
    byEmail = createEmailSignin(
      (user, made) => user.id === reader.id ? signin(user, made) : Promise.reject(mismatch),
      refused,
    );
    answers['/auth/status'] = () => ({ body: { status: 'logged in' } });
    answers['/user'] = () => ({ body: { id: 'github_1' } });
    await assert.rejects(byEmail.confirm(token), { code: USER_MISMATCH });

    answers['/auth/email/login'] = () => ({ status: 403 });
    await assert.rejects(byEmail.confirm(token), { code: 403 });

    Object.assign(answers, { '/auth/email/login': () => ({}), '/user': () => ({ body: reader }) });
    await byEmail.confirm(token);
    assert.equal(shown(), reader.id);
  });
});

describe('the link from the email', () => {
  beforeEach(async () => {
    await byEmail.send(address, 'reader', false);
    byEmail.watchLink(true);
    requests = [];
  });

  it('asks for the user only once the cookie has changed, and keeps the address', async () => {
    await look();
    assert.deepEqual(requests, []);

    page.cookie = 'XSRF-TOKEN=after';
    await look();
    assert.equal(shown(), reader.id);
    assert.equal(madeHere, false, "the link's own page signed them in");
    assert.equal(getPersistedEmail(), address);

    page.cookie = 'XSRF-TOKEN=later';
    await look();
    assert.equal(asked('/user'), 1);
  });

  it('keeps no address for a reader who signed in otherwise on another page', async () => {
    answers['/user'] = () => ({ body: { id: 'github_1' } });
    page.cookie = 'XSRF-TOKEN=after';
    await look();

    assert.equal(shown(), 'github_1');
    assert.equal(getPersistedEmail(), '');
  });

  it('is looked for at once when the reader comes back to the page', async () => {
    page.cookie = 'XSRF-TOKEN=after';
    events.dispatchEvent(new Event('focus'));
    await flush();

    assert.equal(shown(), reader.id);
  });

  it('is taken when its page tells of it, before the cookie changes, and not once the step is left', async () => {
    assert.equal(await takeSignin(), true);
    assert.equal(shown(), reader.id);
    assert.equal(getPersistedEmail(), address);

    byEmail = createEmailSignin(signin, refused);
    byEmail.watchLink(true);
    byEmail.watchLink(false);
    assert.equal(await takeSignin(), false);
    assert.equal(asked('/user'), 1);
  });

  it('is not asked about again with a cookie the server refused', async () => {
    // a 401 also clears the cookie, a 403 leaves it to be read again
    answers['/user'] = () => ({ status: 403 });
    page.cookie = 'XSRF-TOKEN=after';
    await look();
    await look();

    assert.equal(asked('/user'), 1);
  });

  it('says why its account cannot be shown, and is not asked about again with the same cookie', async () => {
    byEmail.watchLink(false);
    byEmail = createEmailSignin(() => Promise.reject(mismatch), refused);
    byEmail.watchLink(true);
    page.cookie = 'XSRF-TOKEN=after';
    await look();
    await look();

    assert.equal(asked('/user'), 1);
    assert.deepEqual(refusals, [mismatch]);
    assert.equal(await takeSignin(), false);
  });

  it('is asked about again after a request that did not get through', async () => {
    answers['/user'] = () => Promise.reject(new TypeError('Failed to fetch'));
    page.cookie = 'XSRF-TOKEN=after';
    await look();
    assert.equal(shown(), undefined);

    answers['/user'] = () => ({ body: reader });
    await look();
    assert.equal(shown(), reader.id);
  });

  it('is looked for no more once the step is left', async () => {
    byEmail.watchLink(false);
    page.cookie = 'XSRF-TOKEN=after';
    await look();
    events.dispatchEvent(new Event('focus'));
    await flush();

    assert.deepEqual(requests, []);
  });
});
