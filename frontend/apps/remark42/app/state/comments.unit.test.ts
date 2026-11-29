import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

// first, so the modules after it find a browser to read as they load
import '../tests/browser-globals.ts';
import { setCommentsReadOnlyState } from './comments.ts';
import { change, setRedraw, state } from './state.ts';

Object.assign(globalThis, { document: { cookie: '' } });

/** the server takes every request, once the test lets the answer go */
let hold: Promise<void> = Promise.resolve();
globalThis.fetch = (async () => {
  await hold;
  return new Response('{}', { headers: { 'Content-Type': 'application/json' } });
}) as unknown as typeof fetch;

describe('closing the post for new comments', () => {
  it('replaces the post info, which every comment draws from', async () => {
    const before = state.info;

    await setCommentsReadOnlyState(true);

    assert.equal(state.info.read_only, true);
    assert.notEqual(state.info, before);
  });

  // a second click on the control before the first answer asks for the same thing again
  it('keeps the post info when the answer changes nothing in it', async () => {
    await setCommentsReadOnlyState(true);
    const before = state.info;
    let draws = 0;
    setRedraw(() => draws++);

    await setCommentsReadOnlyState(true);
    setRedraw(() => undefined);

    assert.equal(state.info, before);
    assert.equal(draws, 1);
  });

  it('keeps the post info of an open post, which carries no flag, when it is opened', async () => {
    const open = { url: 'https://example.com/post', count: 1 };
    change((s) => {
      s.info = open;
    });

    await setCommentsReadOnlyState(false);

    assert.equal(state.info, open);
  });

  it('keeps what a load that answered meanwhile put into the post info', async () => {
    let release!: () => void;
    hold = new Promise((resolve) => {
      release = resolve;
    });

    const closed = setCommentsReadOnlyState(true);
    change((s) => {
      s.info = { ...s.info, count: 2 };
    });
    release();
    await closed;

    assert.equal(state.info.count, 2);
    assert.equal(state.info.read_only, true);
  });
});
