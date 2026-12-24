import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';

// first, so the modules after it find a browser to read as they load
import '../../tests/browser-globals.ts';
import { HANDOFF_MESSAGE, handoffStartURL, handoffTxn, prepareHandoff, takeHandoff } from './auth.handoff.ts';

// what the module reads of the browser, and only when called: the page's address, and WebCrypto,
// which a browser has over https
Object.assign(globalThis, {
  window: { location: { href: 'https://remark42.example.com/web/iframe.html' }, crypto: globalThis.crypto },
});

describe('handoffStartURL', () => {
  it('turns the login the widget links to into the start page, with its own from and site', () => {
    const start = new URL(
      handoffStartURL(
        'https://remark42.example.com/auth/github/login?from=https%3A%2F%2Fx%2F%3FselfClose&site=s',
        'c',
      )!,
    );
    assert.equal(start.origin, 'https://remark42.example.com');
    assert.equal(start.pathname, '/auth/handoff/start');
    assert.deepEqual(Object.fromEntries(start.searchParams), {
      from: 'https://x/?selfClose',
      site: 's',
      provider: 'github',
      challenge: 'c',
    });
  });

  it('leaves a login on plain http alone', () => {
    assert.equal(handoffStartURL('http://remark42.example.com/auth/github/login?site=s', 'c'), null);
    assert.equal(handoffStartURL('http://localhost:8080/auth/github/login?site=s', 'c'), null);
  });

  it('leaves a link that is not a provider login alone', () => {
    assert.equal(handoffStartURL('https://remark42.example.com/auth/github/callback', 'c'), null);
    assert.equal(handoffStartURL('https://remark42.example.com/web/iframe.html', 'c'), null);
  });
});

describe('handoffTxn', () => {
  (
    [
      [{ type: HANDOFF_MESSAGE, txn: 'a'.repeat(32) }, 'a'.repeat(32)],
      // the id is the server's to shape
      [{ type: HANDOFF_MESSAGE, txn: 'A-b.c_9' }, 'A-b.c_9'],
      [{ type: HANDOFF_MESSAGE, txn: 'a'.repeat(128) }, 'a'.repeat(128)],
      [{ type: HANDOFF_MESSAGE, txn: 'a'.repeat(129) }, null],
      [{ type: HANDOFF_MESSAGE, txn: '' }, null],
      [{ type: HANDOFF_MESSAGE, txn: 32 }, null],
      [{ type: 'other', txn: 'a'.repeat(32) }, null],
      ['remark42-handoff', null],
      [null, null],
    ] as const
  ).forEach(([data, txn]) => {
    it(`reads ${JSON.stringify(data)} as ${JSON.stringify(txn)}`, () => {
      assert.equal(handoffTxn(data), txn);
    });
  });
});

describe('prepareHandoff', () => {
  /** the hash is made asynchronously, in a few turns of the event loop */
  async function ready() {
    for (let i = 0; i < 50; i++) {
      await new Promise((resolve) => setTimeout(resolve, 0));
    }
  }

  it('makes a verifier and its S256 challenge ahead of the click, a new one each time', async () => {
    prepareHandoff();
    await ready();
    const first = takeHandoff();
    assert.ok(first);
    assert.match(first.verifier, /^[A-Za-z0-9_-]{43}$/);
    assert.equal(first.challenge, createHash('sha256').update(first.verifier).digest('base64url'));

    await ready();
    const second = takeHandoff();
    assert.ok(second);
    assert.match(second.verifier, /^[A-Za-z0-9_-]{43}$/);
    assert.notEqual(second.verifier, first.verifier);
  });

  it('has nothing to give when none is ready yet', () => {
    takeHandoff();
    assert.equal(takeHandoff(), null);
  });
});
