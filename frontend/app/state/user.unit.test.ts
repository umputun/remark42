import assert from 'node:assert/strict';
import { beforeEach, describe, it } from 'node:test';

// first, so the modules after it find a browser to read as they load
import '../tests/browser-globals.ts';
import { addComment } from '../common/api.ts';
import { LS_EMAIL_KEY, LS_HIDDEN_USERS_KEY } from '../common/constants.ts';
import { type Comment, CommentMode, type User } from '../common/types.ts';
import { type RequestError, USER_MISMATCH } from '../utils/errorUtils.ts';
import { fetchComments } from './comments.ts';
import { setThread } from './comments-data.ts';
import { change, createState, state } from './state.ts';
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
  showKeptBack,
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
    assert.deepEqual(await load('XSRF-TOKEN=id', { status: 'logged in' }), [], 'a live session');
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
      change((s) => {
        s.comments.activeComment = { ...form, state: mode };
      });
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
    assert.ok(!sent.includes('GET /find'), 'the comments loaded for the author stay');
    assert.equal(await receive('signout'), undefined);
    assert.equal(state.comments.activeComment, null, 'the form after a sign-out');

    await open(CommentMode.Edit);
    await receive('expired');
    await fetchComments();
    sent.length = 0;
    await receive('expired');
    await receive('signin', author);
    assert.ok(sent.includes('GET /find'), 'the comments loaded for a guest go');

    for (const mode of [CommentMode.Edit, CommentMode.Reply]) {
      await open(mode);
      const received = receive('expired', author);
      assert.equal(state.user, null, 'nobody is shown until the answer');
      assert.equal(await received, 'troll');
      assert.deepEqual(state.comments.activeComment, { ...form, state: mode });
      assert.ok(!sent.includes('GET /find'), 'the comments stay for the same reader');
    }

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

  it('keeps an open edit through a sign-in that ends with another account', async () => {
    const [author, other, form] = [person('troll'), person('other'), { id: 'c1', state: CommentMode.Edit }];
    const shown = () => state.user?.id;
    const close = () =>
      change((s) => {
        s.comments.activeComment = null;
      });
    followReaderAcrossFrames();
    Object.assign(answers, { '/auth/status': { status: 'logged in' }, '/user': other });
    const signedIn = signInsCompletedHere();
    change((s) => {
      s.comments.activeComment = form;
    });

    posted.length = 0;
    await assert.rejects(signin(other), { code: USER_MISMATCH });
    assert.equal(shown(), undefined);
    assert.deepEqual(state.comments.activeComment, form);
    assert.equal(signInsCompletedHere(), signedIn);
    assert.deepEqual(posted, []);
    showKeptBack();
    await settled();
    assert.equal(shown(), undefined, 'the edit is still open');

    close();
    showKeptBack();
    await settled();
    assert.equal(shown(), 'other', 'once the edit is closed');
    assert.deepEqual(posted, ['signin']);

    const waitingFor = (...thread: Comment[]) =>
      change((s) => {
        s.user = null;
        s.comments.activeComment = form;
        setThread(s.comments, thread.map((c) => ({ comment: c })));
      });
    waitingFor(comment('c2', other));
    await signin(other);
    assert.equal(shown(), 'other', 'the edited comment left the thread');

    change((s) => {
      const reply = { ...comment('c1', author), pid: 'c2' };
      s.user = null;
      s.comments.activeComment = form;
      setThread(s.comments, [{ comment: comment('c2', other), replies: [{ comment: reply }] }]);
    });
    await assert.rejects(signin(other), 'the edit of a reply');

    waitingFor(comment('c1', author));
    await assert.rejects(signin(other));
    await signin(author);
    assert.equal(shown(), 'troll');
    assert.deepEqual(state.comments.activeComment, form);
    sent.length = 0;
    close();
    showKeptBack();
    await settled();
    assert.ok(!sent.includes('GET /auth/status'), 'nobody was kept back from the author');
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
});
