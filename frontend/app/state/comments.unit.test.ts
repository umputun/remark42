import assert from 'node:assert/strict';
import { afterEach, beforeEach, describe, it } from 'node:test';

// first, so the modules after it find a browser to read as they load
import '../tests/browser-globals.ts';
import { LS_SORT_KEY } from '../common/constants.ts';
import { type Comment, CommentMode } from '../common/types.ts';
import { USER_MISMATCH } from '../utils/errorUtils.ts';
import {
  addComment,
  approveComment,
  closeSentForm,
  reloadComments,
  removeComment,
  setCommentMode,
  setCommentsReadOnlyState,
  updateComment,
  updateSorting,
} from './comments.ts';
import { insertComment } from './comments-data.ts';
import { change, setRedraw, state } from './state.ts';

Object.assign(globalThis, { document: { cookie: '' } });

/** the server takes every request, once the test lets the answer go */
let hold: Promise<void> = Promise.resolve();
const jsonInit = { headers: { 'Content-Type': 'application/json' } };
/** what the next request is answered with, and what it was sent with */
let answer: (url: string, init: RequestInit) => Response | Promise<Response> = () => new Response('{}', jsonInit);
let sent: { url: string; init: RequestInit } | undefined;

const json = (body: unknown) => () => new Response(JSON.stringify(body), jsonInit);

globalThis.fetch = (async (url: string, init: RequestInit) => {
  sent = { url, init };
  await hold;
  return answer(url, init);
}) as unknown as typeof fetch;

describe('the form open under a comment', () => {
  it('stays when one under another comment is to close', () => {
    setCommentMode({ id: 'b', state: CommentMode.Edit });

    setCommentMode({ id: 'a', state: CommentMode.None });
    assert.deepEqual(state.comments.activeComment, { id: 'b', state: CommentMode.Edit });

    setCommentMode({ id: 'b', state: CommentMode.None });
    assert.equal(state.comments.activeComment, null);
  });

  it('closes once its text was sent, and one opened meanwhile stays, under the same comment too', () => {
    setCommentMode({ id: 'a', state: CommentMode.Reply });
    const sent = state.comments.activeComment;
    setCommentMode({ id: 'a', state: CommentMode.None });
    setCommentMode({ id: 'a', state: CommentMode.Reply });

    closeSentForm(sent);
    assert.deepEqual(state.comments.activeComment, { id: 'a', state: CommentMode.Reply });

    closeSentForm(state.comments.activeComment);
    assert.equal(state.comments.activeComment, null);
  });
});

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

  it('closes a reply form when the post is closed, and leaves an edit alone', async () => {
    const left = async (mode: CommentMode, readOnly: boolean) => {
      setCommentMode({ id: 'a', state: mode });
      await setCommentsReadOnlyState(readOnly);
      return state.comments.activeComment?.state ?? null;
    };

    assert.equal(await left(CommentMode.Edit, true), CommentMode.Edit);
    assert.equal(await left(CommentMode.Edit, false), CommentMode.Edit);
    assert.equal(await left(CommentMode.Reply, false), CommentMode.Reply);
    assert.equal(await left(CommentMode.Reply, true), null);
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

  it('reads nothing again when the approval is refused for its session', async () => {
    for (const [status, code] of [[401, 0], [403, USER_MISMATCH]]) {
      const urls: string[] = [];
      answer = (url) => {
        urls.push(url);
        return new Response(JSON.stringify({ code }), { status, ...jsonInit });
      };

      await assert.rejects(approveComment('c6', 'held', true));

      assert.equal(urls.length, 1, `${status}: only the approval is asked for`);
    }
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

// the count heads the thread for a screen reader, and the server leaves held and deleted comments
// out of it; the reader's own changes move it until the next load brings the server's
describe('a form under a comment that is deleted', () => {
  it('goes with the comment, and stays when the server refuses', async () => {
    change((s) => {
      insertComment(s.comments, { id: 'f1', text: 'text' } as Comment);
      s.user = { id: 'admin', name: 'admin', admin: true } as typeof s.user;
    });
    setCommentMode({ id: 'f1', state: CommentMode.Edit });

    answer = () => new Response('{}', { ...jsonInit, status: 500 });
    await assert.rejects(removeComment('f1'));
    assert.deepEqual(state.comments.activeComment, { id: 'f1', state: CommentMode.Edit });

    answer = json({});
    await removeComment('f1');
    assert.equal(state.comments.activeComment, null);
  });
});

describe('deleting a pinned comment', () => {
  it('takes it out of the pinned block', async () => {
    change((s) => {
      insertComment(s.comments, { id: 'p1', pin: true, user: { id: 'u1' } } as Comment);
      s.comments.pinnedComments = ['p1'];
      s.user = { id: 'admin', admin: true } as typeof s.user;
    });
    answer = json({});

    await removeComment('p1');

    assert.deepEqual(state.comments.pinnedComments, []);
  });
});

describe('the post count', () => {
  const count = (n: number) =>
    change((s) => {
      s.info = { ...s.info, count: n };
    });
  const comment = (id: string, fields: Partial<Comment> = {}) =>
    ({ id, text: 'text', user: { id: 'u', name: 'u' }, locator: { site: 's', url: 'u' }, ...fields }) as Comment;

  it('counts a posted comment, and not one held for a moderator', async () => {
    count(3);
    answer = json(comment('n1'));
    await addComment('text', 'title');
    assert.equal(state.info.count, 4);

    answer = json(comment('n2', { pendingApproval: true }));
    await addComment('text', 'title');
    assert.equal(state.info.count, 4);
  });

  it('counts once a comment that a load brought before the post was answered', async () => {
    change((s) => insertComment(s.comments, comment('r1')));
    count(4);
    answer = json(comment('r1'));

    await addComment('text', 'title');

    assert.equal(state.info.count, 4);
  });

  it('takes out a comment an edit holds again, and one deleted', async () => {
    change((s) => {
      insertComment(s.comments, comment('e1'));
      insertComment(s.comments, comment('e2'));
      s.user = { id: 'admin', name: 'admin', admin: true } as typeof s.user;
    });
    count(5);
    answer = json(comment('e1', { pendingApproval: true }));
    await updateComment('e1', 'with a link');
    assert.equal(state.info.count, 4);

    answer = json({});
    await removeComment('e2');
    assert.equal(state.info.count, 3);
  });

  // the count of such a load is from before the removal or from after it, and nothing in the thread tells which.
  // Here another comment was published meanwhile, so the count from after the removal is the one the page had
  for (const [when, brought] of [['before', 5], ['after', 4]] as const) {
    it(`takes the server's count when a load made ${when} the removal answers before it`, async () => {
      change((s) => {
        insertComment(s.comments, comment('d1'));
        s.user = { id: 'admin', name: 'admin', admin: true } as typeof s.user;
      });
      count(4);
      const info = state.info;
      let onServer = brought as number;
      let release!: () => void;
      const removal = new Promise<Response>((resolve) => {
        release = () => resolve(json({})());
      });
      answer = (url) => url.includes('/find') ? json({ comments: [], info: { ...info, count: onServer } })() : removal;

      const removed = removeComment('d1');
      await reloadComments();
      onServer = 4;
      release();
      await removed;

      assert.equal(state.info.count, 4);
    });
  }

  it('takes out two comments deleted at once without loading the thread again', async () => {
    change((s) => {
      insertComment(s.comments, comment('t1'));
      insertComment(s.comments, comment('t2'));
      s.user = { id: 'admin', name: 'admin', admin: true } as typeof s.user;
    });
    count(5);
    const urls: string[] = [];
    answer = (url) => {
      urls.push(url);
      return json({})();
    };

    await Promise.all([removeComment('t1'), removeComment('t2')]);

    assert.equal(state.info.count, 3);
    assert.equal(urls.length, 2, 'only the removals are asked for');
  });

  it('counts a held comment once it is approved', async () => {
    // an author with nothing else held, so the thread is not read again
    const user = { id: 'approved-alone', name: 'approved-alone' } as Comment['user'];
    change((s) => insertComment(s.comments, comment('a1', { pendingApproval: true, user })));
    count(2);
    answer = json({ id: 'a1', approved: true });
    await approveComment('a1', 'text', true);
    assert.equal(state.info.count, 3);
  });
});

describe('a change of sort order', () => {
  /** the answers to the requests of the thread, held by order until the test lets one go */
  const answers = new Map<string, (res: Response) => void>();
  const thread = { comments: [], info: { url: 'https://example.com/post', count: 0 } };
  const serverFetch = globalThis.fetch;

  beforeEach(() => {
    localStorage.removeItem(LS_SORT_KEY);
    globalThis.fetch = ((url: string) =>
      new Promise((resolve) => {
        answers.set(new URL(url).searchParams.get('sort') ?? '', resolve);
      })) as unknown as typeof fetch;
  });
  afterEach(() => {
    globalThis.fetch = serverFetch;
  });

  it('remembers the last order chosen, whichever answers first', async () => {
    const changes = [updateSorting('+time'), updateSorting('-score')];
    answers.get('-score')?.(json(thread)());
    await changes[1];
    answers.get('+time')?.(json(thread)());
    await changes[0];

    assert.equal(localStorage.getItem(LS_SORT_KEY), '-score');
  });

  it('remembers the order on screen when the reader leaves it and comes back before the other one loads', async () => {
    const shown = state.comments.sort;
    const away = updateSorting('+active');
    const back = updateSorting(shown);
    answers.get('+active')?.(json(thread)());
    answers.get(shown)?.(json(thread)());
    await Promise.all([away, back]);

    assert.equal(localStorage.getItem(LS_SORT_KEY), shown);
  });

  it('remembers the order a reload brought when the request of the change itself fails', async () => {
    const chosen = updateSorting('+controversy');
    const own = answers.get('+controversy');
    const reload = reloadComments();
    answers.get('+controversy')?.(json(thread)());
    await reload;
    // the reload has changed the comments, so an answer would be asked for again
    own?.(new Response('{"code":0,"error":"no"}', { ...jsonInit, status: 500 }));
    await chosen;

    assert.equal(state.comments.sort, '+controversy');
    assert.equal(state.comments.sortError, null);
    assert.equal(localStorage.getItem(LS_SORT_KEY), '+controversy');
  });

  it('remembers no order that failed, and takes the error of the last change away when the next one starts', async () => {
    const failed = updateSorting('+time');
    answers.get('+time')?.(new Response('{"code":0,"error":"no"}', { ...jsonInit, status: 500 }));
    await failed;
    assert.notEqual(state.comments.sortError, null);
    assert.equal(localStorage.getItem(LS_SORT_KEY), null);

    const next = updateSorting('+score');
    assert.equal(state.comments.sortError, null);
    answers.get('+score')?.(json(thread)());
    await next;
    assert.equal(localStorage.getItem(LS_SORT_KEY), '+score');
  });
});
