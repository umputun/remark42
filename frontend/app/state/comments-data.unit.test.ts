import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

// first, so the modules after it find a browser to read as they load
import '../tests/browser-globals.ts';
import type { Comment, Node, User } from '../common/types.ts';
import * as data from './comments-data.ts';
import { createState } from './state.ts';
import type { CommentsState } from './state.ts';

const author = { id: 'author', name: 'author' } as User;

const comment = (id: string, patch: Partial<Comment> = {}): Comment =>
  ({ id, pid: '', text: '<p>text</p>', user: author, score: 0, vote: 0, ...patch }) as Comment;

const node = (id: string, replies?: Node[]): Node => ({ comment: comment(id), replies });

/**
 * A loaded thread whose comments and lists are frozen: c1 with the reply c2, and c3, which is
 * pinned. A function that edits one of them in place throws here, as the modules run in strict
 * mode. The map of all comments is left open, being the one container edited in place.
 */
function loaded(): CommentsState {
  const c = createState().comments;
  data.setThread(c, [node('c1', [node('c2')]), { comment: comment('c3', { pin: true }) }]);
  Object.values(c.allComments).forEach(Object.freeze);
  Object.values(c.childComments).forEach(Object.freeze);
  Object.freeze(c.childComments);
  Object.freeze(c.topComments);
  Object.freeze(c.pinnedComments);
  Object.freeze(c.page);
  return c;
}

type Read = (c: CommentsState) => unknown;
type Case = { what: string; change: (c: CommentsState) => void; replaced: Read[] };

/** the calls of each function of comments-data.ts that change the thread, and what each replaces */
const cases: Record<keyof typeof data, Case[]> = {
  setThread: [
    {
      what: 'a thread from its start',
      change: (c) => data.setThread(c, [node('c4'), node('c1')]),
      replaced: [(c) => c.topComments, (c) => c.childComments, (c) => c.pinnedComments],
    },
  ],
  appendPage: [
    {
      what: 'a page',
      change: (c) => data.appendPage(c, [{ comment: comment('c4', { pin: true }), replies: [node('c5')] }]),
      replaced: [(c) => c.topComments, (c) => c.childComments, (c) => c.pinnedComments],
    },
  ],
  insertComment: [
    {
      what: 'a reply',
      change: (c) => data.insertComment(c, comment('c4', { pid: 'c1' })),
      replaced: [(c) => c.childComments, (c) => c.childComments.c1],
    },
    {
      what: 'a comment at the top',
      change: (c) => data.insertComment(c, comment('c4')),
      replaced: [(c) => c.topComments],
    },
  ],
  replaceComment: [
    {
      what: 'a comment pinned',
      change: (c) => data.replaceComment(c, comment('c1', { pin: true })),
      replaced: [(c) => c.allComments.c1, (c) => c.pinnedComments],
    },
    {
      what: 'a comment unpinned',
      change: (c) => data.replaceComment(c, comment('c3')),
      replaced: [(c) => c.allComments.c3, (c) => c.pinnedComments],
    },
  ],
  markDeleted: [
    {
      what: 'a pinned comment and one that is not',
      change: (c) => data.markDeleted(c, ['c1', 'c3']),
      replaced: [(c) => c.allComments.c1, (c) => c.allComments.c3, (c) => c.pinnedComments],
    },
  ],
  patchComment: [
    {
      what: 'a vote',
      change: (c) => data.patchComment(c, { id: 'c1', score: 1, vote: 1 }),
      replaced: [(c) => c.allComments.c1],
    },
  ],
  patchAuthor: [
    {
      what: 'an author verified',
      change: (c) => data.patchAuthor(c, 'author', { verified: true }),
      replaced: [(c) => c.allComments.c1, (c) => c.allComments.c2, (c) => c.allComments.c3, (c) => c.page],
    },
    {
      what: 'an author with no loaded comment, who can have one on its way',
      change: (c) => data.patchAuthor(c, 'nobody', { verified: true }),
      replaced: [(c) => c.page],
    },
  ],
  patchComments: [
    {
      what: 'comments hidden',
      change: (c) => data.patchComments(c, ['c1', 'c2'], { hidden: true }),
      replaced: [(c) => c.allComments.c1, (c) => c.allComments.c2],
    },
  ],
};

describe('every change of the comments', () => {
  // a function added to comments-data.ts with no case here fails this, and so comes under the two rules
  it('has a case here', () => {
    assert.deepEqual(Object.keys(cases).sort(), Object.keys(data).sort());
    Object.values(cases).forEach((list) => assert.notEqual(list.length, 0));
  });

  for (const [name, list] of Object.entries(cases)) {
    for (const { what, change, replaced } of list) {
      // a load on its way compares the revision to tell that the comments it asked for have changed
      it(`${name} counts itself in the revision: ${what}`, () => {
        const c = loaded();
        const before = c.revision;

        change(c);

        assert.equal(c.revision, before + 1);
      });

      // a comment and a list are drawn again by identity; the frozen ones throw when edited in place
      it(`${name} replaces what it changes and edits nothing in place: ${what}`, () => {
        const c = loaded();
        const before = replaced.map((read) => read(c));

        change(c);

        replaced.forEach((read, i) => assert.notEqual(read(c), before[i]));
      });
    }
  }

  it('leaves the comment an untouched reply belongs to as it was', () => {
    const c = loaded();
    const { c2, c3 } = c.allComments;

    data.patchComment(c, { id: 'c1', score: 1 });

    assert.equal(c.allComments.c2, c2);
    assert.equal(c.allComments.c3, c3);
  });
});

describe('a change to an author', () => {
  it('keeps the name and picture each comment was posted with, and leaves other authors alone', () => {
    const c = createState().comments;
    const posted = [
      { id: 'author', name: 'old', picture: 'old.png' },
      { id: 'author', name: 'new', picture: 'new.png' },
      { id: 'other', name: 'other', picture: 'other.png' },
    ] as User[];
    data.setThread(c, posted.map((user, i) => ({ comment: comment(`c${i}`, { user }) })));

    data.patchAuthor(c, 'author', { verified: true });

    assert.deepEqual(['c0', 'c1', 'c2'].map((id) => c.allComments[id].user), [
      { ...posted[0], verified: true },
      { ...posted[1], verified: true },
      posted[2],
    ]);
  });
});

describe('a call that changes nothing', () => {
  const nothing: Array<[string, (c: CommentsState) => void]> = [
    ['a page with no threads', (c) => data.appendPage(c, [])],
    ['a change to comments that are not loaded', (c) => data.patchComments(c, ['c9'], { hidden: true })],
  ];
  for (const [what, call] of nothing) {
    // a revision counted for nothing would make a load on its way ask again for no reason
    it(`leaves the revision alone: ${what}`, () => {
      const c = loaded();
      const before = c.revision;

      call(c);

      assert.equal(c.revision, before);
    });
  }
});

describe('a pinned comment of a page not loaded yet', () => {
  /** the thread with the pins c9, a reply, and c10 in the server's list */
  function pinned() {
    const c = createState().comments;
    data.setThread(c, [node('c1')], [comment('c9', { pid: 'c8', pin: true }), comment('c10', { pin: true })]);
    return c;
  }

  it('leaves the pins when its page comes and says it was unpinned meanwhile', () => {
    const c = pinned();
    data.appendPage(c, [node('c8', [node('c9')])]);
    assert.deepEqual(c.pinnedComments, ['c10']);
  });

  it('stays in its place when its page comes with the pin', () => {
    const c = pinned();
    const before = c.pinnedComments;
    data.appendPage(c, [{ comment: comment('c10', { pin: true }) }, node('c11')]);
    assert.equal(c.pinnedComments, before);
  });
});

describe('a reply posted before the page of its parent came', () => {
  /** the thread with the reply r9 to c9, which is on no loaded page, and the list it is in frozen */
  function posted() {
    const c = loaded();
    data.insertComment(c, comment('r9', { pid: 'c9' }));
    Object.freeze(c.childComments.c9);
    return c;
  }

  // first, where the reader saw it appear, as the thread drew it before
  it('is listed once and stays first when the page carries it too', () => {
    const c = posted();
    const before = c.childComments.c9;

    data.appendPage(c, [node('c9', [node('r8'), node('r9')])]);

    assert.deepEqual(c.childComments.c9, ['r9', 'r8']);
    assert.notEqual(c.childComments.c9, before);
    assert.deepEqual(before, ['r9']);
  });

  it('stays first when the page was asked for before the server had it', () => {
    const c = posted();

    data.appendPage(c, [node('c9', [node('r8')])]);

    assert.deepEqual(c.childComments.c9, ['r9', 'r8']);
  });
});

describe('a comment posted while a load brought it already', () => {
  it('is listed once, first in the thread', () => {
    const c = loaded();
    data.insertComment(c, comment('c3'));
    assert.deepEqual(c.topComments, ['c3', 'c1']);
  });

  it('is listed once, first among the replies', () => {
    const c = createState().comments;
    data.setThread(c, [node('c1', [node('c2'), node('c4')])]);
    data.insertComment(c, comment('c4', { pid: 'c1' }));
    assert.deepEqual(c.childComments.c1, ['c4', 'c2']);
  });
});
