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

  // under PREMODERATION=first the server releases the other held comments of the author too, and the answer
  // names only the one approved, so the thread is read again to show them released
  it('reads the thread again when another comment of the author is held', async () => {
    const user = { id: 'author', name: 'author' } as Comment['user'];
    const held = (id: string) => ({ id, text: 'held', user, pendingApproval: true }) as Comment;
    change((s) => {
      insertComment(s.comments, held('c3'));
      insertComment(s.comments, held('c4'));
    });
    const urls: string[] = [];
    answer = (url) => {
      urls.push(url);
      if (url.includes('/find?')) {
        const released = (id: string) => ({ comment: { ...held(id), pendingApproval: false }, replies: [] });
        return json({
          comments: [released('c3'), released('c4')],
          info: { url: 'https://example.com/post', count: 2 },
        })();
      }
      return json({ id: 'c3', approved: true })();
    };

    await approveComment('c3', 'held', true);

    assert.ok(
      urls.some((u) => u.includes('/find?')),
      'the thread is read again',
    );
    assert.equal(state.comments.allComments.c4.pendingApproval, false);
  });

  // a release under "first" that fails part-way has released the approved comment before the error
  it('reads the thread again when the approval fails', async () => {
    const user = { id: 'failing', name: 'failing' } as Comment['user'];
    change((s) => insertComment(s.comments, { id: 'c6', text: 'held', user, pendingApproval: true } as Comment));
    const urls: string[] = [];
    answer = (url) => {
      urls.push(url);
      if (url.includes('/find?')) {
        const released = { comment: { id: 'c6', text: 'held', user, pendingApproval: false }, replies: [] };
        return json({ comments: [released], info: { url: 'https://example.com/post', count: 1 } })();
      }
      return new Response(JSON.stringify({ code: 0, error: 'update failed', details: "can't approve comment" }), {
        status: 400,
        ...jsonInit,
      });
    };

    await assert.rejects(approveComment('c6', 'held', true));

    assert.ok(
      urls.some((u) => u.includes('/find?')),
      'the thread is read again',
    );
    assert.equal(state.comments.allComments.c6.pendingApproval, false);
  });

  it('reads nothing again when no other comment of the author is held', async () => {
    const user = { id: 'single', name: 'single' } as Comment['user'];
    change((s) => insertComment(s.comments, { id: 'c5', text: 'held', user, pendingApproval: true } as Comment));
    const urls: string[] = [];
    answer = (url) => {
      urls.push(url);
      return json({ id: 'c5', approved: true })();
    };

    await approveComment('c5', 'held', true);

    assert.equal(urls.length, 1, 'only the approval is asked for');
  });
});
