import { describe, it } from 'node:test';
import assert from 'node:assert/strict';

import type { Comment, Node, Sorting, Tree, User } from '../../common/types';

// first, so the modules after it find a browser to read as they load
import '../../tests/browser-globals.ts';
import { createStore, combineReducers } from '../create-store.js';
import * as commentsReducers from './reducers.ts';
import { info } from '../post-info/reducers.ts';
import { hiddenUsers } from '../user/reducers.ts';
import { createThreadLoading, setComments } from './loading.ts';
import { USER_HIDE } from '../user/types.ts';
import {
  COMMENT_PATCH,
  COMMENTS_APPEND,
  COMMENTS_EDIT,
  COMMENTS_PAGE_SET,
  COMMENTS_PATCH,
  COMMENTS_SET_SORT,
} from './types.ts';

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
  const promise = new Promise<T>((r) => {
    resolve = r;
  });
  return { promise, resolve };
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

/** the widget's own reducers, so that what a load does is what the reader sees */
function setup() {
  const request = fakeRequest();
  const loading = createThreadLoading({ getPostComments: request.fn, pageSize: 100 });
  const store = createStore(combineReducers({ comments: commentsReducers.comments, info, hiddenUsers }));
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  const dispatch = store.dispatch as (action: any) => any;
  const comments = () => store.getState().comments;

  /** what hiding a user dispatches: the user in the hidden list, and their comments marked hidden */
  const hide = (user: User) => {
    const ids = Object.values(comments().allComments as Record<string, Comment>)
      .filter((c) => c.user.id === user.id)
      .map((c) => c.id);
    dispatch({ type: USER_HIDE, user });
    dispatch({ type: COMMENTS_PATCH, ids, patch: { hidden: true } });
  };
  /** what a change of sort does: the sort in the store, then the first page in it */
  const sortBy = (sort: Sorting) => {
    dispatch({ type: COMMENTS_SET_SORT, payload: sort });
    return dispatch(loading.fetchComments());
  };

  return { dispatch, request, loading, comments, hide, sortBy };
}

describe('a load the reader got ahead of', () => {
  const tree = (...nodes: Node[]): Tree =>
    ({ comments: nodes, info: { url: 'https://example.com/post', count: 1 } }) as Tree;

  function started() {
    const s = setup();
    s.dispatch(setComments([node('c1')]));
    /** queues an answer for the next request and hands back its release */
    const nextResponse = () => {
      const response = deferred<Tree>();
      s.request.returnOnce(response.promise);
      return response;
    };
    return { ...s, nextResponse };
  }

  it('takes the response when nothing changed while it was on its way', async () => {
    const { dispatch, request, loading, comments } = started();
    request.resolveOnce(tree(node('c1', { vote: 1, score: 1 })));

    await dispatch(loading.reloadComments());

    assert.equal(request.calls.length, 1);
    assert.equal(comments().allComments.c1.vote, 1);
  });

  const changes = [
    {
      change: 'posted a comment',
      make: (dispatch: (a: unknown) => unknown) =>
        dispatch({ type: COMMENTS_APPEND, pid: null, comment: comment('c2') }),
      current: tree(node('c2'), node('c1')),
      kept: (c: ReturnType<ReturnType<typeof setup>['comments']>) => assert.deepEqual(c.topComments, ['c2', 'c1']),
    },
    {
      change: 'edited a comment',
      make: (dispatch: (a: unknown) => unknown) =>
        dispatch({ type: COMMENTS_EDIT, comment: comment('c1', { text: '<p>edited</p>' }) }),
      current: tree(node('c1', { text: '<p>edited</p>' })),
      kept: (c: ReturnType<ReturnType<typeof setup>['comments']>) =>
        assert.equal(c.allComments.c1.text, '<p>edited</p>'),
    },
    {
      change: 'voted',
      make: (dispatch: (a: unknown) => unknown) =>
        dispatch({ type: COMMENT_PATCH, patch: { id: 'c1', score: 1, vote: 1 } }),
      current: tree(node('c1', { vote: 1, score: 1 })),
      kept: (c: ReturnType<ReturnType<typeof setup>['comments']>) => assert.equal(c.allComments.c1.vote, 1),
    },
  ];
  for (const c of changes) {
    it(`leaves out the response and requests again when the reader ${c.change} meanwhile`, async () => {
      const { dispatch, request, loading, nextResponse, comments } = started();
      const older = nextResponse();
      const newer = nextResponse();

      const reload = dispatch(loading.reloadComments());
      c.make(dispatch);
      // how the server had the thread before the reader's change
      older.resolve(tree(node('c1')));

      await until(() => request.calls.length === 2, 'the reload sent again');
      // the older response has arrived by now, and the reader's change is still in the store
      c.kept(comments());

      newer.resolve(c.current);
      await reload;

      c.kept(comments());
      assert.equal(request.calls.length, 2);
    });
  }

  it('requests again with the sort chosen meanwhile', async () => {
    const { dispatch, request, loading, nextResponse } = started();
    const older = nextResponse();
    const newer = nextResponse();

    const reload = dispatch(loading.reloadComments());
    dispatch({ type: COMMENTS_SET_SORT, payload: '+controversy' });
    dispatch({ type: COMMENT_PATCH, patch: { id: 'c1', score: 1, vote: 1 } });
    older.resolve(tree(node('c1')));
    await until(() => request.calls.length === 2, 'the reload sent again');
    newer.resolve(tree(node('c1', { vote: 1, score: 1 })));
    await reload;

    assert.deepEqual(request.last(), ['+controversy', { limit: 100 }]);
  });

  it('marks the comments of a user hidden meanwhile and keeps them', async () => {
    const { dispatch, request, loading, nextResponse, comments, hide } = started();
    const older = nextResponse();
    const newer = nextResponse();

    const reload = dispatch(loading.reloadComments());
    hide(author);
    older.resolve(tree(node('c1')));
    await until(() => request.calls.length === 2, 'the reload sent again');
    newer.resolve(tree(node('c1')));
    await reload;

    assert.deepEqual(comments().topComments, ['c1']);
    assert.equal(comments().allComments.c1.hidden, true);
  });

  it('does not put the order of an earlier sort change back', async () => {
    const { request, nextResponse, sortBy } = started();
    const first = nextResponse();
    const second = nextResponse();
    const third = nextResponse();

    const earlier = sortBy('+controversy');
    const later = sortBy('-score');
    second.resolve(tree(node('c1', { score: 2 })));
    await later;
    // the answer to the earlier choice comes last and is in an order the reader has left
    first.resolve(tree(node('c1', { score: 1 })));
    await until(() => request.calls.length === 3, 'the earlier sort sent again');
    third.resolve(tree(node('c1', { score: 2 })));
    await earlier;

    assert.deepEqual(request.calls, [
      ['+controversy', { limit: 100 }],
      ['-score', { limit: 100 }],
      ['-score', { limit: 100 }],
    ]);
  });

  it('does not let an older load overwrite a newer one', async () => {
    const { dispatch, request, loading, nextResponse, comments } = started();
    const first = nextResponse();
    const second = nextResponse();
    const third = nextResponse();

    const olderLoad = dispatch(loading.reloadComments());
    const newerLoad = dispatch(loading.reloadComments());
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
    page: { count_left?: number; last_comment?: string; count?: number } = {},
    pinned?: Comment[]
  ) => ({ comments: nodes, info: { url: 'https://example.com/post', count: 0, ...page }, pinned }) as Tree;
  const offsets = (calls: Array<[Sorting, Params]>) => calls.filter(([, p]) => p?.offsetId);

  it('asks for a page and keeps where it ends', async () => {
    const { dispatch, request, loading, comments } = setup();
    request.resolveOnce(
      tree([{ ...node('c1'), replies: [node('r1')] }, node('c2')], { count_left: 5, last_comment: 'c2' })
    );

    await dispatch(loading.fetchComments());

    assert.deepEqual(request.calls, [['-active', { limit: 100 }]]);
    assert.deepEqual(comments().page, { countLeft: 5, lastComment: 'c2', loaded: 3, undeleted: 3 });
  });

  it('appends the next page after the last loaded thread, leaving out the threads already loaded', async () => {
    const { dispatch, request, loading, comments } = setup();
    request.resolveOnce(tree([node('c1'), node('c2')], { count_left: 2, last_comment: 'c2' }));
    await dispatch(loading.fetchComments());
    // the order moved between the requests, and c2 came again
    request.resolveOnce(
      tree([node('c2'), { ...node('c3'), replies: [node('r3')] }], { count_left: 0, last_comment: 'c3' })
    );

    await dispatch(loading.loadMoreComments());

    assert.deepEqual(request.last(), ['-active', { limit: 100, offsetId: 'c2' }]);
    assert.deepEqual(comments().topComments, ['c1', 'c2', 'c3']);
    assert.deepEqual(comments().childComments.c3, ['r3']);
    assert.equal(comments().allComments.r3.id, 'r3');
    // the repeated c2 is not counted twice
    assert.deepEqual(comments().page, { countLeft: 0, lastComment: 'c3', loaded: 4, undeleted: 4 });
  });

  it('requests the loaded part again with a page more when a page brings only loaded threads', async () => {
    const { dispatch, request, loading, comments } = setup();
    request.resolveOnce(tree([node('c1'), node('c2')], { count_left: 1, last_comment: 'c2' }));
    await dispatch(loading.fetchComments());
    // c2 was deleted since, so the server started again from the top
    request.resolveOnce(tree([node('c1')], { count_left: 1, last_comment: 'c1' }));
    request.resolveOnce(tree([node('c1'), node('c3')], { count_left: 0, last_comment: 'c3' }));

    await dispatch(loading.loadMoreComments());

    assert.deepEqual(request.last(), ['-active', { limit: 102 }]);
    assert.deepEqual(comments().topComments, ['c1', 'c3']);
    assert.equal(comments().page.countLeft, 0);
  });

  it('drops a page that a request of the thread from its start overtook', async () => {
    const { dispatch, request, loading, comments, sortBy } = setup();
    request.resolveOnce(tree([node('c1')], { count_left: 1, last_comment: 'c1' }));
    await dispatch(loading.fetchComments());
    const page = deferred<Tree>();
    request.returnOnce(page.promise);
    request.resolveOnce(tree([node('c9')], { count_left: 1, last_comment: 'c9' }));

    const more = dispatch(loading.loadMoreComments());
    await until(() => request.calls.length === 2, 'the page asked for');
    await sortBy('+time');
    page.resolve(tree([node('c2')], { count_left: 0, last_comment: 'c2' }));
    await more;

    assert.deepEqual(comments().topComments, ['c9']);
    assert.deepEqual(comments().page, { countLeft: 1, lastComment: 'c9', loaded: 1, undeleted: 1 });
  });

  it('reloads as many comments as are loaded', async () => {
    const { dispatch, request, loading } = setup();
    // the loaded part comes back whole, up to c7 where it ended
    request.resolveAlways(tree([node('c1'), node('c7')], { count_left: 4, last_comment: 'c7' }));
    const deepInTheThread = () =>
      dispatch({ type: COMMENTS_PAGE_SET, page: { countLeft: 4, lastComment: 'c7', loaded: 250, undeleted: 250 } });

    deepInTheThread();
    await dispatch(loading.reloadComments());
    deepInTheThread();
    await dispatch(loading.fetchComments({ keepLoaded: true }));
    deepInTheThread();
    // the first page of a new order, or of a thread opened again
    await dispatch(loading.fetchComments());

    assert.deepEqual(request.calls, [
      ['-active', { limit: 250 }],
      ['-active', { limit: 250 }],
      ['-active', { limit: 100 }],
    ]);
  });

  it('brings back the thread that ended the loaded part when comments added since push it out of a reload', async () => {
    const { dispatch, request, loading, comments } = setup();
    request.resolveOnce(tree([node('c1'), node('c2')], { count_left: 1, last_comment: 'c2' }));
    await dispatch(loading.fetchComments());
    // a reply to c1 takes the room c2 had, and the server stops before c2
    request.resolveOnce(tree([{ ...node('c1'), replies: [node('r1')] }], { count_left: 2, last_comment: 'c1' }));
    request.resolveOnce(tree([node('c2')], { count_left: 1, last_comment: 'c2' }));

    await dispatch(loading.reloadComments());

    assert.deepEqual(request.last(), ['-active', { limit: 100, offsetId: 'c1' }]);
    assert.deepEqual(comments().topComments, ['c1', 'c2']);
    assert.equal(comments().page.countLeft, 1);
  });

  it('leaves the rest of the thread to Show more when a reload does not find a thread deleted since', async () => {
    const { dispatch, request, loading, comments } = setup();
    request.resolveOnce(tree([node('c1'), node('c2')], { count_left: 50, last_comment: 'c2' }));
    await dispatch(loading.fetchComments());
    // c2 is deleted with no replies, so no answer has it, and every page leaves more to load
    request.resolveOnce(tree([node('c1'), node('c3')], { count_left: 49, last_comment: 'c3' }));
    request.resolveOnce(tree([node('c4')], { count_left: 48, last_comment: 'c4' }));
    request.resolveOnce(tree([node('c5')], { count_left: 47, last_comment: 'c5' }));
    request.resolveAlways(tree([node('c6')], { count_left: 46, last_comment: 'c6' }));

    await dispatch(loading.reloadComments());

    // the first page, the reload and two pages after it
    assert.equal(request.calls.length, 4);
    assert.deepEqual(comments().topComments, ['c1', 'c3', 'c4', 'c5']);
    assert.equal(comments().page.countLeft, 47);
  });

  it('brings back a thread that moved behind the unloaded ones on a reload', async () => {
    const { dispatch, request, loading, comments } = setup();
    request.resolveOnce(tree([node('a'), node('b')], { count_left: 2, last_comment: 'b' }));
    await dispatch(loading.fetchComments());
    // a reply moved b ahead, and with it b fills the reload, so a is left out though b, the last loaded thread, is back
    request.resolveOnce(tree([{ ...node('b'), replies: [node('rb')] }], { count_left: 3, last_comment: 'b' }));
    request.resolveOnce(tree([node('a')], { count_left: 2, last_comment: 'a' }));

    await dispatch(loading.reloadComments());

    assert.deepEqual(request.last(), ['-active', { limit: 100, offsetId: 'b' }]);
    assert.deepEqual(comments().topComments, ['b', 'a']);
  });

  it('leaves the pages of a new sort to the reader when a reload answers after the sort changed', async () => {
    const { dispatch, request, loading, comments, sortBy } = setup();
    request.resolveOnce(tree([node('a'), node('b')], { count_left: 2, last_comment: 'b' }));
    await dispatch(loading.fetchComments());
    const reloaded = deferred<Tree>();
    const sorted = deferred<Tree>();
    request.returnOnce(reloaded.promise);
    request.returnOnce(sorted.promise);
    request.resolveAlways(tree([node('z')], { count_left: 0, last_comment: 'z' }));

    const reload = dispatch(loading.reloadComments());
    const sort = sortBy('+time');
    await until(() => request.calls.length === 3, 'the reload and the sort both asked');
    // the reload comes back short of b, but the thread is now asked for in another order
    reloaded.resolve(tree([node('a')], { count_left: 3, last_comment: 'a' }));
    await reload;
    sorted.resolve(tree([node('x')], { count_left: 3, last_comment: 'x' }));
    await sort;

    // the sort's own request is sent again, since the reload changed the comments while it was on its way,
    // but no page of the new order follows the old cursor
    assert.deepEqual(offsets(request.calls), []);
    assert.deepEqual(comments().topComments, ['z']);
  });

  it('asks again from where a reload ended when it lands while a page is on its way', async () => {
    const { dispatch, request, loading, comments } = setup();
    request.resolveOnce(tree([node('a'), node('b')], { count_left: 3, last_comment: 'b' }));
    await dispatch(loading.fetchComments());
    const reloaded = deferred<Tree>();
    const page = deferred<Tree>();
    request.returnOnce(reloaded.promise);
    request.returnOnce(page.promise);
    request.resolveOnce(tree([node('b')], { count_left: 3, last_comment: 'b' }));
    request.resolveAlways(tree([node('zz')], { count_left: 0 }));

    const reload = dispatch(loading.reloadComments());
    const click = dispatch(loading.loadMoreComments());
    await until(() => request.calls.length === 3, 'the reload and the page both asked');
    // a reply to a took the room b had
    reloaded.resolve(tree([{ ...node('a'), replies: [node('ra')] }], { count_left: 4, last_comment: 'a' }));
    await until(() => comments().topComments.join() === 'a', 'the reload in the store');
    // the page the click asked for starts after b, which the reload no longer holds
    page.resolve(tree([node('c')], { count_left: 2, last_comment: 'c' }));
    await Promise.all([reload, click]);

    // the click's own page brought b back, so the reload asks for nothing more
    assert.equal(request.calls.length, 4);
    assert.deepEqual(request.last(), ['-active', { limit: 100, offsetId: 'a' }]);
    assert.deepEqual(comments().topComments, ['a', 'b']);
  });

  it('brings back on a reload the threads of a page that came while the reload was on its way', async () => {
    const { dispatch, request, loading, comments } = setup();
    request.resolveOnce(tree([node('a'), node('b')], { count_left: 3, last_comment: 'b' }));
    await dispatch(loading.fetchComments());
    const reloaded = deferred<Tree>();
    request.returnOnce(reloaded.promise);
    request.resolveOnce(tree([node('c')], { count_left: 2, last_comment: 'c' }));
    // the reload is sent again for the grown part, and a reply to a leaves c out of it
    request.resolveOnce(
      tree([{ ...node('a'), replies: [node('ra')] }, node('b')], { count_left: 3, last_comment: 'b' })
    );
    request.resolveOnce(tree([node('c')], { count_left: 2, last_comment: 'c' }));

    const reload = dispatch(loading.reloadComments());
    await dispatch(loading.loadMoreComments());
    reloaded.resolve(tree([node('a'), node('b')], { count_left: 3, last_comment: 'b' }));
    await reload;

    assert.deepEqual(request.last(), ['-active', { limit: 100, offsetId: 'b' }]);
    assert.deepEqual(comments().topComments, ['a', 'b', 'c']);
  });

  it('keeps the thread of a user hidden since on a reload, and looks for nothing', async () => {
    const { dispatch, request, loading, comments, hide } = setup();
    const troll = { ...author, id: 'troll' };
    request.resolveOnce(tree([node('a', { user: troll }), node('b')], { count_left: 5, last_comment: 'b' }));
    await dispatch(loading.fetchComments());
    hide(troll);
    request.resolveAlways(tree([node('a', { user: troll }), node('b')], { count_left: 5, last_comment: 'b' }));

    await dispatch(loading.reloadComments());

    assert.equal(request.calls.length, 2);
    assert.deepEqual(comments().topComments, ['a', 'b']);
    assert.equal(comments().allComments.a.hidden, true);
    assert.equal(comments().allComments.b.hidden, undefined);
  });

  it('looks for the thread of a hidden user that a reload left out, as for any thread on screen', async () => {
    const { dispatch, request, loading, comments, hide } = setup();
    const troll = { ...author, id: 'troll' };
    request.resolveOnce(tree([node('a', { user: troll }), node('b')], { count_left: 5, last_comment: 'b' }));
    await dispatch(loading.fetchComments());
    hide(troll);
    // the reload ends before the hidden user's thread, which the next page then brings
    request.resolveOnce(tree([node('b')], { count_left: 6, last_comment: 'b' }));
    request.resolveOnce(tree([node('a', { user: troll })], { count_left: 5, last_comment: 'a' }));

    await dispatch(loading.reloadComments());

    assert.equal(request.calls.length, 3);
    assert.deepEqual(request.last(), ['-active', { limit: 100, offsetId: 'b' }]);
    assert.deepEqual(comments().topComments, ['b', 'a']);
    assert.equal(comments().allComments.a.hidden, true);
  });

  it('keeps a thread hidden while the reload was on its way, and looks for nothing', async () => {
    const { dispatch, request, loading, comments, hide } = setup();
    const troll = { ...author, id: 'troll' };
    const page = tree([node('a', { user: troll }), node('b')], { count_left: 5, last_comment: 'b' });
    request.resolveOnce(page);
    await dispatch(loading.fetchComments());
    const reloaded = deferred<Tree>();
    request.returnOnce(reloaded.promise);
    request.resolveAlways(page);

    const reload = dispatch(loading.reloadComments());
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
    const { dispatch, request, loading, comments } = setup();
    request.resolveOnce(tree([node('a'), node('b')], { count_left: 2, last_comment: 'b' }));
    await dispatch(loading.fetchComments());
    const older = deferred<Tree>();
    const newer = deferred<Tree>();
    request.returnOnce(older.promise);
    request.returnOnce(newer.promise);
    // a reply to a fills the reload, and b is left out
    const short = tree([{ ...node('a'), replies: [node('ra')] }], { count_left: 3, last_comment: 'a' });
    request.resolveOnce(short);
    request.resolveOnce(tree([node('b')], { count_left: 2, last_comment: 'b' }));

    const first = dispatch(loading.reloadComments());
    const second = dispatch(loading.reloadComments());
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
    const { dispatch, request, loading } = setup();
    dispatch({ type: COMMENTS_PAGE_SET, page: { countLeft: 0, lastComment: 'c7', loaded: 250, undeleted: 250 } });
    request.resolveAlways(tree([node('c1')]));

    await dispatch(loading.reloadComments());

    assert.deepEqual(request.last(), ['-active', { limit: 0 }]);
  });

  it('requests a reload with the loaded part as it is when the request goes out again', async () => {
    const { dispatch, request, loading, comments } = setup();
    request.resolveOnce(tree([node('c1'), node('c2')], { count_left: 2, last_comment: 'c2' }));
    await dispatch(loading.fetchComments());
    const reloaded = deferred<Tree>();
    request.returnOnce(reloaded.promise);
    request.resolveOnce(tree([node('c3')], { count_left: 0, last_comment: 'c3' }));
    request.resolveOnce(tree([node('c1'), node('c2'), node('c3')], { last_comment: 'c3' }));

    const reload = dispatch(loading.reloadComments());
    // a page arrives while the reload is on its way, so the reload is sent again
    await dispatch(loading.loadMoreComments());
    reloaded.resolve(tree([node('c1'), node('c2')], { count_left: 2, last_comment: 'c2' }));
    await reload;

    // the whole thread is loaded by the time the reload is sent again, so it asks for all of it
    assert.deepEqual(request.last(), ['-active', { limit: 0 }]);
    assert.deepEqual(comments().topComments, ['c1', 'c2', 'c3']);
  });

  it('requests the thread again whole when a thread moved ahead of the loaded ones while they were paged through', async () => {
    const { dispatch, request, loading, comments } = setup();
    request.resolveOnce(tree([node('c1'), node('c2')], { count_left: 2, last_comment: 'c2', count: 4 }));
    await dispatch(loading.fetchComments());
    // a reply moved c3 ahead of c2, so the last page holds c4 alone
    request.resolveOnce(tree([node('c4')], { count_left: 0, last_comment: 'c4', count: 5 }));
    request.resolveOnce(
      tree([{ ...node('c3'), replies: [node('r3')] }, node('c1'), node('c2'), node('c4')], { count: 5 })
    );

    await dispatch(loading.loadMoreComments());

    assert.deepEqual(request.last(), ['-active', { limit: 0 }]);
    assert.deepEqual(comments().topComments, ['c3', 'c1', 'c2', 'c4']);
  });

  it('adds a page that holds only threads of hidden users, each comment marked', async () => {
    const { dispatch, request, loading, comments, hide } = setup();
    hide(author);
    const other = { ...author, id: 'other' };
    request.resolveOnce(tree([node('c1', { user: other })], { count_left: 3, last_comment: 'c1' }));
    await dispatch(loading.fetchComments());
    request.resolveOnce(tree([node('c2'), node('c3')], { count_left: 1, last_comment: 'c3' }));

    await dispatch(loading.loadMoreComments());

    assert.equal(request.calls.length, 2);
    assert.deepEqual(comments().topComments, ['c1', 'c2', 'c3']);
    assert.deepEqual(
      ['c1', 'c2', 'c3'].map((id) => comments().allComments[id].hidden === true),
      [false, true, true]
    );
    assert.equal(comments().page.countLeft, 1);
  });

  it('runs one load after another, so two never ask for the same page', async () => {
    const { dispatch, request, loading, comments } = setup();
    request.resolveOnce(tree([node('c1')], { count_left: 3, last_comment: 'c1' }));
    await dispatch(loading.fetchComments());
    const page = deferred<Tree>();
    request.returnOnce(page.promise);
    request.resolveOnce(tree([node('c3'), node('c4')], { last_comment: 'c4' }));

    const click = dispatch(loading.loadMoreComments());
    const link = dispatch(loading.loadMoreComments({ rest: true }));
    page.resolve(tree([node('c2')], { count_left: 2, last_comment: 'c2' }));
    await Promise.all([click, link]);

    assert.deepEqual(request.calls.slice(1), [
      ['-active', { limit: 100, offsetId: 'c1' }],
      ['-active', { limit: 0, offsetId: 'c2' }],
    ]);
    assert.deepEqual(comments().topComments, ['c1', 'c2', 'c3', 'c4']);
  });

  it('loads the whole rest of the thread when asked for it', async () => {
    const { dispatch, request, loading, comments } = setup();
    request.resolveOnce(tree([node('c1')], { count_left: 2, last_comment: 'c1' }));
    await dispatch(loading.fetchComments());
    request.resolveOnce(tree([node('c2'), node('c3')]));

    await dispatch(loading.loadMoreComments({ rest: true }));

    assert.deepEqual(request.last(), ['-active', { limit: 0, offsetId: 'c1' }]);
    assert.deepEqual(comments().topComments, ['c1', 'c2', 'c3']);
    assert.equal(comments().page.countLeft, 0);
  });

  it('requests nothing when the whole thread is loaded', async () => {
    const { dispatch, request, loading } = setup();
    request.resolveOnce(tree([node('c1')]));
    await dispatch(loading.fetchComments());

    await dispatch(loading.loadMoreComments());

    assert.equal(request.calls.length, 1);
  });

  it('shows the pins of later pages from the list the first page carries', async () => {
    const { dispatch, request, loading, comments } = setup();
    const pinned = comment('r8', { pid: 'c8', pin: true });
    request.resolveOnce(tree([node('c1')], { count_left: 3, last_comment: 'c1' }, [pinned]));

    await dispatch(loading.fetchComments());

    assert.deepEqual(comments().pinnedComments, ['r8']);
    assert.deepEqual(comments().allComments.r8, pinned);
    // the thread itself still holds only the first page
    assert.deepEqual(comments().topComments, ['c1']);
  });

  it('keeps the pins of a thread that came whole in the order of the thread', async () => {
    const { dispatch, request, loading, comments } = setup();
    const newer = node('c2', { pin: true });
    const older = node('c1', { pin: true });
    // newest first, while the server lists pins oldest first
    request.resolveOnce(tree([newer, older], {}, [older.comment, newer.comment]));

    await dispatch(loading.fetchComments());

    assert.deepEqual(comments().pinnedComments, ['c2', 'c1']);
  });

  it("marks the comments of hidden users on every page, and drops their pins from the server's list", async () => {
    const { dispatch, request, loading, comments, hide } = setup();
    hide(author);
    const other = { ...author, id: 'other' };
    request.resolveOnce(
      tree([node('c1', { user: other }), node('c2')], { count_left: 2, last_comment: 'c2' }, [
        comment('c9', { pin: true }),
      ])
    );
    await dispatch(loading.fetchComments());
    request.resolveOnce(
      tree([{ ...node('c3', { pin: true }), replies: [node('c5', { user: other })] }, node('c4', { user: other })], {
        count_left: 0,
      })
    );

    await dispatch(loading.loadMoreComments());

    assert.deepEqual(comments().topComments, ['c1', 'c2', 'c3', 'c4']);
    assert.deepEqual(comments().childComments.c3, ['c5']);
    assert.deepEqual(
      Object.values(comments().allComments)
        .filter((c) => c.hidden)
        .map((c) => c.id),
      ['c2', 'c3']
    );
    // c9, their pin in the server's list, is dropped as the list is taken. Their pin that comes in
    // a page, c3, is kept and marked like any comment of theirs, and the pinned block is what
    // leaves it out
    assert.deepEqual(comments().pinnedComments, ['c3']);
    assert.equal(comments().page.loaded, 5);
  });
});
