import { afterEach, beforeEach, describe, it, mock } from 'node:test';
import assert from 'node:assert/strict';

// first, so the modules after it find a browser to read as they load
import '../tests/browser-globals.ts';
import { requestEmailSubscription, requestTelegramLink } from './subscription-requests.ts';

const NOW = Date.UTC(2026, 0, 1);
Object.assign(globalThis, { document: { cookie: '' } });

/** answers every request with this status and body, once `wait` has passed on the clock */
function answer(status: number, body: unknown, wait = 0) {
  globalThis.fetch = (() => {
    mock.timers.tick(wait);
    return Promise.resolve(
      new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } }),
    );
  }) as unknown as typeof fetch;
}

beforeEach(() => mock.timers.enable({ apis: ['Date'], now: NOW }));
afterEach(() => mock.timers.reset());

describe('requestEmailSubscription', () => {
  it('says whether the address is subscribed at once or waits for its link', async () => {
    answer(200, { updated: true, address: 'a@b.cc' });
    assert.equal(await requestEmailSubscription('a@b.cc'), 'subscribed');
    answer(200, { updated: false, address: 'a@b.cc' });
    assert.equal(await requestEmailSubscription('a@b.cc'), 'unconfirmed');
  });

  it('takes a 409 for a subscription the reader has, and passes any other refusal on', async () => {
    answer(409, { code: 0, error: 'already verified', details: '' });
    assert.equal(await requestEmailSubscription('a@b.cc'), 'already');
    answer(400, { code: 0, error: 'not an email address', details: '' });
    await assert.rejects(requestEmailSubscription('a'));
  });
});

describe('requestTelegramLink', () => {
  it('gives the link with the time the server forgets it, counted from before the request', async () => {
    answer(200, { bot: 'bot', token: 'token' }, 3000);
    assert.deepEqual(await requestTelegramLink(), { bot: 'bot', token: 'token', expires: NOW + 10 * 60 * 1000 });
  });

  it('gives none to a reader the server has subscribed, and passes any other refusal on', async () => {
    answer(409, { code: 17, error: 'already subscribed', details: '' });
    assert.equal(await requestTelegramLink(), null);
    answer(500, { code: 0, error: 'boom', details: '' });
    await assert.rejects(requestTelegramLink());
  });
});
