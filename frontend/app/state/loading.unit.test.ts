import { describe, it } from 'node:test';
import assert from 'node:assert/strict';

import type { Comment, Node, Sorting, Tree, User } from '../common/types.ts';

// first, so the modules after it find a browser to read as they load
import '../tests/browser-globals.ts';
import { insertComment, patchComment, patchComments, replaceComment, setThread } from './comments-data.ts';
import { createThreadLoading } from './loading.ts';
import { createState } from './state.ts';
import type { CommentsState } from './state.ts';
import { addHidden } from './user-data.ts';

type Params = { limit?: number; offsetId?: string };

const author: User = { id: 'author', name: 'author', picture: '', admin: false, ip: '', block: false, verified: false };

function comment(id: string, patch: Partial<Comment> = {}): Comment {
  return {
    id,
    pid: '',
    text: '<p>text</p>',
    user: author,
    locator: { site: 'remark', url: 'https://example.com/post' },
    score: 0,
    vote: 0,
    controversy: 0,
    time: '2026-10-31T12:00:00Z',
    title: '',
    ...patch,
  } as Comment;
}

const node = (id: string, patch: Partial<Comment> = {}): Node => ({ comment: comment(id, patch) });

/** a response that arrives when the test says so */
function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason: unknown) => void;
  const promise = new Promise<T>((r, j) => {
    resolve = r;
    reject = j;
  });
  return { promise, resolve, reject };
}

/**
 * the request for comments: each call takes the next queued answer, or the standing one, and is
 * recorded as the sort and the page it asked for
 */
function fakeRequest() {
  const calls: Array<[Sorting, Params]> = [];
  const queue: Array<() => Promise<Tree>> = [];
  let standing: (() => Promise<Tree>) | null = null;
  const fn = (sort: Sorting, params: Params) => {
    calls.push([sort, params]);
    const next = queue.shift() ?? standing;
    if (!next) throw new Error(`no answer queued for request ${calls.length}`);
    return next();
  };
  return {
    fn,
    calls,
    last: () => calls[calls.length - 1],
    resolveOnce: (tree: Tree) => queue.push(() => Promise.resolve(tree)),
    returnOnce: (promise: Promise<Tree>) => queue.push(() => promise),
    resolveAlways: (tree: Tree) => {
      standing = () => Promise.resolve(tree);
    },
  };
}

/** waits for the condition to hold, giving the pending work turns of the event loop to get there */
async function until(condition: () => boolean, what: string) {
  for (let i = 0; i < 200; i++) {
    if (condition()) return;
    await new Promise((r) => setImmediate(r));
  }
  assert.fail(`never happened: ${what}`);
}

/** the widget's own state and its own changes, so that what a load does is what the reader sees */
function setup() {
  const request = fakeRequest();
  const state = createState();
  let drawn = 0;
  /** the orders the thread was shown in after the first one */
  const shown: Sorting[] = [];
  const loading = createThreadLoading({
    getPostComments: request.fn,
    pageSize: 100,
    state,
    change(fn) {
      fn(state);
      drawn++;
    },
    onSortShown: (sort) => shown.push(sort),
  });
  const comments = () => state.comments;
  /** how many times the widget was drawn since the last call */
  const draws = () => {
    const since = drawn;
    drawn = 0;
    return since;
  };

  /** what hiding a user does: the user in the hidden list, and their comments marked hidden */
  const hide = (user: User) => {
    const ids = Object.values(comments().allComments)
      .filter((c) => c.user.id === user.id)
      .map((c) => c.id);
    addHidden(state, user);
    patchComments(comments(), ids, { hidden: true });
  };
  /** what a change of sort does: the sort in the state, then the first page in it */
  const sortBy = (sort: Sorting) => {
    comments().sort = sort;
    return loading.fetchComments();
  };

  return { state, request, loading, comments, hide, sortBy, draws, shown };
}

describe('a load the reader got ahead of', () => {
  const tree = (...nodes: Node[]): Tree =>
    ({ comments: nodes, info: { url: 'https://example.com/post', count: 1 } }) as Tree;

  function started() {
    const s = setup();
    setThread(s.comments(), [node('c1')]);
    /** queues an answer for the next request and hands back its release */
    const nextResponse = () => {
      const response = deferred<Tree>();
      s.request.returnOnce(response.promise);
      return response;
    };
    return { ...s, nextResponse };
  }

  it('takes the response when nothing changed while it was on its way', async () => {
    const { request, loading, comments } = started();
    request.resolveOnce(tree(node('c1', { vote: 1, score: 1 })));

    await loading.reloadComments();

    assert.equal(request.calls.length, 1);
    assert.equal(comments().allComments.c1.vote, 1);
  });

  const changes = [
    {
      change: 'posted a comment',
      make: (c: CommentsState) => insertComment(c, comment('c2')),
      current: tree(node('c2'), node('c1')),
      kept: (c: ReturnType<ReturnType<typeof setup>['comments']>) => assert.deepEqual(c.topComments, ['c2', 'c1']),
    },
    {
      change: 'edited a comment',
      make: (c: CommentsState) => replaceComment(c, comment('c1', { text: '<p>edited</p>' })),
      current: tree(node('c1', { text: '<p>edited</p>' })),
      kept: (c: ReturnType<ReturnType<typeof setup>['comments']>) =>
        assert.equal(c.allComments.c1.text, '<p>edited</p>'),
    },
    {
      change: 'voted',
      make: (c: CommentsState) => patchComment(c, { id: 'c1', score: 1, vote: 1 }),
      current: tree(node('c1', { vote: 1, score: 1 })),
      kept: (c: ReturnType<ReturnType<typeof setup>['comments']>) => assert.equal(c.allComments.c1.vote, 1),
    },
  ];
  for (const c of changes) {
    it(`leaves out the response and requests again when the reader ${c.change} meanwhile`, async () => {
      const { request, loading, nextResponse, comments } = started();
      const older = nextResponse();
      const newer = nextResponse();

      const reload = loading.reloadComments();
      c.make(comments());
      // how the server had the thread before the reader's change
      older.resolve(tree(node('c1')));

      await until(() => request.calls.length === 2, 'the reload sent again');
      // the older response has arrived by now, and the reader's change is still in the state
      c.kept(comments());

      newer.resolve(c.current);
      await reload;

      c.kept(comments());
      assert.equal(request.calls.length, 2);
    });
  }

  it('requests again with the sort chosen meanwhile', async () => {
    const { request, loading, nextResponse, comments } = started();
    const older = nextResponse();
    const newer = nextResponse();

    const reload = loading.reloadComments();
    comments().sort = '+controversy';
    patchComment(comments(), { id: 'c1', score: 1, vote: 1 });
    older.resolve(tree(node('c1')));
    await until(() => request.calls.length === 2, 'the reload sent again');
    newer.resolve(tree(node('c1', { vote: 1, score: 1 })));
    await reload;

    assert.deepEqual(request.last(), ['+controversy', { limit: 100 }]);
  });

  it('marks the comments of a user hidden meanwhile and keeps them', async () => {
    const { request, loading, nextResponse, comments, hide } = started();
    const older = nextResponse();
    const newer = nextResponse();

    const reload = loading.reloadComments();
    hide(author);
    older.resolve(tree(node('c1')));
    await until(() => request.calls.length === 2, 'the reload sent again');
    newer.resolve(tree(node('c1')));
    await reload;

    assert.deepEqual(comments().topComments, ['c1']);
    assert.equal(comments().allComments.c1.hidden, true);
  });

  it('does not put the order of an earlier sort change back', async () => {
    const { request, nextResponse, comments, sortBy } = started();
    const first = nextResponse();
    const second = nextResponse();

    const earlier = sortBy('+controversy');
    const later = sortBy('-score');
    second.resolve(tree(node('c1', { score: 2 })));
    await later;
    // the answer to the earlier choice comes last and is in an order the reader has left
    first.resolve(tree(node('c1', { score: 1 })));
    await earlier;

    assert.equal(comments().allComments.c1.score, 2);
    assert.deepEqual(request.calls, [
      ['+controversy', { limit: 100 }],
      ['-score', { limit: 100 }],
    ]);
  });

  it('does not let an older load overwrite a newer one', async () => {
    const { request, loading, nextResponse, comments } = started();
    const first = nextResponse();
    const second = nextResponse();
    const third = nextResponse();

    const olderLoad = loading.reloadComments();
    const newerLoad = loading.reloadComments();
    second.resolve(tree(node('c1', { vote: 1, score: 1 })));
    await newerLoad;
    // the answer to the load that started first comes last
    first.resolve(tree(node('c1')));

    await until(() => request.calls.length === 3, 'the older load sent again');
    assert.equal(comments().allComments.c1.vote, 1);

    third.resolve(tree(node('c1', { vote: 1, score: 1 })));
    await olderLoad;

    assert.equal(comments().allComments.c1.vote, 1);
  });
});

describe('a thread loaded in pages', () => {
  // `count` is the server's count of the thread's comments that are not deleted
  const tree = (
    nodes: Node[],
    page: { count_left?: number; last_comment?: string; count?: number; read_only?: boolean } = {},
    pinned?: Comment[],
  ) => ({ comments: nodes, info: { url: 'https://example.com/post', count: 0, ...page }, pinned }) as Tree;
  const offsets = (calls: Array<[Sorting, Params]>) => calls.filter(([, p]) => p?.offsetId);

  it('asks for a page and keeps where it ends', async () => {
    const { request, loading, comments } = setup();
    request.resolveOnce(
      tree([{ ...node('c1'), replies: [node('r1')] }, node('c2')], { count_left: 5, last_comment: 'c2' }),
    );

    await loading.fetchComments();

    assert.deepEqual(request.calls, [['-active', { limit: 100 }]]);
    assert.deepEqual(comments().page, { countLeft: 5, lastComment: 'c2', loaded: 3 });
  });

  it('appends the next page after the last loaded thread, leaving out the threads already loaded', async () => {
    const { request, loading, comments } = setup();
    request.resolveOnce(tree([node('c1'), node('c2')], { count_left: 2, last_comment: 'c2' }));
    await loading.fetchComments();
    // the order moved between the requests, and c2 came again
    request.resolveOnce(
      tree([node('c2'), { ...node('c3'), replies: [node('r3')] }], { count_left: 0, last_comment: 'c3' }),
    );

    assert.equal(await loading.loadMoreComments(), true, 'the call says it added threads');

    assert.deepEqual(request.last(), ['-active', { limit: 100, offsetId: 'c2' }]);
    assert.deepEqual(comments().topComments, ['c1', 'c2', 'c3']);
    assert.deepEqual(comments().childComments.c3, ['r3']);
    assert.equal(comments().allComments.r3.id, 'r3');
    // the repeated c2 is not counted twice
    assert.deepEqual(comments().page, { countLeft: 0, lastComment: 'c3', loaded: 4 });
  });

  // the last thread was deleted after the first page came, and the page after it comes back empty
  it('says it added nothing when the next page is empty', async () => {
    const { request, loading, comments } = setup();
    request.resolveOnce(tree([node('c1')], { count_left: 1, last_comment: 'c1' }));
    await loading.fetchComments();
    request.resolveOnce(tree([], { count_left: 0, last_comment: 'c1' }));

    assert.equal(await loading.loadMoreComments(), false, 'the widget would announce comments that are not there');
    assert.deepEqual(comments().topComments, ['c1']);
  });

  it('requests the loaded part again with a page more when a page brings only loaded threads', async () => {
    const { request, loading, comments } = setup();
    request.resolveOnce(tree([node('c1'), node('c2')], { count_left: 1, last_comment: 'c2' }));
    await loading.fetchComments();
    // c2 was deleted since, so the server started again from the top
    request.resolveOnce(tree([node('c1')], { count_left: 1, last_comment: 'c1' }));
    request.resolveOnce(tree([node('c1'), node('c3')], { count_left: 0, last_comment: 'c3' }));

    await loading.loadMoreComments();

    assert.deepEqual(request.last(), ['-active', { limit: 102 }]);
    assert.deepEqual(comments().topComments, ['c1', 'c3']);
    assert.equal(comments().page.countLeft, 0);
  });

  it('drops a page that a request of the thread from its start overtook', async () => {
    const { request, loading, comments, sortBy } = setup();
    request.resolveOnce(tree([node('c1')], { count_left: 1, last_comment: 'c1' }));
    await loading.fetchComments();
    const page = deferred<Tree>();
    request.returnOnce(page.promise);
    request.resolveOnce(tree([node('c9')], { count_left: 1, last_comment: 'c9' }));

    const more = loading.loadMoreComments();
    await until(() => request.calls.length === 2, 'the page asked for');
    await sortBy('+time');
    page.resolve(tree([node('c2')], { count_left: 0, last_comment: 'c2' }));
    assert.equal(await more, false, 'the call says it added nothing, which the widget announces');

    assert.deepEqual(comments().topComments, ['c9']);
    assert.deepEqual(comments().page, { countLeft: 1, lastComment: 'c9', loaded: 1 });
  });

  it('settles once every request of the thread from its start has answered, one made while waiting too', async () => {
    const { request, loading, comments, sortBy } = setup();
    const first = deferred<Tree>();
    const second = deferred<Tree>();
    request.returnOnce(first.promise);
    request.returnOnce(second.promise);

    const loads = [loading.fetchComments()];
    let settled = false;
    const waiting = loading.threadSettled().then(() => {
      settled = true;
    });
    await until(() => request.calls.length === 1, 'the first request');
    loads.push(sortBy('+time'));
    await until(() => request.calls.length === 2, 'the second request');
    first.resolve(tree([node('c1')], { count_left: 1, last_comment: 'c1' }));
    await new Promise((r) => setImmediate(r));
    assert.equal(settled, false, 'the second request is still on its way');

    second.resolve(tree([node('c9')], { count_left: 0, last_comment: 'c9' }));
    await Promise.all(loads);
    await waiting;

    assert.deepEqual(comments().topComments, ['c9']);
  });

  it('settles only after an older request of the thread from its start answers after a newer one', async () => {
    const { request, loading, sortBy } = setup();
    const older = deferred<Tree>();
    const newer = deferred<Tree>();
    request.returnOnce(older.promise);
    request.returnOnce(newer.promise);

    const loads = [loading.fetchComments()];
    await until(() => request.calls.length === 1, 'the older request');
    loads.push(sortBy('+time'));
    await until(() => request.calls.length === 2, 'the newer request');
    let settled = false;
    const waiting = loading.threadSettled().then(() => {
      settled = true;
    });
    newer.resolve(tree([node('c9')], { count_left: 0, last_comment: 'c9' }));
    await loads[1];
    await new Promise((r) => setImmediate(r));
    assert.equal(settled, false, 'the older request is still on its way');

    request.resolveAlways(tree([node('c9')], { count_left: 0, last_comment: 'c9' }));
    older.resolve(tree([node('c1')], { count_left: 1, last_comment: 'c1' }));
    await Promise.all(loads);
    await waiting;
    assert.equal(settled, true);
  });

  it('settles at once with no request of the thread from its start on its way', async () => {
    const { loading } = setup();
    await loading.threadSettled();
  });

  it('reloads as many comments as are loaded', async () => {
    const { request, loading, comments } = setup();
    // the loaded part comes back whole, up to c7 where it ended
    request.resolveAlways(tree([node('c1'), node('c7')], { count_left: 4, last_comment: 'c7' }));
    const deepInTheThread = () => (comments().page = { countLeft: 4, lastComment: 'c7', loaded: 250 });

    deepInTheThread();
    await loading.reloadComments();
    deepInTheThread();
    await loading.fetchComments({ keepLoaded: true });
    deepInTheThread();
    // the first page of a new order, or of a thread opened again
    await loading.fetchComments();

    assert.deepEqual(request.calls, [
      ['-active', { limit: 250 }],
      ['-active', { limit: 250 }],
      ['-active', { limit: 100 }],
    ]);
  });

  it('brings back the thread that ended the loaded part when comments added since push it out of a reload', async () => {
    const { request, loading, comments } = setup();
    request.resolveOnce(tree([node('c1'), node('c2')], { count_left: 1, last_comment: 'c2' }));
    await loading.fetchComments();
    // a reply to c1 takes the room c2 had, and the server stops before c2
    request.resolveOnce(tree([{ ...node('c1'), replies: [node('r1')] }], { count_left: 2, last_comment: 'c1' }));
    request.resolveOnce(tree([node('c2')], { count_left: 1, last_comment: 'c2' }));

    await loading.reloadComments();

    assert.deepEqual(request.last(), ['-active', { limit: 100, offsetId: 'c1' }]);
    assert.deepEqual(comments().topComments, ['c1', 'c2']);
    assert.equal(comments().page.countLeft, 1);
  });

  it('leaves the rest of the thread to Show more when a reload does not find a thread deleted since', async () => {
    const { request, loading, comments } = setup();
    request.resolveOnce(tree([node('c1'), node('c2')], { count_left: 50, last_comment: 'c2' }));
    await loading.fetchComments();
    // c2 is deleted with no replies, so no answer has it, and every page leaves more to load
    request.resolveOnce(tree([node('c1'), node('c3')], { count_left: 49, last_comment: 'c3' }));
    request.resolveOnce(tree([node('c4')], { count_left: 48, last_comment: 'c4' }));
    request.resolveOnce(tree([node('c5')], { count_left: 47, last_comment: 'c5' }));
    request.resolveAlways(tree([node('c6')], { count_left: 46, last_comment: 'c6' }));

    await loading.reloadComments();

    // the first page, the reload and two pages after it
    assert.equal(request.calls.length, 4);
    assert.deepEqual(comments().topComments, ['c1', 'c3', 'c4', 'c5']);
    assert.equal(comments().page.countLeft, 47);
  });

  it('brings back a thread that moved behind the unloaded ones on a reload', async () => {
    const { request, loading, comments } = setup();
    request.resolveOnce(tree([node('a'), node('b')], { count_left: 2, last_comment: 'b' }));
    await loading.fetchComments();
    // a reply moved b ahead, and with it b fills the reload, so a is left out though b, the last loaded thread, is back
    request.resolveOnce(tree([{ ...node('b'), replies: [node('rb')] }], { count_left: 3, last_comment: 'b' }));
    request.resolveOnce(tree([node('a')], { count_left: 2, last_comment: 'a' }));

    await loading.reloadComments();

    assert.deepEqual(request.last(), ['-active', { limit: 100, offsetId: 'b' }]);
    assert.deepEqual(comments().topComments, ['b', 'a']);
  });

  it('leaves the pages of a new sort to the reader when a reload answers after the sort changed', async () => {
    const { request, loading, comments, sortBy } = setup();
    request.resolveOnce(tree([node('a'), node('b')], { count_left: 2, last_comment: 'b' }));
    await loading.fetchComments();
    const reloaded = deferred<Tree>();
    const sorted = deferred<Tree>();
    request.returnOnce(reloaded.promise);
    request.returnOnce(sorted.promise);

    const reload = loading.reloadComments();
    const sort = sortBy('+time');
    await until(() => request.calls.length === 3, 'the reload and the sort both asked');
    // the reload comes back short of b, but the thread is now asked for in another order
    reloaded.resolve(tree([node('a')], { count_left: 3, last_comment: 'a' }));
    sorted.resolve(tree([node('x')], { count_left: 3, last_comment: 'x' }));
    await Promise.all([reload, sort]);

    // no page of the new order follows the old cursor
    assert.equal(request.calls.length, 3);
    assert.deepEqual(comments().topComments, ['x']);
  });

  it('asks again from where a reload ended when it lands while a page is on its way', async () => {
    const { request, loading, comments } = setup();
    request.resolveOnce(tree([node('a'), node('b')], { count_left: 3, last_comment: 'b' }));
    await loading.fetchComments();
    const reloaded = deferred<Tree>();
    const page = deferred<Tree>();
    request.returnOnce(reloaded.promise);
    request.returnOnce(page.promise);
    request.resolveOnce(tree([node('b')], { count_left: 3, last_comment: 'b' }));
    request.resolveAlways(tree([node('zz')], { count_left: 0 }));

    const reload = loading.reloadComments();
    const click = loading.loadMoreComments();
    await until(() => request.calls.length === 3, 'the reload and the page both asked');
    // a reply to a took the room b had
    reloaded.resolve(tree([{ ...node('a'), replies: [node('ra')] }], { count_left: 4, last_comment: 'a' }));
    await until(() => comments().topComments.join() === 'a', 'the reload in the state');
    // the page the click asked for starts after b, which the reload no longer holds
    page.resolve(tree([node('c')], { count_left: 2, last_comment: 'c' }));
    await Promise.all([reload, click]);

    // the click's own page brought b back, so the reload asks for nothing more
    assert.equal(request.calls.length, 4);
    assert.deepEqual(request.last(), ['-active', { limit: 100, offsetId: 'a' }]);
    assert.deepEqual(comments().topComments, ['a', 'b']);
  });

  it('brings back on a reload the threads of a page that came while the reload was on its way', async () => {
    const { request, loading, comments } = setup();
    request.resolveOnce(tree([node('a'), node('b')], { count_left: 3, last_comment: 'b' }));
    await loading.fetchComments();
    const reloaded = deferred<Tree>();
    request.returnOnce(reloaded.promise);
    request.resolveOnce(tree([node('c')], { count_left: 2, last_comment: 'c' }));
    // the reload is sent again for the grown part, and a reply to a leaves c out of it
    request.resolveOnce(
      tree([{ ...node('a'), replies: [node('ra')] }, node('b')], { count_left: 3, last_comment: 'b' }),
    );
    request.resolveOnce(tree([node('c')], { count_left: 2, last_comment: 'c' }));

    const reload = loading.reloadComments();
    await loading.loadMoreComments();
    reloaded.resolve(tree([node('a'), node('b')], { count_left: 3, last_comment: 'b' }));
    await reload;

    assert.deepEqual(request.last(), ['-active', { limit: 100, offsetId: 'b' }]);
    assert.deepEqual(comments().topComments, ['a', 'b', 'c']);
  });

  it('keeps the thread of a user hidden since on a reload, and looks for nothing', async () => {
    const { request, loading, comments, hide } = setup();
    const troll = { ...author, id: 'troll' };
    request.resolveOnce(tree([node('a', { user: troll }), node('b')], { count_left: 5, last_comment: 'b' }));
    await loading.fetchComments();
    hide(troll);
    request.resolveAlways(tree([node('a', { user: troll }), node('b')], { count_left: 5, last_comment: 'b' }));

    await loading.reloadComments();

    assert.equal(request.calls.length, 2);
    assert.deepEqual(comments().topComments, ['a', 'b']);
    assert.equal(comments().allComments.a.hidden, true);
    assert.equal(comments().allComments.b.hidden, undefined);
  });

  it('looks for the thread of a hidden user that a reload left out, as for any thread on screen', async () => {
    const { request, loading, comments, hide } = setup();
    const troll = { ...author, id: 'troll' };
    request.resolveOnce(tree([node('a', { user: troll }), node('b')], { count_left: 5, last_comment: 'b' }));
    await loading.fetchComments();
    hide(troll);
    // the reload ends before the hidden user's thread, which the next page then brings
    request.resolveOnce(tree([node('b')], { count_left: 6, last_comment: 'b' }));
    request.resolveOnce(tree([node('a', { user: troll })], { count_left: 5, last_comment: 'a' }));

    await loading.reloadComments();

    assert.equal(request.calls.length, 3);
    assert.deepEqual(request.last(), ['-active', { limit: 100, offsetId: 'b' }]);
    assert.deepEqual(comments().topComments, ['b', 'a']);
    assert.equal(comments().allComments.a.hidden, true);
  });

  it('keeps a thread hidden while the reload was on its way, and looks for nothing', async () => {
    const { request, loading, comments, hide } = setup();
    const troll = { ...author, id: 'troll' };
    const page = tree([node('a', { user: troll }), node('b')], { count_left: 5, last_comment: 'b' });
    request.resolveOnce(page);
    await loading.fetchComments();
    const reloaded = deferred<Tree>();
    request.returnOnce(reloaded.promise);
    request.resolveAlways(page);

    const reload = loading.reloadComments();
    hide(troll);
    reloaded.resolve(page);
    await reload;

    // the hide changed the comments, so the reload is sent again, and no page follows it
    assert.equal(request.calls.length, 3);
    assert.deepEqual(offsets(request.calls), []);
    assert.deepEqual(comments().topComments, ['a', 'b']);
    assert.equal(comments().allComments.a.hidden, true);
  });

  it('keeps looking for a thread that an earlier reload answering meanwhile left out', async () => {
    const { request, loading, comments } = setup();
    request.resolveOnce(tree([node('a'), node('b')], { count_left: 2, last_comment: 'b' }));
    await loading.fetchComments();
    const older = deferred<Tree>();
    const newer = deferred<Tree>();
    request.returnOnce(older.promise);
    request.returnOnce(newer.promise);
    // a reply to a fills the reload, and b is left out
    const short = tree([{ ...node('a'), replies: [node('ra')] }], { count_left: 3, last_comment: 'a' });
    request.resolveOnce(short);
    request.resolveOnce(tree([node('b')], { count_left: 2, last_comment: 'b' }));

    const first = loading.reloadComments();
    const second = loading.reloadComments();
    await until(() => request.calls.length === 3, 'both reloads asked');
    older.resolve(short);
    await first;
    // the newer reload is sent again, since the older one changed the comments meanwhile
    newer.resolve(short);
    await second;

    assert.deepEqual(request.last(), ['-active', { limit: 100, offsetId: 'a' }]);
    assert.deepEqual(comments().topComments, ['a', 'b']);
  });

  it('reloads a thread loaded to its end whole', async () => {
    const { request, loading, comments } = setup();
    comments().page = { countLeft: 0, lastComment: 'c7', loaded: 250 };
    request.resolveAlways(tree([node('c1')]));

    await loading.reloadComments();

    assert.deepEqual(request.last(), ['-active', { limit: 0 }]);
  });

  it('requests a reload with the loaded part as it is when the request goes out again', async () => {
    const { request, loading, comments } = setup();
    request.resolveOnce(tree([node('c1'), node('c2')], { count_left: 2, last_comment: 'c2' }));
    await loading.fetchComments();
    const reloaded = deferred<Tree>();
    request.returnOnce(reloaded.promise);
    request.resolveOnce(tree([node('c3')], { count_left: 0, last_comment: 'c3' }));
    request.resolveOnce(tree([node('c1'), node('c2'), node('c3')], { last_comment: 'c3' }));

    const reload = loading.reloadComments();
    // a page arrives while the reload is on its way, so the reload is sent again
    await loading.loadMoreComments();
    reloaded.resolve(tree([node('c1'), node('c2')], { count_left: 2, last_comment: 'c2' }));
    await reload;

    // the whole thread is loaded by the time the reload is sent again, so it asks for all of it
    assert.deepEqual(request.last(), ['-active', { limit: 0 }]);
    assert.deepEqual(comments().topComments, ['c1', 'c2', 'c3']);
  });

  it('requests the thread again whole when a thread moved ahead of the loaded ones while they were paged through', async () => {
    const { request, loading, comments } = setup();
    request.resolveOnce(tree([node('c1'), node('c2')], { count_left: 2, last_comment: 'c2', count: 4 }));
    await loading.fetchComments();
    // a reply moved c3 ahead of c2, so the last page holds c4 alone
    request.resolveOnce(tree([node('c4')], { count_left: 0, last_comment: 'c4', count: 5 }));
    request.resolveOnce(
      tree([{ ...node('c3'), replies: [node('r3')] }, node('c1'), node('c2'), node('c4')], { count: 5 }),
    );

    await loading.loadMoreComments();

    assert.deepEqual(request.last(), ['-active', { limit: 0 }]);
    assert.deepEqual(comments().topComments, ['c3', 'c1', 'c2', 'c4']);
  });

  it('adds a page that holds only threads of hidden users, each comment marked', async () => {
    const { request, loading, comments, hide } = setup();
    hide(author);
    const other = { ...author, id: 'other' };
    request.resolveOnce(tree([node('c1', { user: other })], { count_left: 3, last_comment: 'c1' }));
    await loading.fetchComments();
    request.resolveOnce(tree([node('c2'), node('c3')], { count_left: 1, last_comment: 'c3' }));

    await loading.loadMoreComments();

    assert.equal(request.calls.length, 2);
    assert.deepEqual(comments().topComments, ['c1', 'c2', 'c3']);
    assert.deepEqual(
      ['c1', 'c2', 'c3'].map((id) => comments().allComments[id].hidden === true),
      [false, true, true],
    );
    assert.equal(comments().page.countLeft, 1);
  });

  it('counts neither a held nor a deleted comment when it looks for a thread that moved ahead', async () => {
    for (const fields of [{ pendingApproval: true }, { delete: true }]) {
      const { request, loading, comments } = setup();
      const left = { comment: comment('c1', fields), replies: [] };
      request.resolveOnce(tree([left, node('c2')], { count_left: 2, last_comment: 'c2', count: 3 }));
      await loading.fetchComments();
      // a vote moved c3 ahead of c2, so the last page holds c4 alone. The server counts c2, c3 and c4
      request.resolveOnce(tree([node('c4')], { count_left: 0, last_comment: 'c4', count: 3 }));
      request.resolveOnce(tree([node('c3'), left, node('c2'), node('c4')], { count: 3 }));

      await loading.loadMoreComments();

      assert.deepEqual(request.last(), ['-active', { limit: 0 }], JSON.stringify(fields));
      assert.deepEqual(comments().topComments, ['c3', 'c1', 'c2', 'c4']);
    }
  });

  it('looks at the loaded comments as they are at the end of the thread, not as they came', async () => {
    const loadToTheEnd = async (patch: Partial<Comment>, came: Partial<Comment>, count: number) => {
      const { request, loading, state } = setup();
      request.resolveOnce(tree([node('c1', came), node('c2')], { count_left: 1, last_comment: 'c2', count: 3 }));
      await loading.fetchComments();
      patchComment(state.comments, { id: 'c1', ...patch });
      request.resolveOnce(tree([node('c4')], { count_left: 0, last_comment: 'c4', count }));
      request.resolveAlways(tree([node('c3'), node('c1', patch), node('c2'), node('c4')], { count }));
      await loading.loadMoreComments();
      return { whole: request.last()[1].limit === 0, shown: state.comments.topComments };
    };

    // approved since: the server counts one more, and nothing is missing
    const approved = await loadToTheEnd({ pendingApproval: false }, { pendingApproval: true }, 3);
    assert.deepEqual(approved, { whole: false, shown: ['c1', 'c2', 'c4'] });

    // deleted by the reader since, while c3 moved ahead: the server counts one less, and c3 is missing
    const removed = await loadToTheEnd({ delete: true }, {}, 3);
    assert.deepEqual(removed, { whole: true, shown: ['c3', 'c1', 'c2', 'c4'] });
  });

  it('finds the thread of a reply posted here when it moved ahead of the loaded ones', async () => {
    const { request, loading, state } = setup();
    request.resolveOnce(tree([node('c1'), node('c2')], { count_left: 2, last_comment: 'c2', count: 3 }));
    await loading.fetchComments();
    // an admin's reply to c9, which is held and on no loaded page, moves that thread ahead of c2
    insertComment(state.comments, comment('r9', { pid: 'c9' }));
    state.info = { ...state.info, count: 4 };
    // so the last page holds c4 alone. The server counts c1, c2, c4 and r9
    request.resolveOnce(tree([node('c4')], { count_left: 0, last_comment: 'c4', count: 4 }));
    const held = { ...node('c9', { pendingApproval: true }), replies: [node('r9', { pid: 'c9' })] };
    request.resolveOnce(tree([held, node('c1'), node('c2'), node('c4')], { count: 4 }));

    await loading.loadMoreComments();

    assert.deepEqual(request.last(), ['-active', { limit: 0 }]);
    assert.deepEqual(state.comments.topComments, ['c9', 'c1', 'c2', 'c4']);
    assert.deepEqual(state.comments.childComments.c9, ['r9']);
  });

  it('runs one load after another, so two never ask for the same page', async () => {
    const { request, loading, comments } = setup();
    request.resolveOnce(tree([node('c1')], { count_left: 3, last_comment: 'c1' }));
    await loading.fetchComments();
    const page = deferred<Tree>();
    request.returnOnce(page.promise);
    request.resolveOnce(tree([node('c3'), node('c4')], { last_comment: 'c4' }));

    const click = loading.loadMoreComments();
    const link = loading.loadMoreComments({ rest: true });
    page.resolve(tree([node('c2')], { count_left: 2, last_comment: 'c2' }));
    await Promise.all([click, link]);

    assert.deepEqual(request.calls.slice(1), [
      ['-active', { limit: 100, offsetId: 'c1' }],
      ['-active', { limit: 0, offsetId: 'c2' }],
    ]);
    assert.deepEqual(comments().topComments, ['c1', 'c2', 'c3', 'c4']);
  });

  it('keeps the count that the reader changed while a page was on its way', async () => {
    const { request, loading, state, comments } = setup();
    request.resolveOnce(tree([node('c1'), node('c2')], { count_left: 2, last_comment: 'c2', count: 4 }));
    await loading.fetchComments();
    const page = deferred<Tree>();
    request.returnOnce(page.promise);

    const more = loading.loadMoreComments();
    await until(() => request.calls.length === 2, 'the page was requested');
    replaceComment(comments(), comment('c1', { delete: true }));
    state.info = { ...state.info, count: 3 };
    // an admin closed the post meanwhile, which the page tells
    page.resolve(tree([node('c3')], { count_left: 1, last_comment: 'c3', count: 4, read_only: true }));
    await more;

    assert.equal(state.info.count, 3);
    assert.equal(state.info.read_only, true);
    assert.deepEqual(comments().topComments, ['c1', 'c2', 'c3']);
  });

  it("takes the server's count from a page when an admin closed the post while it was on its way", async () => {
    const { request, loading, state } = setup();
    request.resolveOnce(tree([node('c1')], { count_left: 2, last_comment: 'c1', count: 3 }));
    await loading.fetchComments();
    const page = deferred<Tree>();
    request.returnOnce(page.promise);

    const more = loading.loadMoreComments();
    await until(() => request.calls.length === 2, 'the page was requested');
    state.info = { ...state.info, read_only: true };
    page.resolve(tree([node('c2')], { count_left: 1, last_comment: 'c2', count: 5, read_only: true }));
    await more;

    assert.equal(state.info.count, 5);
  });

  // the count a page brings can be from before the reader's own change or from after it, and only the right one tells
  // whether a thread is missing
  it('asks for the last page again when the reader changed the count while it was on its way', async () => {
    const older = Array.from({ length: 100 }, (_, i) => node(`c${101 - i}`));
    const added = node('c102');
    const reply = (c: CommentsState) => insertComment(c, comment('r1', { pid: 'c50' }));
    const remove = (c: CommentsState) => replaceComment(c, comment('c60', { delete: true }));
    // `counted` is how much of the change the count of the page has already
    const changes = [
      { what: 'a reply', apply: [reply], moves: 1, counted: 0 },
      { what: 'a removal', apply: [remove], moves: -1, counted: 0 },
      { what: 'a removal and a reply', apply: [remove, reply], moves: 0, counted: -1 },
    ];
    for (const { what, apply, moves, counted } of changes) {
      for (const threads of [[added], []]) {
        const { request, loading, state } = setup();
        request.resolveOnce(tree(older, { count_left: 1, last_comment: 'c2', count: 101 }));
        await loading.fetchComments();
        const page = deferred<Tree>();
        request.returnOnce(page.promise);

        const more = loading.loadMoreComments();
        await until(() => request.calls.length === 2, 'the page was requested');
        apply.forEach((change) => change(state.comments));
        state.info = { ...state.info, count: 101 + moves };
        page.resolve(tree([node('c1')], { count: 101 + threads.length + counted }));
        const count = 101 + threads.length + moves;
        request.resolveOnce(tree([node('c1')], { count }));
        request.resolveOnce(tree([...threads, ...older, node('c1')], { count }));
        await more;

        const asked = request.calls.slice(1).map(([, params]) => params);
        const last = { limit: 100, offsetId: 'c2' };
        const name = `${what}, ${threads.length} new threads`;
        assert.deepEqual(state.comments.topComments, [...threads, ...older, node('c1')].map((n) => n.comment.id), name);
        assert.deepEqual(asked, threads.length > 0 ? [last, last, { limit: 0 }] : [last, last], name);
        assert.equal(state.info.count, count, name);
      }
    }
  });

  it('loads the whole rest of the thread when asked for it', async () => {
    const { request, loading, comments } = setup();
    request.resolveOnce(tree([node('c1')], { count_left: 2, last_comment: 'c1' }));
    await loading.fetchComments();
    request.resolveOnce(tree([node('c2'), node('c3')]));

    await loading.loadMoreComments({ rest: true });

    assert.deepEqual(request.last(), ['-active', { limit: 0, offsetId: 'c1' }]);
    assert.deepEqual(comments().topComments, ['c1', 'c2', 'c3']);
    assert.equal(comments().page.countLeft, 0);
  });

  it('requests nothing when the whole thread is loaded', async () => {
    const { request, loading } = setup();
    request.resolveOnce(tree([node('c1')]));
    await loading.fetchComments();

    await loading.loadMoreComments();

    assert.equal(request.calls.length, 1);
  });

  it('shows the pins of later pages from the list the first page carries', async () => {
    const { request, loading, comments } = setup();
    const pinned = comment('r8', { pid: 'c8', pin: true });
    request.resolveOnce(tree([node('c1')], { count_left: 3, last_comment: 'c1' }, [pinned]));

    await loading.fetchComments();

    assert.deepEqual(comments().pinnedComments, ['r8']);
    assert.deepEqual(comments().allComments.r8, pinned);
    // the thread itself still holds only the first page
    assert.deepEqual(comments().topComments, ['c1']);
  });

  it('keeps the pins of a thread that came whole in the order of the thread', async () => {
    const { request, loading, comments } = setup();
    const newer = node('c2', { pin: true });
    const older = node('c1', { pin: true });
    // newest first, while the server lists pins oldest first
    request.resolveOnce(tree([newer, older], {}, [older.comment, newer.comment]));

    await loading.fetchComments();

    assert.deepEqual(comments().pinnedComments, ['c2', 'c1']);
  });

  it("marks the comments of hidden users on every page, and drops their pins from the server's list", async () => {
    const { request, loading, comments, hide } = setup();
    hide(author);
    const other = { ...author, id: 'other' };
    request.resolveOnce(
      tree([node('c1', { user: other }), node('c2')], { count_left: 2, last_comment: 'c2' }, [
        comment('c9', { pin: true }),
      ]),
    );
    await loading.fetchComments();
    request.resolveOnce(
      tree([{ ...node('c3', { pin: true }), replies: [node('c5', { user: other })] }, node('c4', { user: other })], {
        count_left: 0,
      }),
    );

    await loading.loadMoreComments();

    assert.deepEqual(comments().topComments, ['c1', 'c2', 'c3', 'c4']);
    assert.deepEqual(comments().childComments.c3, ['c5']);
    assert.deepEqual(
      Object.values(comments().allComments)
        .filter((c) => c.hidden)
        .map((c) => c.id),
      ['c2', 'c3'],
    );
    // c9, their pin in the server's list, is dropped as the list is taken. Their pin that comes in
    // a page, c3, is kept and marked like any comment of theirs, and the pinned block is what
    // leaves it out
    assert.deepEqual(comments().pinnedComments, ['c3']);
    assert.equal(comments().page.loaded, 5);
  });
});

describe('how often a load draws the widget', () => {
  const tree = (nodes: Node[], page: { count_left?: number; last_comment?: string } = {}) =>
    ({ comments: nodes, info: { url: 'https://example.com/post', count: 0, ...page } }) as Tree;

  it('draws twice for the first page: the preloader, then the thread', async () => {
    const { request, loading, draws, comments } = setup();
    const response = deferred<Tree>();
    request.returnOnce(response.promise);

    const load = loading.fetchComments();

    assert.equal(draws(), 1);
    assert.equal(comments().isFetching, true);
    response.resolve(tree([node('c1')]));
    await load;
    assert.equal(draws(), 1);
    assert.equal(comments().isFetching, false);
  });

  it('draws once for a reload, which keeps the thread on screen meanwhile', async () => {
    const { request, loading, draws } = setup();
    request.resolveAlways(tree([node('c1')]));
    await loading.fetchComments();
    draws();

    await loading.reloadComments();

    assert.equal(draws(), 1);
  });

  it('draws once for a reload that was requested twice, with the response it took', async () => {
    const { request, loading, draws, comments } = setup();
    request.resolveOnce(tree([node('c1')]));
    await loading.fetchComments();
    draws();
    const older = deferred<Tree>();
    request.returnOnce(older.promise);
    request.resolveOnce(tree([node('c2'), node('c1')]));

    const reload = loading.reloadComments();
    insertComment(comments(), comment('c2'));
    older.resolve(tree([node('c1')]));
    await reload;

    assert.equal(request.calls.length, 3);
    assert.equal(draws(), 1);
  });

  it('draws once for each page', async () => {
    const { request, loading, draws } = setup();
    request.resolveOnce(tree([node('c1')], { count_left: 2, last_comment: 'c1' }));
    await loading.fetchComments();
    draws();
    request.resolveOnce(tree([node('c2')], { count_left: 1, last_comment: 'c2' }));
    request.resolveOnce(tree([node('c3')], { count_left: 0, last_comment: 'c3' }));

    await loading.loadMoreComments();
    assert.equal(draws(), 1);
    await loading.loadMoreComments();
    assert.equal(draws(), 1);
  });

  it('draws nothing for a page that a request of the thread from its start overtook', async () => {
    const { request, loading, draws, sortBy } = setup();
    request.resolveOnce(tree([node('c1')], { count_left: 2, last_comment: 'c1' }));
    await loading.fetchComments();
    const page = deferred<Tree>();
    request.returnOnce(page.promise);
    request.resolveOnce(tree([node('c9')], { count_left: 2, last_comment: 'c9' }));

    const more = loading.loadMoreComments();
    await until(() => request.calls.length === 2, 'the page requested');
    await sortBy('-score');
    draws();
    page.resolve(tree([node('c2')], { count_left: 1, last_comment: 'c2' }));
    await more;

    assert.equal(draws(), 0);
  });
});

describe('a first load that fails', () => {
  const tree = (...nodes: Node[]): Tree =>
    ({ comments: nodes, info: { url: 'https://example.com/post', count: 1 } }) as Tree;

  it('takes the preloader away and passes the failure on, keeping what was loaded', async () => {
    const { request, loading, comments } = setup();
    setThread(comments(), [node('c1')]);
    const failure = new Error('no answer');
    request.returnOnce(Promise.reject(failure));

    const fetching: boolean[] = [];
    const pending = loading.fetchComments();
    fetching.push(comments().isFetching);
    await assert.rejects(pending, /no answer/);
    fetching.push(comments().isFetching);

    assert.deepEqual(fetching, [true, false], 'the preloader came and has to go once the request fails');
    assert.equal(comments().loadError, failure, 'the failure is what the widget shows the reader');
    assert.deepEqual(comments().topComments, ['c1']);
  });

  it('ends the preloader when an answer cannot be read either', async () => {
    const { request, loading, comments } = setup();
    // what the fetcher hands over for a page that is not JSON, such as a proxy's sign-in page
    request.returnOnce(Promise.resolve('<html>sign in</html>' as unknown as Tree));

    await assert.rejects(loading.fetchComments());

    assert.equal(comments().isFetching, false);
    assert.notEqual(comments().loadError, null);
  });

  it('leaves the preloader to a later request still on its way', async () => {
    const { request, loading, comments } = setup();
    let fail!: (err: Error) => void;
    request.returnOnce(new Promise<Tree>((_, reject) => (fail = reject)));
    const later = deferred<Tree>();
    request.returnOnce(later.promise);

    const first = loading.fetchComments();
    const second = loading.fetchComments();
    fail(new Error('no answer'));
    await assert.rejects(first, /no answer/);

    assert.equal(comments().isFetching, true, 'the later request still has the place');
    assert.equal(comments().loadError, null, 'the later request may still succeed');
    later.resolve(tree(node('c1')));
    await second;
    assert.equal(comments().isFetching, false);
  });

  it('takes the preloader away although a reload, which shows none, is still on its way', async () => {
    const { request, loading, comments } = setup();
    let fail!: (err: Error) => void;
    request.returnOnce(new Promise<Tree>((_, reject) => (fail = reject)));
    const reload = deferred<Tree>();
    request.returnOnce(reload.promise);

    const first = loading.fetchComments();
    // what signing in does meanwhile
    const reloading = loading.reloadComments();
    fail(new Error('no answer'));
    await assert.rejects(first, /no answer/);

    assert.equal(comments().isFetching, false, 'no other request will take the preloader away');
    assert.notEqual(comments().loadError, null);
    reload.resolve(tree(node('c1')));
    await reloading;
    assert.equal(comments().loadError, null, 'the reload brought the thread');
  });

  it('shows no failure once the thread has loaded, even with no comments', async () => {
    const { request, loading, comments } = setup();
    request.resolveOnce(tree());
    await loading.fetchComments();
    request.returnOnce(Promise.reject(new Error('no answer')));

    // what a change of sort does
    await assert.rejects(loading.fetchComments(), /no answer/);

    assert.equal(comments().isFetching, false);
    assert.equal(comments().loadError, null, 'the thread that loaded stays on screen as it was');
  });

  it('shows no failure that a reload made later has made moot', async () => {
    const { request, loading, comments } = setup();
    let fail!: (err: Error) => void;
    request.returnOnce(new Promise<Tree>((_, reject) => (fail = reject)));
    request.resolveOnce(tree(node('c1')));

    const first = loading.fetchComments();
    await loading.reloadComments();
    fail(new Error('no answer'));
    await assert.rejects(first, /no answer/);

    assert.equal(comments().isFetching, false);
    assert.equal(comments().loadError, null, 'the thread came with the reload');
    assert.deepEqual(comments().topComments, ['c1']);
  });

  it('forgets the failure once the thread loads', async () => {
    const { request, loading, comments } = setup();
    request.returnOnce(Promise.reject(new Error('no answer')));
    await assert.rejects(loading.fetchComments());
    request.resolveOnce(tree(node('c1')));

    await loading.reloadComments();

    assert.equal(comments().loadError, null);
    assert.deepEqual(comments().topComments, ['c1']);
  });
});

describe('a change of sort order', () => {
  const tree = (id: string, info: { count_left?: number; last_comment?: string } = {}) =>
    ({ comments: [node(id)], info: { url: 'https://example.com/post', count: 1, ...info } }) as Tree;
  const failure = new Error('no answer');

  /** a thread on screen in the default order, all of it when `loaded`, or still on its way */
  async function opened(loaded = true) {
    const s = setup();
    const response = () => {
      const next = deferred<Tree>();
      s.request.returnOnce(next.promise);
      return next;
    };
    const firstAnswer = response();
    const first = s.loading.fetchComments();
    if (loaded) {
      firstAnswer.resolve(tree('old'));
      await first;
    }
    const order = s.comments().sort;
    /** lets everything that has an answer run to its end */
    const settle = () => new Promise((r) => setImmediate(r));
    return { ...s, response, first, firstAnswer, order, settle };
  }

  it('keeps the preloader until the chosen order comes, when the first page answers before it', async () => {
    const { request, comments, sortBy, response, first, firstAnswer, settle } = await opened(false);
    const sorted = response();
    const sort = sortBy('+time');

    firstAnswer.resolve(tree('first page'));
    await settle();
    assert.equal(comments().isFetching, true, 'the chosen order is still on its way');
    assert.deepEqual(comments().topComments, []);

    sorted.resolve(tree('sorted'));
    await Promise.all([first, sort]);
    assert.equal(comments().isFetching, false);
    assert.deepEqual(comments().topComments, ['sorted']);
    assert.equal(request.calls.length, 2, 'the chosen order is asked for once');
  });

  it('keeps the order of the last of two changes, whichever answers first', async () => {
    for (const lastFirst of [false, true]) {
      const { comments, sortBy, response, settle } = await opened();
      const answers = [response(), response()];
      const changes = [sortBy('+time'), sortBy('-score')];
      const trees = [tree('earlier'), tree('last')];

      for (const i of lastFirst ? [1, 0] : [0, 1]) {
        answers[i].resolve(trees[i]);
        await settle();
      }
      await Promise.all(changes);

      assert.equal(comments().sort, '-score');
      assert.deepEqual(comments().topComments, ['last']);
      assert.equal(comments().isFetching, false);
    }
  });

  it('goes back to the order on screen when it fails, keeps the comments and says why', async () => {
    const { request, comments, sortBy, order } = await opened();
    request.returnOnce(Promise.reject(failure));

    await assert.rejects(sortBy('+time'), /no answer/);

    assert.equal(comments().sort, order);
    assert.deepEqual(comments().topComments, ['old']);
    assert.equal(comments().isFetching, false);
    assert.equal(comments().sortError, failure);
    assert.equal(comments().loadError, null, 'a Retry has nothing to bring: the thread is there');
  });

  it('continues the thread on screen with a page asked for while a change is on its way', async () => {
    const { request, loading, comments, sortBy, response, first, firstAnswer, order, settle } = await opened(false);
    firstAnswer.resolve(tree('old', { count_left: 1, last_comment: 'old' }));
    await first;
    const sorted = response();
    const page = response();

    const sort = assert.rejects(sortBy('+time'), /no answer/);
    const more = loading.loadMoreComments();
    await settle();
    sorted.reject(failure);
    await sort;
    page.resolve(tree('next'));
    await more;

    assert.deepEqual(request.last(), [order, { limit: 100, offsetId: 'old' }]);
    assert.deepEqual(comments().topComments, ['old', 'next']);
  });

  it('goes back to the order on screen when the last of two changes fails, not to the one before it', async () => {
    const { request, comments, sortBy, response, order } = await opened();
    const [earlier, last] = [response(), response()];
    const changes = [sortBy('+time'), sortBy('-score')];

    earlier.resolve(tree('earlier'));
    last.reject(failure);
    const results = await Promise.allSettled(changes);

    assert.deepEqual(results.map((r) => r.status), ['rejected', 'rejected']);
    assert.equal(comments().sort, order);
    assert.deepEqual(comments().topComments, ['old']);
    assert.equal(comments().sortError, failure);
    assert.equal(request.calls.length, 3);
  });

  it('tells of an order a reload brought although every change of order failed', async () => {
    const { request, loading, comments, sortBy, response, shown } = await opened();
    const [earlier, reloaded, last] = [response(), response(), response()];
    const changes = [sortBy('+time')];
    const reload = loading.reloadComments();
    reloaded.resolve(tree('reloaded'));
    await reload;
    changes.push(sortBy('-score'));

    earlier.reject(failure);
    last.reject(failure);
    await Promise.allSettled(changes);

    assert.equal(comments().sort, '+time');
    assert.deepEqual(shown, ['+time']);
    assert.equal(request.calls.length, 4);
  });

  it('leaves the order and the error to a later change when an earlier one fails', async () => {
    const { comments, sortBy, response } = await opened();
    const [earlier, last] = [response(), response()];
    const changes = [sortBy('+time'), sortBy('-score')];

    earlier.reject(failure);
    await assert.rejects(changes[0], /no answer/);
    assert.equal(comments().sort, '-score');
    assert.equal(comments().isFetching, true);
    assert.equal(comments().sortError, null);

    last.resolve(tree('last'));
    await changes[1];
    assert.deepEqual(comments().topComments, ['last']);
    assert.equal(comments().sortError, null);
  });

  it('shows the first page, and why the order is not the chosen one, when the change made while it was on its way fails', async () => {
    for (const failsFirst of [true, false]) {
      const { comments, sortBy, response, first, firstAnswer, order, settle } = await opened(false);
      const sorted = response();
      const sort = sortBy('+time').catch((e: unknown) => e);

      const answers = [() => sorted.reject(failure), () => firstAnswer.resolve(tree('first page'))];
      for (const answer of failsFirst ? answers : answers.reverse()) {
        answer();
        await settle();
      }
      assert.equal(await sort, failure);
      await first;

      assert.equal(comments().sort, order);
      assert.deepEqual(comments().topComments, ['first page']);
      assert.equal(comments().loadError, null);
      assert.equal(comments().sortError, failure);
      assert.equal(comments().isFetching, false);
    }
  });

  it('shows the first page when two changes made while it was on its way fail, in either order', async () => {
    for (const lastFirst of [false, true]) {
      const { comments, sortBy, response, first, firstAnswer, order, settle } = await opened(false);
      const answers = [response(), response()];
      const earlier = sortBy('+time');
      firstAnswer.resolve(tree('first page'));
      await settle();
      const changes = [earlier, sortBy('-score')];

      for (const i of lastFirst ? [1, 0] : [0, 1]) {
        answers[i].reject(failure);
        await settle();
      }
      await Promise.allSettled(changes);
      await first;

      assert.equal(comments().sort, order);
      assert.deepEqual(comments().topComments, ['first page']);
      assert.equal(comments().loadError, null);
      assert.equal(comments().sortError, failure);
    }
  });

  it('asks once for the last order when the change before it fails, with a reload on its way too', async () => {
    const { request, loading, comments, sortBy, response, settle } = await opened();
    const [reloaded, earlier, last] = [response(), response(), response()];
    const reload = loading.reloadComments();
    const changes = [sortBy('+time')];
    reloaded.resolve(tree('old'));
    await settle();
    changes.push(sortBy('-score'));

    earlier.reject(failure);
    await settle();
    last.resolve(tree('last'));
    await Promise.allSettled([...changes, reload]);

    assert.deepEqual(comments().topComments, ['last']);
    assert.deepEqual(request.calls.map(([sort]) => sort).slice(2), ['+time', '-score']);
  });

  it('leaves the preloader to the last change when the reader comes back to an order still on its way', async () => {
    const { request, loading, comments, sortBy, response, order, first, firstAnswer, settle } = await opened(false);
    const [, back] = [response(), response()];
    const changes = [sortBy('+time'), sortBy(order)];

    firstAnswer.resolve(tree('first page'));
    await settle();
    assert.equal(comments().isFetching, true);
    assert.deepEqual(comments().topComments, []);

    back.resolve(tree('back', { count_left: 1, last_comment: 'back' }));
    await Promise.all([first, changes[1]]);
    assert.deepEqual(comments().topComments, ['back']);
    request.resolveOnce(tree('page two', { count_left: 0 }));
    await loading.loadMoreComments();
    assert.equal(request.calls.length, 4);
  });

  it('keeps the pages loaded since when an earlier request in the same order answers late', async () => {
    const { request, loading, comments, sortBy, response, order, first, firstAnswer } = await opened(false);
    const [, back] = [response(), response()];
    const changes = [sortBy('+time'), sortBy(order)];
    back.resolve(tree('back', { count_left: 1, last_comment: 'back' }));
    await changes[1];
    request.resolveOnce(tree('page two', { count_left: 0 }));
    await loading.loadMoreComments();

    firstAnswer.resolve(tree('first page'));
    await first;

    assert.deepEqual(comments().topComments, ['back', 'page two']);
  });

  it('shows the failure of the thread, not of the order, while no thread has loaded', async () => {
    const { comments, sortBy, response, first, firstAnswer } = await opened(false);
    const sorted = response();
    const sort = sortBy('+time');

    firstAnswer.reject(new Error('first'));
    sorted.reject(failure);
    await Promise.allSettled([first, sort]);

    assert.equal(comments().loadError, failure);
    assert.equal(comments().sortError, null);
  });

  it('says nothing of a failed change once the thread is asked for again, as Retry does', async () => {
    const { request, loading, comments, sortBy, response, first, firstAnswer } = await opened(false);
    const sorted = response();
    const sort = sortBy('+time');
    sorted.reject(failure);
    await assert.rejects(sort, /no answer/);
    request.resolveOnce(tree('retried'));

    await loading.fetchComments();
    firstAnswer.resolve(tree('first page'));
    await first;

    assert.deepEqual(comments().topComments, ['retried']);
    assert.equal(comments().sortError, null);
  });

  it('asks again in the order on screen for a reload that a failed change had set another order for', async () => {
    const { request, loading, comments, sortBy, response, order } = await opened();
    const [sorted, reloaded] = [response(), response()];
    request.resolveOnce(tree('new'));

    const sort = sortBy('+time');
    const reload = loading.reloadComments();
    sorted.reject(failure);
    await assert.rejects(sort, /no answer/);
    reloaded.resolve(tree('sorted'));
    await reload;

    assert.deepEqual(request.last(), [order, { limit: 0 }]);
    assert.deepEqual(comments().topComments, ['new']);
    assert.equal(comments().sort, order);
  });
});
