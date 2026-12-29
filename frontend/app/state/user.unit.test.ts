import assert from 'node:assert/strict';
import { beforeEach, describe, it } from 'node:test';

// first, so the modules after it find a browser to read as they load
import '../tests/browser-globals.ts';
import { addComment } from '../common/api.ts';
import { LS_EMAIL_KEY, LS_HIDDEN_USERS_KEY, LS_LAST_VISIT_KEY } from '../common/constants.ts';
import { type Comment, CommentMode, type User } from '../common/types.ts';
import { type RequestError, USER_MISMATCH } from '../utils/errorUtils.ts';
import { fetchComments, setCommentMode, updateComment } from './comments.ts';
import { setThread } from './comments-data.ts';
import { editOpened } from './open-edit.ts';
import { change, createState, setRedraw, state } from './state.ts';
import { isThreadCollapsed, setCollapse } from './thread.ts';
import { startVisit } from './visits.ts';
import {
  blockUser,
  fetchBlockedUsers,
  fetchHiddenUsers,
  fetchUser,
  followHiddenUsersAcrossFrames,
  followReaderAcrossFrames,
  followSessionEnd,
  hideUser,
  setVerifiedStatus,
  signin,
  signInsCompletedHere,
  signout,
  unblockUser,
  unhideUser,
} from './user.ts';

Object.assign(globalThis, { document: { cookie: '' } });

const person = (id: string) => ({ id, name: id }) as User;
const comment = (id: string, user: User) => ({ id, user, score: 0 }) as Comment;

/** the requests sent, as the method, the path and what is asked of it */
const sent: string[] = [];
/** what the server answers each path with, or will answer; a number is the status of a refusal */
let answers: Record<string, unknown> = {};

globalThis.fetch = (async (address: string, init: RequestInit) => {
  const { pathname, searchParams } = new URL(address);
  const path = pathname.replace('/api/v1', '');
  const asked = searchParams.get('block') ?? searchParams.get('verified') ?? '';
  sent.push(`${init.method?.toUpperCase()} ${path} ${asked}`.trim());
  const answer = path in answers ? await answers[path] : {};
  const status = typeof answer === 'number' ? answer : 200;
  const headers = { 'Content-Type': 'application/json' };
  if (answer instanceof Response) {
    return answer.clone();
  }
  return new Response(JSON.stringify(status === 200 ? answer : { code: 0 }), { status, headers });
}) as unknown as typeof fetch;

/** the notices this frame posted to the others, and what takes one of theirs */
const posted: string[] = [];
let listener: (event: MessageEvent) => void;
Object.assign(globalThis, {
  BroadcastChannel: class {
    postMessage(notice: string) {
      posted.push(notice);
    }
    set onmessage(fn: typeof listener) {
      listener = fn;
    }
  },
});

/** the comment whose edit form is on the page, drawn from the state as the widget draws it */
let drawn: { id: string; gone: () => void } | undefined;
const unfolded = (id: string): boolean => {
  const { allComments, topComments } = state.comments;
  const parent = Object.keys(state.comments.childComments).find((key) =>
    state.comments.childComments[key].includes(id)
  );
  return parent ? !isThreadCollapsed(state, allComments[parent]) && unfolded(parent) : topComments.includes(id);
};
setRedraw(() => {
  const { activeComment: form, isFetching } = state.comments;
  const id = form?.state === CommentMode.Edit && !isFetching && unfolded(form.id) ? form.id : undefined;
  if (id !== drawn?.id) {
    drawn?.gone();
    drawn = id ? { id, gone: editOpened(id) } : undefined;
  }
});

/** the loaded comments with this set, on the comment or on its author */
const loaded = (has: (c: Comment) => unknown) => Object.values(state.comments.allComments).filter(has).map((c) => c.id);
const settled = () => new Promise((resolve) => setImmediate(resolve));

beforeEach(() => {
  localStorage.removeItem(LS_HIDDEN_USERS_KEY);
  sent.length = 0;
  answers = { '/find': { comments: [{ comment: comment('new', person('other')) }], info: { url: '', count: 1 } } };
  change((s) => {
    const fresh = createState();
    // in place, as the loading keeps hold of the comments
    Object.assign(s, fresh, { comments: Object.assign(s.comments, fresh.comments) });
    setThread(s.comments, [{
      comment: comment('c1', person('troll')),
      replies: [{ comment: comment('c2', person('other')) }, { comment: comment('c3', person('troll')) }],
    }]);
  });
});

describe('the reader', () => {
  beforeEach(() =>
    change((s) => {
      s.comments.activeComment = { id: 'c1', state: CommentMode.Reply };
      s.subscriptionOffer = 'c1';
    })
  );

  it('is shown after a sign-in here, with the comments loaded for them and the open form kept', async () => {
    const before = signInsCompletedHere();
    await signin(person('reader'));
    assert.equal(state.user?.id, 'reader');
    assert.equal(signInsCompletedHere(), before + 1);
    assert.deepEqual(state.comments.activeComment, { id: 'c1', state: CommentMode.Reply });
    assert.equal(state.subscriptionOffer, null, 'the offer was made to another reader');

    await settled();
    assert.deepEqual(state.comments.topComments, ['new']);
  });

  it('is nobody after a sign-out, which closes the form and forgets the address', async () => {
    await signin(person('reader'));
    localStorage.setItem(LS_EMAIL_KEY, 'reader@example.com');
    sent.length = 0;

    await signout();
    assert.equal(sent[0], 'GET /auth/logout');
    assert.equal(state.user, null);
    assert.equal(state.comments.activeComment, null);
    assert.equal(localStorage.getItem(LS_EMAIL_KEY), '');
  });

  it('is nobody once the server refuses the session, with the open form kept', async () => {
    followReaderAcrossFrames();
    followSessionEnd();
    await signin(person('reader'));
    posted.length = 0;
    answers['/comment'] = 403;
    await assert.rejects(addComment({ title: '', text: 'draft' }));
    assert.equal(state.user?.id, 'reader', 'a request refused to a live session');

    answers['/comment'] = 401;
    await assert.rejects(addComment({ title: '', text: 'draft' }));
    assert.equal(state.user, null);
    assert.deepEqual(state.comments.activeComment, { id: 'c1', state: CommentMode.Reply });
    assert.deepEqual(posted, ['expired']);
  });

  it('is looked up again when the server refuses a request for another one', async () => {
    const serve = (user?: User) =>
      Object.assign(answers, { '/auth/status': { status: user ? 'logged in' : 'not logged in' }, '/user': user });
    const refused = () =>
      assert.rejects(addComment({ title: '', text: 'draft' }), (e: RequestError) => e.code === USER_MISMATCH);
    const form = { id: 'c1', state: CommentMode.Reply };
    followSessionEnd();
    await signin(person('reader'));
    answers['/comment'] = new Response(JSON.stringify({ code: USER_MISMATCH }), {
      status: 403,
      headers: { 'Content-Type': 'application/json' },
    });

    serve(person('other'));
    await refused();
    assert.equal(state.user?.id, 'other', 'the request rejects once the reader is known');
    assert.deepEqual(state.comments.activeComment, form);

    serve();
    await refused();
    assert.equal(state.user, null);
    assert.deepEqual(state.comments.activeComment, form);
  });

  it('tells the other frames when a load finds the session ended', async () => {
    const load = async (cookie: string, status: unknown, cookieAfterConfig = cookie) => {
      posted.length = 0;
      document.cookie = cookie;
      followSessionEnd();
      document.cookie = cookieAfterConfig;
      answers['/auth/status'] = status;
      await fetchUser();
      return posted;
    };
    const ended = { status: 'not logged in' };
    followReaderAcrossFrames();
    assert.deepEqual(await load('XSRF-TOKEN=id', ended), ['expired']);
    assert.deepEqual(await load('XSRF-TOKEN=id', ended, ''), ['expired'], 'ended by the first request');
    assert.deepEqual(await load('', ended), [], 'a guest');
    assert.deepEqual(await load('XSRF-TOKEN=id', 500), [], 'an answer that says nothing of the session');
    const live = { status: 'logged in' };
    assert.deepEqual(await load('XSRF-TOKEN=id', live), [], 'a live session');
    const site = 'a cookie of the site by that name';
    assert.deepEqual(
      await load('XSRF-TOKEN=a; XSRF-TOKEN=id', live, 'XSRF-TOKEN=b; XSRF-TOKEN=id'),
      [],
      `${site} changes`,
    );
    assert.deepEqual(await load('XSRF-TOKEN=id', live, 'XSRF-TOKEN=b; XSRF-TOKEN=id'), [], `${site} is new`);
    assert.deepEqual(await load('XSRF-TOKEN=a; XSRF-TOKEN=id', live, 'XSRF-TOKEN=b'), ['expired'], `${site} is left`);
    document.cookie = '';
  });

  it('keeps an open edit for its author when the session ends in another frame', async () => {
    const [author, form] = [person('troll'), { id: 'c1', state: CommentMode.Edit }];
    const receive = async (data: string, user?: User) => {
      Object.assign(answers, { '/auth/status': { status: user ? 'logged in' : 'not logged in' }, '/user': user });
      listener({ data } as MessageEvent);
      await settled();
      return state.user?.id;
    };
    const open = async (mode: CommentMode) => {
      await signin(author);
      await settled();
      setCommentMode({ ...form, state: mode });
      sent.length = 0;
    };
    const nodes = [{ comment: comment('c1', author) }, { comment: comment('c2', person('other')) }];
    answers['/find'] = { comments: nodes, info: { url: '', count: 2 } };
    followReaderAcrossFrames();

    await open(CommentMode.Edit);
    assert.equal(await receive('expired'), undefined);
    hideUser(person('other'));
    assert.deepEqual(state.comments.activeComment, form);
    assert.equal(await receive('signin', author), 'troll');
    assert.deepEqual(state.comments.activeComment, form);
    assert.equal(await receive('signout'), undefined);
    assert.equal(state.comments.activeComment, null, 'the form after a sign-out');

    await open(CommentMode.Edit);
    assert.equal(await receive('expired', author), 'troll');
    assert.deepEqual(state.comments.activeComment, form);

    await open(CommentMode.Reply);
    const received = receive('expired', author);
    assert.equal(state.user, null, 'nobody is shown until the answer');
    assert.equal(await received, 'troll');
    assert.deepEqual(state.comments.activeComment, { ...form, state: CommentMode.Reply });

    await open(CommentMode.Reply);
    assert.equal(await receive('expired', person('other')), 'other');
    assert.equal(state.comments.activeComment, null, "another reader's session");

    await open(CommentMode.Edit);
    assert.equal(await receive('expired', person('other')), undefined, "another reader's session under an edit");
    assert.deepEqual(state.comments.activeComment, form);
    assert.equal(await receive('signin', author), 'troll');
    assert.deepEqual(state.comments.activeComment, form);

    await open(CommentMode.Edit);
    assert.equal(await receive('signin', person('other')), undefined, 'a sign-in of another reader elsewhere');
    assert.deepEqual(state.comments.activeComment, form);
  });

  it('gets the comments loaded again after a guest had them, once an open edit is closed', async () => {
    const [author, form] = [person('troll'), { id: 'c1', state: CommentMode.Edit }];
    const loads = () => sent.filter((request) => request === 'GET /find').length;
    const notice = async (data: string) => {
      listener({ data } as MessageEvent);
      await settled();
    };
    answers['/find'] = { comments: [{ comment: comment('c1', author) }], info: { url: '', count: 1 } };
    Object.assign(answers, { '/auth/status': { status: 'logged in' }, '/user': author });
    followReaderAcrossFrames();
    followSessionEnd();
    await signin(author);
    await settled();

    const back = {
      'a sign-in here': () => signin(author),
      'a sign-in elsewhere': () => notice('signin'),
      'the same reader found again': () => notice('expired'),
    };
    for (const [how, signInAgain] of Object.entries(back)) {
      for (const mode of [CommentMode.None, CommentMode.Reply]) {
        await fetchComments();
        setCommentMode(form);
        answers['/comment/c1'] = 401;
        await assert.rejects(updateComment('c1', 'edited'));
        sent.length = 0;
        await signInAgain();
        await settled();
        assert.equal(state.user?.id, 'troll', how);
        assert.deepEqual(state.comments.activeComment, form, how);
        assert.equal(loads(), 0, `${how}, while the edit is open`);
        setCommentMode({ id: 'c1', state: mode });
        await settled();
        assert.equal(loads(), 1, `${how}, after the edit`);
      }
    }

    await notice('signin');
    assert.equal(loads(), 2, 'with no edit open, for a reader who was shown all along');
  });

  it('keeps an open edit through a sign-in that ends with another account', async () => {
    const [author, other, form] = [person('troll'), person('other'), { id: 'c1', state: CommentMode.Edit }];
    const shown = () => state.user?.id;
    const close = async () => {
      setCommentMode({ id: 'c1', state: CommentMode.None });
      await settled();
    };
    answers['/find'] = { comments: [{ comment: comment('c1', author) }], info: { url: '', count: 1 } };
    followReaderAcrossFrames();
    Object.assign(answers, { '/auth/status': { status: 'logged in' }, '/user': other });
    const signedIn = signInsCompletedHere();

    for (const made of [true, false]) {
      change((s) => {
        s.user = null;
      });
      setCommentMode(form);
      posted.length = 0;
      await assert.rejects(signin(other, made), { code: USER_MISMATCH });
      assert.equal(shown(), undefined);
      assert.deepEqual(state.comments.activeComment, form);
      assert.equal(signInsCompletedHere(), signedIn);
      assert.deepEqual(posted, made ? ['signin'] : [], 'the other frames are told of a sign-in made here');
      listener({ data: 'signin' } as MessageEvent);
      await settled();
      assert.equal(shown(), undefined, 'the edit is still open');
      assert.equal(posted.length, made ? 1 : 0, 'a notice is not passed on');

      await close();
      assert.equal(shown(), 'other', 'once the edit is closed');
      assert.deepEqual(posted, ['signin']);
    }

    change((s) => {
      s.user = null;
    });
    setCommentMode(form);
    posted.length = 0;
    await assert.rejects(signin(person('first')));
    await assert.rejects(signin(other, false));
    await close();
    assert.equal(shown(), 'other');
    assert.deepEqual(posted, ['signin', 'signin'], 'the other frames were told of the first account only');

    change((s) => {
      s.user = null;
    });
    setCommentMode(form);
    await assert.rejects(signin(other));
    await signin(author);
    assert.equal(shown(), 'troll');
    assert.deepEqual(state.comments.activeComment, form);
    sent.length = 0;
    await close();
    assert.ok(!sent.includes('GET /auth/status'), 'nobody was kept back from the author');
  });

  it('is not kept back by an edit whose form is off the page', async () => {
    const [author, other] = [person('troll'), person('other')];
    const edit = (id: string) => {
      change((s) => {
        s.user = author;
        setThread(s.comments, [{
          comment: comment('c1', author),
          replies: [{ comment: comment('c2', other), replies: [{ comment: comment('c3', author) }] }],
        }]);
      });
      ['c1', 'c2'].forEach((parent) => setCollapse(parent, false));
      setCommentMode({ id, state: CommentMode.Edit });
    };
    Object.assign(answers, { '/auth/status': { status: 'logged in' }, '/user': other });

    edit('c3');
    setCollapse('c1', true);
    await signin(other);
    assert.equal(state.user?.id, 'other', 'folded away before the sign-in');

    edit('c3');
    await assert.rejects(signin(other));
    setCollapse('c1', true);
    await settled();
    assert.equal(state.user?.id, 'other', 'folded away after it');

    edit('c3');
    await assert.rejects(signin(other));
    await fetchComments();
    await settled();
    assert.equal(state.user?.id, 'other', 'gone from the thread after a load');

    edit('c1');
    setCollapse('c1', true);
    await assert.rejects(signin(other), 'the folded comment keeps its own form');
    setCollapse('c1', false);
  });

  it('changes even when the comments cannot be loaded again', async (t) => {
    const said = t.mock.method(console, 'error', () => {});
    answers['/find'] = 500;
    await signin(person('reader'));
    await settled();
    assert.equal(state.user?.id, 'reader');
    assert.deepEqual(state.comments.topComments, ['c1']);
    assert.equal(said.mock.callCount(), 1);
  });

  it('is the one the server knows as the widget starts, or nobody', async () => {
    Object.assign(answers, { '/auth/status': { status: 'logged in' }, '/user': person('reader') });
    assert.equal((await fetchUser())?.id, 'reader');
    assert.equal(state.user?.id, 'reader');
    answers['/auth/status'] = { status: 'not logged in' };
    assert.equal(await fetchUser(), null);
    assert.equal(state.user, null);
  });
});

describe('what an administrator does with a user', () => {
  it('lists the blocked users the server has, which the loaded comments then say too', async () => {
    answers['/admin/blocked'] = [{ id: 'troll', name: 'troll', time: '' }];
    assert.deepEqual((await fetchBlockedUsers()).map((u) => u.id), ['troll']);
    assert.deepEqual(loaded((c) => c.user.block), ['c1', 'c3']);
    // the server's answer when nobody is blocked
    answers['/admin/blocked'] = null;
    assert.deepEqual(await fetchBlockedUsers(), []);
    assert.deepEqual(loaded((c) => c.user.block), []);
  });

  it('takes no list from before a block or an unblock, whichever is asked for and answered first', async () => {
    const later = () => {
      let arrive!: (answer: unknown) => void;
      const answer = new Promise((resolve) => arrive = resolve);
      return { answer, arrive };
    };
    const troll = [{ id: 'troll', name: 'troll', time: '' }];
    const changes = [
      { name: 'a block', send: () => blockUser('troll', '1440m'), before: [], after: troll },
      { name: 'an unblock', send: () => unblockUser('troll'), before: troll, after: [] },
    ];
    for (const { name, send, before, after } of changes) {
      for (const first of ['the list', name]) {
        for (const answered of ['the list', name]) {
          answers = { '/admin/blocked': before };
          await fetchBlockedUsers();
          const list = later();
          const change = later();
          answers = { '/admin/blocked': list.answer, '/admin/user/troll': change.answer };
          let changed = first === name ? send() : undefined;
          const listed = fetchBlockedUsers();
          await settled();
          changed ??= send();
          await settled();
          const take = async () => {
            answers['/admin/blocked'] = after;
            change.arrive({});
            await changed;
          };
          if (answered === name) await take();
          list.arrive(before);
          await settled();
          if (answered === 'the list') await take();

          const order = `${name}: ${first} asked for first, ${answered} answered first`;
          assert.deepEqual(await listed, after, order);
          assert.deepEqual(loaded((c) => c.user.block), after.length > 0 ? ['c1', 'c3'] : [], order);
        }
      }
    }
  });

  it('blocks a user and lets them back, on every comment of theirs', async () => {
    await blockUser('troll', '1440m');
    assert.deepEqual(loaded((c) => c.user.block), ['c1', 'c3']);

    await unblockUser('troll');
    assert.deepEqual(loaded((c) => c.user.block), []);
    assert.deepEqual(sent, ['PUT /admin/user/troll 1', 'PUT /admin/user/troll 0']);
  });

  it('verifies a user and takes it back, on every comment of theirs', async () => {
    await setVerifiedStatus('troll', true);
    assert.deepEqual(loaded((c) => c.user.verified), ['c1', 'c3']);
    await setVerifiedStatus('troll', false);
    assert.deepEqual(loaded((c) => c.user.verified), []);
    assert.deepEqual(sent, ['PUT /admin/verify/troll 1', 'PUT /admin/verify/troll 0']);
  });

  it('changes nothing when the server refuses', async () => {
    answers = { '/admin/user/troll': 403, '/admin/verify/troll': 403 };
    await assert.rejects(blockUser('troll', 'permanently'));
    await assert.rejects(setVerifiedStatus('troll', true));
    assert.deepEqual(loaded((c) => c.user.block), []);
    assert.deepEqual(loaded((c) => c.user.verified), []);
  });
});

describe('the users a reader hides', () => {
  it('are kept in this browser, with their loaded comments hidden', () => {
    hideUser(person('troll'));
    assert.deepEqual(loaded((c) => c.hidden), ['c1', 'c3']);

    change((s) => {
      s.hiddenUsers = {};
    });
    fetchHiddenUsers();
    assert.deepEqual(Object.keys(state.hiddenUsers), ['troll']);

    unhideUser('troll');
    assert.deepEqual(state.hiddenUsers, {});
    fetchHiddenUsers();
    assert.deepEqual(state.hiddenUsers, {});
  });

  it('follow what another frame hides, and no other change of the storage', () => {
    let changed: (event: { key: string | null }) => void = () => assert.fail('nobody listens');
    Object.assign(window, { addEventListener: (_: string, listener: typeof changed) => (changed = listener) });
    followHiddenUsersAcrossFrames();
    localStorage.setItem(LS_HIDDEN_USERS_KEY, JSON.stringify({ troll: person('troll') }));

    changed({ key: 'something else' });
    assert.deepEqual(state.hiddenUsers, {});
    changed({ key: LS_HIDDEN_USERS_KEY });
    assert.deepEqual(Object.keys(state.hiddenUsers), ['troll']);

    localStorage.removeItem(LS_HIDDEN_USERS_KEY);
    // the whole storage cleared
    changed({ key: null });
    assert.deepEqual(state.hiddenUsers, {});
  });

  it('are marked at once and loaded again once an open edit is closed', async () => {
    let changed: (event: { key: string | null }) => void = () => assert.fail('nobody listens');
    Object.assign(window, { addEventListener: (_: string, listener: typeof changed) => (changed = listener) });
    followHiddenUsersAcrossFrames();
    followReaderAcrossFrames();
    startVisit();
    const loads = () => sent.filter((request) => request === 'GET /find').length;
    const author = person('troll');
    const info = { url: '', count: 2, last_time: '' };
    answers['/find'] = {
      comments: [{ comment: comment('c1', author) }, { comment: comment('c2', person('other')) }],
      info,
    };

    for (const kept of [false, true]) {
      localStorage.removeItem(LS_HIDDEN_USERS_KEY);
      fetchHiddenUsers();
      Object.assign(answers, { '/auth/status': { status: 'logged in' }, '/user': author });
      await signin(author);
      await settled();
      setCommentMode({ id: 'c1', state: CommentMode.Edit });
      if (kept) {
        answers['/user'] = person('other');
        listener({ data: 'signin' } as MessageEvent);
        await settled();
        answers['/auth/status'] = { status: 'not logged in' };
      }
      sent.length = 0;
      info.last_time = `2026-12-29T10:00:0${Number(kept)}Z`;
      localStorage.setItem(LS_HIDDEN_USERS_KEY, JSON.stringify({ other: person('other') }));
      changed({ key: LS_HIDDEN_USERS_KEY });
      await settled();
      assert.deepEqual(loaded((c) => c.hidden), ['c2']);
      assert.equal(loads(), 0, `another reader kept back: ${kept}`);
      setCommentMode({ id: 'c1', state: CommentMode.None });
      await settled();
      await settled();
      assert.equal(loads(), 1, `another reader kept back: ${kept}, after the edit`);
      assert.ok(localStorage.getItem(LS_LAST_VISIT_KEY)?.includes(info.last_time), 'the visit');
    }
  });
});
