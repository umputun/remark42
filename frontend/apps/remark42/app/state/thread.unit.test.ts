import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

// first, so the modules after it find a browser to read as they load
import { refuseStorage } from '../tests/browser-globals.ts';
import { LS_COLLAPSE_KEY } from '../common/constants.ts';
import type { Comment } from '../common/types.ts';
import { setRedraw, state } from './state.ts';
import { collapsedFrom, isThreadCollapsed, setCollapse, withCollapse } from './thread.ts';

/**
 * Which threads are collapsed is the one piece of reading position remark42 keeps, and this is
 * where the stored list and the reader's clicks meet.
 */
describe('collapsed threads', () => {
  it('collapses a thread starting from nothing collapsed', () => {
    assert.deepEqual(withCollapse({}, 'a', true), { a: true });
  });

  it('collapses a thread without disturbing the others', () => {
    assert.deepEqual(withCollapse({ a: true, b: false }, 'c', true), { a: true, b: false, c: true });
  });

  it('expands a thread by storing false, not by forgetting it', () => {
    const folds = withCollapse({ a: true }, 'a', false);

    assert.deepEqual(folds, { a: false });
    assert.equal('a' in folds, true);
  });

  it('leaves the previous record untouched', () => {
    const record = { a: true };

    const folds = withCollapse(record, 'b', true);

    assert.notEqual(folds, record);
    assert.deepEqual(record, { a: true });
  });

  // restoring rebuilds the record from the stored ids instead of merging into it, so anything
  // collapsed before the restore lands is dropped, which is what makes restoring twice idempotent
  it('rebuilds the whole record from the restored ids', () => {
    assert.deepEqual(collapsedFrom(['b', 'c']), { b: true, c: true });
  });

  it('restores nothing collapsed from an empty list', () => {
    assert.deepEqual(collapsedFrom([]), {});
  });

  // the reader's own choice outranks the score, in both directions
  it('folds by the score only a thread the reader never touched', () => {
    const low = { id: 'a', score: -100 } as Comment;

    assert.equal(isThreadCollapsed({ collapsedThreads: {} }, low), true);
    assert.equal(isThreadCollapsed({ collapsedThreads: { a: false } }, low), false);
    assert.equal(isThreadCollapsed({ collapsedThreads: { a: true } }, { id: 'a', score: 100 } as Comment), true);
  });
});

describe('a fold the reader makes', () => {
  // the order master had: the fold on screen first, then the storing, which a full storage refuses
  it('is drawn before it is stored', () => {
    const storedWhenDrawn: Array<string | null> = [];
    setRedraw(() => storedWhenDrawn.push(localStorage.getItem(LS_COLLAPSE_KEY)));

    setCollapse('c1', true);
    setRedraw(() => undefined);

    assert.deepEqual(storedWhenDrawn, [null]);
    assert.match(String(localStorage.getItem(LS_COLLAPSE_KEY)), /c1/);
  });

  it('is on screen when the browser refuses to store it', () => {
    let draws = 0;
    setRedraw(() => draws++);
    refuseStorage();

    assert.throws(() => setCollapse('c2', true), /QuotaExceededError/);
    refuseStorage(false);
    setRedraw(() => undefined);

    assert.equal(state.collapsedThreads.c2, true);
    assert.equal(draws, 1);
  });
});
