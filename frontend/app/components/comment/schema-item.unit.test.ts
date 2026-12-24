import { describe, it } from 'node:test';
import assert from 'node:assert/strict';

// first, so the modules after it find a browser to read as they load
import '../../tests/browser-globals.ts';
import type { Comment } from '../../common/types.ts';
import { createState } from '../../state/state.ts';
import { isSchemaItem, pageComments } from './schema-item.ts';

describe('isSchemaItem', () => {
  it('describes a comment whose text the page shows as written', () => {
    assert.equal(isSchemaItem({}), true);
    assert.equal(isSchemaItem({ delete: false, pendingApproval: false, hidden: false }), true);
  });

  it('leaves out a deleted, a held and a hidden comment', () => {
    assert.equal(isSchemaItem({ delete: true }), false);
    assert.equal(isSchemaItem({ pendingApproval: true }), false);
    assert.equal(isSchemaItem({ hidden: true }), false);
  });
});

describe('pageComments', () => {
  /** two threads: b answers a, c answers b, d answers c; f answers e */
  function thread(changed: Record<string, Partial<Comment>> = {}, folded: Record<string, boolean> = {}) {
    const s = createState();
    for (const id of ['a', 'b', 'c', 'd', 'e', 'f']) {
      s.comments.allComments[id] = { id, score: 1, ...changed[id] } as Comment;
    }
    s.comments.childComments = { a: ['b'], b: ['c'], c: ['d'], e: ['f'] };
    s.collapsedThreads = folded;
    return s;
  }

  it('names the comments at the top and leaves the replies to the comments they answer', () => {
    assert.deepEqual(pageComments(thread(), ['a', 'e']), ['a', 'e']);
  });

  it('names those of the threads drawn, in their order', () => {
    assert.deepEqual(pageComments(thread(), ['e']), ['e']);
    assert.deepEqual(pageComments(thread(), ['e', 'a']), ['e', 'a']);
  });

  it('names the replies to a comment that is not described, at any depth', () => {
    assert.deepEqual(pageComments(thread({ a: { delete: true } }), ['a', 'e']), ['b', 'e']);
    assert.deepEqual(pageComments(thread({ c: { hidden: true } }), ['a', 'e']), ['a', 'd', 'e']);
    assert.deepEqual(
      pageComments(thread({ a: { pendingApproval: true }, b: { delete: true } }), ['a', 'e']),
      ['c', 'e'],
    );
  });

  it('leaves out the replies a folded thread does not draw', () => {
    const changed = { a: { delete: true }, c: { delete: true } };

    assert.deepEqual(pageComments(thread(changed), ['a']), ['b', 'd']);
    assert.deepEqual(pageComments(thread(changed, { b: true }), ['a']), ['b']);
    assert.deepEqual(pageComments(thread(changed, { a: true }), ['a']), []);
  });

  it('names a comment the state holds twice once', () => {
    const s = thread({ a: { delete: true } });
    s.comments.childComments.a = ['b', 'b'];

    assert.deepEqual(pageComments(s, ['a']), ['b']);
  });

  it('names none when no comment is described', () => {
    assert.deepEqual(pageComments(thread(), []), []);
    assert.deepEqual(pageComments(thread({ e: { delete: true }, f: { hidden: true } }), ['e']), []);
  });
});
