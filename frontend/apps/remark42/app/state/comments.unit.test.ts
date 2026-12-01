import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

// first, so the modules after it find a browser to read as they load
import '../tests/browser-globals.ts';
import type { Comment } from '../common/types.ts';
import { approveComment, setCommentsReadOnlyState } from './comments.ts';
import { insertComment } from './comments-data.ts';
import { change, setRedraw, state } from './state.ts';

Object.assign(globalThis, { document: { cookie: '' } });

/** the server takes every request, once the test lets the answer go */
let hold: Promise<void> = Promise.resolve();
const jsonInit = { headers: { 'Content-Type': 'application/json' } };
/** what the next request is answered with, and what it was sent with */
let answer: (url: string, init: RequestInit) => Response = () => new Response('{}', jsonInit);
let sent: { url: string; init: RequestInit } | undefined;

const json = (body: unknown) => () => new Response(JSON.stringify(body), jsonInit);

globalThis.fetch = (async (url: string, init: RequestInit) => {
  sent = { url, init };
  await hold;
  return answer(url, init);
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

describe('approving a comment', () => {
  /** a comment of the thread, as the server sent it to an admin, per the hold it carries */
  const put = (id: string, pendingApproval: boolean) => {
    change((s) => insertComment(s.comments, { id, text: 'held', pendingApproval } as Comment));
  };

  it('asks the server to approve it, and takes the hold off the comment', async () => {
    put('c1', true);
    answer = json({ id: 'c1', approved: true });

    await approveComment('c1', 'held', true);

    assert.match(sent?.url ?? '', /\/admin\/comment\/c1\/approve\?/);
    assert.match(sent?.url ?? '', /[?&]approved=1(&|$)/);
    assert.equal(JSON.parse(String(sent?.init.body)).text, 'held');
    assert.equal(state.comments.allComments.c1.pendingApproval, false);
  });

  it('puts the hold back when the server took the approval away', async () => {
    put('c2', false);
    answer = json({ id: 'c2', approved: false });

    await approveComment('c2', 'held', false);

    assert.match(sent?.url ?? '', /[?&]approved=0(&|$)/);
    assert.equal(state.comments.allComments.c2.pendingApproval, true);
  });
});
