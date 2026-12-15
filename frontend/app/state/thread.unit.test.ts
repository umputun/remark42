import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

// first, so the modules after it find a browser to read as they load
import { refuseStorage } from '../tests/browser-globals.ts';
import { LS_COLLAPSE_KEY } from '../common/constants.ts';
import type { Comment } from '../common/types.ts';
import { siteId, url } from '../common/settings.ts';
import { change, setRedraw, state } from './state.ts';
import {
  collapsedFrom,
  countReplies,
  isThreadCollapsed,
  normalizeCollapsed,
  readCollapsed,
  setCollapse,
  unfoldForLink,
  withCollapse,
  writeCollapsed,
} from './thread.ts';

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

describe('a link to a comment inside folded threads', () => {
  it("opens them for the page view and keeps the reader's folds stored", () => {
    localStorage.removeItem(LS_COLLAPSE_KEY);
    change((s) => {
      s.collapsedThreads = {};
      s.comments = {
        ...s.comments,
        allComments: {
          folded: { id: 'folded', score: 10 } as Comment,
          low: { id: 'low', score: -100 } as Comment,
          open: { id: 'open', score: 10 } as Comment,
        },
      };
    });
    setCollapse('folded', true);

    unfoldForLink(['folded', 'low', 'open']);

    assert.equal(isThreadCollapsed(state, state.comments.allComments.folded), false);
    assert.equal(isThreadCollapsed(state, state.comments.allComments.low), false);
    assert.equal(state.collapsedThreads.open, undefined, 'a thread that was open got a fold of its own');

    // a fold made elsewhere afterwards rewrites the stored list, which keeps the reader's fold
    setCollapse('elsewhere', true);
    const stored = () => readCollapsed(JSON.parse(String(localStorage.getItem(LS_COLLAPSE_KEY))), siteId, url);
    assert.deepEqual(stored().sort(), ['elsewhere', 'folded']);

    // folding it again by hand and opening it by hand is the reader's choice, stored as made
    setCollapse('folded', false);
    assert.deepEqual(stored(), ['elsewhere']);
  });
});

/**
 * What comes back from storage is whatever is under the key, which is not always what this widget
 * wrote: anything else on the page can write it, and a hand-edited value can be any JSON at all.
 * Those are the cases here, and none of them can be produced through a browser on purpose.
 */
describe('normalizeCollapsed', () => {
  it('keeps a record of sites', () => {
    const stored = { site: { 'https://example.com/': ['a'] } };

    assert.deepEqual(normalizeCollapsed(stored), stored);
  });

  it('reads the flat list an older version kept as empty', () => {
    assert.deepEqual(normalizeCollapsed(['a', 'b']), {});
  });

  it('reads a missing value as empty', () => {
    assert.deepEqual(normalizeCollapsed(null), {});
  });

  it('reads a value of the wrong type as empty', () => {
    assert.deepEqual(normalizeCollapsed('a'), {});
    assert.deepEqual(normalizeCollapsed(42), {});
    assert.deepEqual(normalizeCollapsed(undefined), {});
  });
});

describe('readCollapsed', () => {
  const stored = { site: { 'https://example.com/a_b/': ['x', 'y'] } };

  it('finds the ids for a page', () => {
    assert.deepEqual(readCollapsed(stored, 'site', 'https://example.com/a_b/'), ['x', 'y']);
  });

  it('finds nothing for another page on the same site', () => {
    assert.deepEqual(readCollapsed(stored, 'site', 'https://example.com/other/'), []);
  });

  // the separator is the point: the keys are nested and never joined, so a url carrying the
  // character a joined key would use must not read as a boundary
  it('does not confuse a url containing an underscore with another key', () => {
    const two = { site: { 'https://example.com/a_b/': ['x'], 'https://example.com/a': ['y'] } };

    assert.deepEqual(readCollapsed(two, 'site', 'https://example.com/a_b/'), ['x']);
    assert.deepEqual(readCollapsed(two, 'site', 'https://example.com/a'), ['y']);
  });

  it('finds nothing for an unknown site', () => {
    assert.deepEqual(readCollapsed(stored, 'other-site', 'https://example.com/a_b/'), []);
  });

  it('reads a leaf of the wrong type as nothing collapsed', () => {
    const broken = { site: { 'https://example.com/': 'x' } } as unknown as typeof stored;

    assert.deepEqual(readCollapsed(broken, 'site', 'https://example.com/'), []);
  });
});

describe('writeCollapsed', () => {
  it('records a page on a site that had none', () => {
    assert.deepEqual(writeCollapsed({}, 'site', 'https://example.com/', ['a']), {
      site: { 'https://example.com/': ['a'] },
    });
  });

  it('leaves the other pages of the site alone', () => {
    const stored = { site: { '/one': ['a'] } };

    assert.deepEqual(writeCollapsed(stored, 'site', '/two', ['b']), { site: { '/one': ['a'], '/two': ['b'] } });
  });

  it('leaves the other sites alone', () => {
    const stored = { one: { '/p': ['a'] } };

    assert.deepEqual(writeCollapsed(stored, 'two', '/p', ['b']), { one: { '/p': ['a'] }, two: { '/p': ['b'] } });
  });

  it('does not mutate what it was given', () => {
    const stored = { site: { '/one': ['a'] } };

    writeCollapsed(stored, 'site', '/two', ['b']);
    assert.deepEqual(stored, { site: { '/one': ['a'] } });
  });

  it('drops a page whose last thread was expanded', () => {
    const stored = { site: { '/one': ['a'], '/two': ['b'] } };

    assert.deepEqual(writeCollapsed(stored, 'site', '/one', []), { site: { '/two': ['b'] } });
  });

  it('drops the site once its last page goes', () => {
    const stored = { site: { '/one': ['a'] }, other: { '/p': ['b'] } };

    assert.deepEqual(writeCollapsed(stored, 'site', '/one', []), { other: { '/p': ['b'] } });
  });

  it('stores nothing at all instead of an empty husk', () => {
    assert.deepEqual(writeCollapsed({}, 'site', '/one', []), {});
  });

  it('replaces the ids for a page instead of appending to them', () => {
    const stored = { site: { '/one': ['a', 'b'] } };

    assert.deepEqual(writeCollapsed(stored, 'site', '/one', ['c']), { site: { '/one': ['c'] } });
  });
});

describe('replies a folded thread hides', () => {
  it('counts the replies at every depth', () => {
    const childComments = { a: ['b', 'c'], b: ['d'], d: ['e'], x: ['y'] };
    assert.equal(countReplies(childComments, 'a'), 4);
    assert.equal(countReplies(childComments, 'b'), 2);
  });

  it('counts none for a comment without replies', () => {
    assert.equal(countReplies({ a: ['b'] }, 'b'), 0);
    assert.equal(countReplies({}, 'a'), 0);
  });

  it('counts a reply the state holds twice once, and stops at a loop', () => {
    assert.equal(countReplies({ a: ['b', 'b'], b: ['a'] }, 'a'), 1);
  });
});
