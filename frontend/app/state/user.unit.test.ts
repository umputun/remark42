import assert from 'node:assert/strict';
import { beforeEach, describe, it } from 'node:test';

// first, so the modules after it find a browser to read as they load
import '../tests/browser-globals.ts';
import { LS_EMAIL_KEY, LS_HIDDEN_USERS_KEY } from '../common/constants.ts';
import { type Comment, CommentMode, type User } from '../common/types.ts';
import { loadMoreComments } from './comments.ts';
import { setThread } from './comments-data.ts';
import { change, createState, state } from './state.ts';
import {
  blockUser,
  fetchBlockedUsers,
  fetchHiddenUsers,
  fetchUser,
  followHiddenUsersAcrossFrames,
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
  return new Response(JSON.stringify(status === 200 ? answer : { code: 0 }), { status, headers });
}) as unknown as typeof fetch;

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

  it('marks the comments of a user deleted after a permanent block, and keeps the thread with the form open in it', async () => {
    const held = { ...comment('c3', person('troll')), pendingApproval: true };
    const removed = { ...comment('c4', person('troll')), delete: true };
    for (const mode of [{ id: 'c1', state: CommentMode.Reply }, { id: 'c5', state: CommentMode.Edit }]) {
      sent.length = 0;
      change((s) => {
        setThread(s.comments, [
          {
            comment: { ...comment('c1', person('troll')), score: 3, controversy: 1.5, pin: true },
            replies: [{ comment: comment('c2', person('other')) }, { comment: held }, { comment: removed }],
          },
          { comment: comment('c5', person('admin')) },
        ]);
        s.comments.page = { countLeft: 2, lastComment: 'c1', loaded: 5 };
        s.comments.activeComment = mode;
        // c1, c2, c5 and two on a later page
        s.info = { ...s.info, count: 5 };
      });

      await blockUser('troll', 'permanently');

      assert.deepEqual(sent, ['PUT /admin/user/troll 1']);
      assert.deepEqual(loaded((c) => c.delete), ['c1', 'c3', 'c4']);
      assert.deepEqual(loaded((c) => c.user.block), ['c1', 'c3', 'c4']);
      const { score, controversy } = state.comments.allComments.c1;
      assert.deepEqual({ score, controversy }, { score: 0, controversy: 0 });
      assert.deepEqual(state.comments.pinnedComments, []);
      assert.equal(state.info.count, 4, 'the held one and the deleted one were not counted');
      assert.deepEqual(state.comments.topComments, ['c1', 'c5']);
      assert.deepEqual(state.comments.activeComment, mode);
    }
  });

  it('counts the comments of a blocked user out once when the last page answers before the block does', async () => {
    let arrive!: (answer: unknown) => void;
    answers['/admin/user/troll'] = new Promise((resolve) => arrive = resolve);
    answers['/find'] = { comments: [{ comment: comment('c9', person('other')) }], info: { url: '', count: 2 } };
    change((s) => {
      s.comments.page = { countLeft: 1, lastComment: 'c1', loaded: 3 };
      s.info = { ...s.info, count: 4 };
    });

    const blocked = blockUser('troll', 'permanently');
    await loadMoreComments();
    assert.equal(state.info.count, 2, 'the server has deleted c1 and c3 already');
    arrive({});
    await blocked;

    assert.equal(state.info.count, 2);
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
