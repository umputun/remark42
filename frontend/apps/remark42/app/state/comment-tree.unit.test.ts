import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import type { Comment, Node } from '../common/types.ts';

import {
  countComments,
  dropLoadedThreads,
  findPinnedComments,
  getPinnedComments,
  markHidden,
  walkTree,
} from './comment-tree.ts';

function node(id: string, replies?: Node[], pin?: boolean): Node {
  return { comment: { id, pin } as Comment, replies };
}

function ids(nodes: Node[]): string[] {
  return nodes.map((n) => n.comment.id);
}

function by(author: string, id: string, replies?: Node[]): Node {
  return { comment: { id, user: { id: author } } as Comment, replies };
}

/** ids of the comments marked hidden, in the order of the thread */
function hiddenIds(tree: Node[]): string[] {
  const hidden: string[] = [];

  walkTree(tree, ({ comment }) => {
    if (comment.hidden) hidden.push(comment.id);
  });

  return hidden;
}

/** a comment `c0` and `length` replies, each answering the one before it; the last one can be pinned */
function chain(length: number, pinLast = false): Node {
  let thread = node(`c${length}`, undefined, pinLast);

  for (let i = length - 1; i >= 0; i--) {
    thread = node(`c${i}`, [thread]);
  }

  return thread;
}

/** far more replies, one under another, than a function calling itself for each has stack for */
const DEEP = 20000;

/**
 * markHidden is what the comments of the users a reader hid go through as they load. It marks them
 * and drops nothing: every reply to a hidden comment stays where it was, and is marked itself only
 * when a hidden user wrote it.
 */
describe('markHidden', () => {
  const troll = new Set(['troll']);

  it('marks the comments of the given authors at any depth and keeps every reply', () => {
    const tree = [by('troll', 'a', [by('other', 'a1', [by('troll', 'a1x'), by('other', 'a1y')])]), by('other', 'b')];
    const marked = markHidden(tree, troll);

    assert.deepEqual(ids(marked), ['a', 'b']);
    assert.deepEqual(ids(marked[0].replies ?? []), ['a1']);
    assert.deepEqual(ids(marked[0].replies?.[0].replies ?? []), ['a1x', 'a1y']);
    assert.deepEqual(hiddenIds(marked), ['a', 'a1x']);
  });

  it('copies what it marks and leaves the tree it was given as it was', () => {
    const tree = [by('troll', 'a', [by('other', 'a1')])];
    const marked = markHidden(tree, troll);

    assert.deepEqual(hiddenIds(tree), []);
    assert.notEqual(marked[0].comment, tree[0].comment);
    // a comment of anyone else is the same object, so the store sees no change in it
    assert.equal(marked[0].replies?.[0].comment, tree[0].replies?.[0].comment);
  });

  it('returns the very same tree when it holds no comment of the given authors', () => {
    const tree = [by('other', 'a', [by('other', 'a1')])];

    assert.equal(markHidden(tree, troll), tree);
    assert.equal(markHidden(tree, new Set()), tree);
  });

  it('leaves a node without replies without them', () => {
    const marked = markHidden([by('troll', 'a')], troll);

    assert.equal(marked[0].replies, undefined);
  });

  it('marks a chain of replies longer than the stack is deep', () => {
    let thread = by('troll', `c${DEEP}`);
    for (let i = DEEP - 1; i >= 0; i--) {
      thread = by(i % 2 ? 'troll' : 'other', `c${i}`, [thread]);
    }

    const marked = markHidden([thread], troll);

    assert.equal(countComments(marked), DEEP + 1);
    assert.equal(hiddenIds(marked).length, DEEP / 2 + 1);
  });
});

/**
 * Pinned comments are lifted out of the thread and shown above it, so they are collected from
 * every depth and not only from the roots.
 */
describe('findPinnedComments', () => {
  it('finds nothing in a thread with no pins', () => {
    assert.deepEqual(findPinnedComments(node('a', [node('a1')])), []);
  });

  it('finds a pinned root', () => {
    assert.deepEqual(
      findPinnedComments(node('a', undefined, true)).map((c) => c.id),
      ['a'],
    );
  });

  it('finds a pin nested two levels down', () => {
    const thread = node('a', [node('a1', [node('a1x', undefined, true)])]);

    assert.deepEqual(
      findPinnedComments(thread).map((c) => c.id),
      ['a1x'],
    );
  });

  it('returns the parent before its replies', () => {
    const thread = node('a', [node('a1', undefined, true)], true);

    assert.deepEqual(
      findPinnedComments(thread).map((c) => c.id),
      ['a', 'a1'],
    );
  });

  it('returns the replies to one comment before the replies to the next', () => {
    const thread = node('a', [node('a1', [node('a1x', undefined, true)], true), node('a2', undefined, true)]);

    assert.deepEqual(
      findPinnedComments(thread).map((c) => c.id),
      ['a1', 'a1x', 'a2'],
    );
  });

  it('finds a pin at the end of a chain of replies longer than the stack is deep', () => {
    assert.deepEqual(
      findPinnedComments(chain(DEEP, true)).map((c) => c.id),
      [`c${DEEP}`],
    );
  });
});

describe('getPinnedComments', () => {
  it('collects across every thread, in order', () => {
    const threads = [node('a', [node('a1', undefined, true)]), node('b', undefined, true), node('c')];

    assert.deepEqual(
      getPinnedComments(threads).map((c) => c.id),
      ['a1', 'b'],
    );
  });

  it('returns nothing for no threads', () => {
    assert.deepEqual(getPinnedComments([]), []);
  });
});

/** the number a page of the thread is measured in on the server: every comment, replies included */
describe('countComments', () => {
  it('counts the replies at every depth', () => {
    assert.equal(countComments([node('a', [node('b', [node('c')]), node('d')]), node('e')]), 5);
  });

  it('counts an empty tree as none', () => {
    assert.equal(countComments([]), 0);
  });

  it('counts only the comments the predicate accepts, at every depth', () => {
    const tree = [node('a', [node('b', [node('c', undefined, true)]), node('d')]), node('e', undefined, true)];

    assert.equal(
      countComments(tree, (comment) => !comment.pin),
      3,
    );
  });

  it('counts a chain of replies longer than the stack is deep', () => {
    assert.equal(countComments([chain(DEEP)]), DEEP + 1);
  });
});

describe('dropLoadedThreads', () => {
  it('drops the top-level threads already loaded and keeps the order of the rest', () => {
    assert.deepEqual(ids(dropLoadedThreads([node('a'), node('b'), node('c')], ['b'])), ['a', 'c']);
  });

  it('compares top-level ids only, so a loaded id among the replies keeps its thread', () => {
    const tree = [node('a', [node('b')])];
    assert.deepEqual(ids(dropLoadedThreads(tree, ['b'])), ['a']);
  });
});
