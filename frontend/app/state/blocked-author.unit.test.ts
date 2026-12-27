import assert from 'node:assert/strict';
import { beforeEach, describe, it } from 'node:test';

// first, so the modules after it find a browser to read as they load
import '../tests/browser-globals.ts';
import type { Comment, Tree, User } from '../common/types.ts';
import { fetchComments, loadMoreComments, reloadComments } from './comments.ts';
import { insertComment } from './comments-data.ts';
import { change, createState, state } from './state.ts';
import { blockUser, fetchBlockedUsers, unblockUser } from './user.ts';

Object.assign(globalThis, { document: { cookie: '' } });

/** what the server answers a request that is not for comments */
let body: unknown = {};
/** the answers to the requests for comments, in turn */
let trees: (Tree | Promise<Tree>)[] = [];
globalThis.fetch = (async (url: string) => {
  const answer = url.includes('/find?') ? await trees.shift() : body;
  return new Response(JSON.stringify(answer), { headers: { 'Content-Type': 'application/json' } });
}) as unknown as typeof fetch;

/** a comment as the server sends it, which leaves `block` out when its author is not blocked */
const comment = (id: string, author: string, block = false) =>
  ({ id, pid: '', text: '', score: 0, user: { id: author, name: author, ...(block && { block }) } as User }) as Comment;

/** an answer with comments of one author, as the server shows them with or without the block */
const answer = (author: string, block: boolean, ...ids: string[]) =>
  ({ comments: ids.map((id) => ({ comment: comment(id, author, block) })), info: { url: '', count: 4 } }) as Tree;

const setBlock = (author: string, block: boolean) => (block ? blockUser(author, '1440m') : unblockUser(author));

/** the loaded comments whose author is marked as blocked, which is all a comment is drawn from */
const marked = () => Object.values(state.comments.allComments).filter((c) => c.user.block).map((c) => c.id).sort();

describe('whether the author of a comment is blocked', () => {
  beforeEach(() => {
    body = {};
    trees = [];
    change((s) => {
      // in place, as the loading keeps hold of the object
      Object.assign(s.comments, createState().comments);
      insertComment(s.comments, comment('a1', 'troll'));
      insertComment(s.comments, comment('a2', 'troll'));
      insertComment(s.comments, comment('b1', 'reader'));
      s.comments.page = { countLeft: 1, lastComment: 'a1', loaded: 3, undeleted: 3 };
    });
  });

  it('is what the server says at the next load: someone else can have lifted the block, or it ran out', async () => {
    await blockUser('troll', '1440m');
    trees = [answer('troll', false, 'a1', 'a2')];

    await reloadComments();

    assert.deepEqual(marked(), []);
  });

  it('is what the server says of a pin of a later page, when the answer has no other comment of theirs', async () => {
    await blockUser('troll', '1440m');
    const firstPage = answer('reader', false, 'b1');
    trees = [{ ...firstPage, info: { ...firstPage.info, count_left: 3 }, pinned: [comment('a2', 'troll')] }];

    await fetchComments();

    assert.deepEqual(state.comments.pinnedComments, ['a2']);
    assert.ok(!state.comments.allComments.a2.user.block);
  });

  // the server answered before the change, and the answer comes after it. The newcomer has no comment loaded yet
  const loads = [['a load of the thread', reloadComments], ['a further page', loadMoreComments]] as const;
  for (const [name, load] of loads) {
    for (const author of ['troll', 'newcomer']) {
      for (const block of [true, false]) {
        it(`is right on ${name} that was on its way as the ${author} was ${block ? '' : 'un'}blocked`, async () => {
          await setBlock(author, !block);
          let release!: (tree: Tree) => void;
          const early = new Promise<Tree>((resolve) => (release = resolve));
          trees = [early, answer(author, block, 'c1', 'c2')];
          const loaded = load();

          await setBlock(author, block);
          release(answer(author, !block, 'c1', 'c2'));
          await loaded;

          assert.deepEqual(marked().filter((id) => id.startsWith('c')), block ? ['c1', 'c2'] : []);
          assert.equal(trees.length, 0, 'the comments are asked for again');
        });
      }
    }
  }

  it('is left as it was by a list that says the same, which the server sends as null when it is empty', async () => {
    body = null;
    const before = state.comments.revision;

    assert.deepEqual(await fetchBlockedUsers(), []);
    assert.equal(state.comments.revision, before);
  });
});
