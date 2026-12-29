import { afterEach, beforeEach, describe, it, mock } from 'node:test';
import assert from 'node:assert/strict';

// first, so the modules after it find a browser to read as they load
import '../tests/browser-globals.ts';
import { CONFIRMATION_POLL_INTERVAL } from './confirmation-watch.ts';
import { change, state } from './state.ts';
import { checkTelegramLink, keepAddress, keptAddress, requestTelegramLink, subscribeByEmail } from './subscriptions.ts';
import type { User } from '../common/types.ts';

const NOW = Date.UTC(2026, 0, 1);
const LINK = { bot: 'bot', token: 'token', expires: NOW };
Object.assign(globalThis, { document: { cookie: '', hidden: false, addEventListener() {}, removeEventListener() {} } });

const response = (status: number, body: unknown) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });

/** answers every request with this status and body, after what happens while the request is under way */
function answer(status: number, body: unknown, meanwhile: () => void = () => {}) {
  globalThis.fetch = (() => {
    meanwhile();
    return Promise.resolve(response(status, body));
  }) as unknown as typeof fetch;
}

/** a reader with no subscription */
const signIn = (id: string) =>
  change((s) => {
    s.user = { id } as User;
  });

/** lets the wait for a link ask the server once, which has the reader subscribed with the address by now */
async function linkOpened(id: string, address: string) {
  answer(200, { user: { id }, address });
  mock.timers.tick(CONFIRMATION_POLL_INTERVAL);
  await new Promise((r) => setImmediate(r));
}

beforeEach(() => {
  mock.timers.enable({ apis: ['Date', 'setInterval'], now: NOW });
  signIn('reader');
});
afterEach(() => mock.timers.reset());

describe('subscribeByEmail', () => {
  it('marks the reader the server subscribes at once', async () => {
    keepAddress('reader', 'a@b.cc');
    answer(200, { updated: true, address: 'a@b.cc' });
    assert.equal(await subscribeByEmail('a@b.cc'), 'subscribed');
    assert.equal(state.user?.email_subscription, true);
    assert.equal(keptAddress('reader'), '');
  });

  it('marks the reader once the link sent to the address is opened, and for no other address', async () => {
    keepAddress('reader', 'a@b.cc');
    answer(200, { updated: false, address: 'a@b.cc' });
    assert.equal(await subscribeByEmail('a@b.cc'), 'unconfirmed');
    await linkOpened('reader', 'earlier@b.cc');
    assert.ok(!state.user?.email_subscription);
    keepAddress('another', '');
    assert.equal(keptAddress('another'), '');
    assert.equal(keptAddress('reader'), 'a@b.cc');
    await linkOpened('reader', 'A@b.cc');
    assert.equal(state.user?.email_subscription, true);
    assert.equal(keptAddress('reader'), '');
  });

  it('takes a 409 for a subscription the reader has, and passes any other refusal on', async () => {
    answer(409, { code: 0, error: 'already verified', details: '' });
    assert.equal(await subscribeByEmail('a@b.cc'), 'already');
    assert.equal(state.user?.email_subscription, true);
    answer(400, { code: 0, error: 'not an email address', details: '' });
    await assert.rejects(subscribeByEmail('a'));
  });
});

describe('requestTelegramLink', () => {
  it('gives the link with the time the server forgets it, counted from before the request', async () => {
    answer(200, { bot: 'bot', token: 'token' }, () => mock.timers.tick(3000));
    assert.deepEqual(await requestTelegramLink(), { bot: 'bot', token: 'token', expires: NOW + 10 * 60 * 1000 });
  });

  it('gives none to a reader the server has subscribed, and passes any other refusal on', async () => {
    answer(409, { code: 17, error: 'already subscribed', details: '' });
    assert.equal(await requestTelegramLink(), null);
    assert.equal(state.user?.telegram_subscription, true);
    answer(500, { code: 0, error: 'boom', details: '' });
    await assert.rejects(requestTelegramLink());
  });
});

describe('checkTelegramLink', () => {
  it('marks the reader subscribed once the bot has them, and passes a refusal on', async () => {
    answer(404, { code: 0, error: 'request is not verified yet', details: '' });
    await assert.rejects(checkTelegramLink(LINK));
    assert.ok(!state.user?.telegram_subscription);
    answer(200, { updated: true });
    await checkTelegramLink(LINK);
    assert.equal(state.user?.telegram_subscription, true);
  });
});

describe('an answer that comes once another account has signed in', () => {
  const refused = { code: 0, error: 'already subscribed', details: '' };
  const cases: [string, number, unknown, () => Promise<unknown>][] = [
    ['subscribed by email', 200, { updated: true, address: 'a@b.cc' }, () => subscribeByEmail('a@b.cc')],
    ['subscribed by email before', 409, refused, () => subscribeByEmail('a@b.cc')],
    ['subscribed in Telegram before', 409, refused, requestTelegramLink],
    ['the bot has the reader', 200, { updated: true }, () => checkTelegramLink(LINK)],
  ];
  for (const [name, status, body, ask] of cases) {
    it(`leaves that account as it is: ${name}`, async () => {
      answer(status, body, () => signIn('other'));
      await ask();
      assert.deepEqual(state.user, { id: 'other' });
    });
  }

  it('leaves the wait of that account for its own link running', async () => {
    let arrive = (_: Response) => {};
    globalThis.fetch = (() => new Promise<Response>((r) => (arrive = r))) as unknown as typeof fetch;
    const late = subscribeByEmail('reader@b.cc');
    signIn('other');
    answer(200, { updated: false, address: 'other@b.cc' });
    await subscribeByEmail('other@b.cc');
    arrive(response(200, { updated: false, address: 'reader@b.cc' }));
    await late;

    await linkOpened('other', 'other@b.cc');
    assert.equal(state.user?.email_subscription, true);
  });
});
