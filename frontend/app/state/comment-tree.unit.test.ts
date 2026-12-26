import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import type { Comment, Node } from '../common/types.ts';

import { countComments, dropLoadedThreads, findPinnedComments, getPinnedComments } from './comment-tree.ts';

function node(id: string, replies?: Node[], pin?: boolean): Node {
  return { comment: { id, pin } as Comment, replies };
}

function ids(nodes: Node[]): string[] {
  return nodes.map((n) => n.comment.id);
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
