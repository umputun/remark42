import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

// first, so the modules after it find a browser to read as they load
import '../tests/browser-globals.ts';
import type { Comment, User } from '../common/types.ts';
import { change } from './state.ts';
import {
  compareTimes,
  isNewComment,
  isNewSince,
  lastVisitOf,
  MAX_VISITS,
  normalizeVisits,
  noteReader,
  type Visit,
  withVisit,
} from './visits.ts';

const page = 'https://example.com/post/';

const readers = new Set(['reader']);
const nobody = new Set<string>();
const comment = (time: string, fields: Partial<Comment> = {}) =>
  ({ id: 'c', time, user: { id: 'author' }, ...fields }) as Comment;

describe('compareTimes', () => {
  it('orders times the way the server wrote them', () => {
    assert.ok(compareTimes('2026-12-13T10:00:00Z', '2026-12-13T10:00:01Z') < 0);
    assert.ok(compareTimes('2026-12-13T10:00:01Z', '2026-12-13T10:00:00Z') > 0);
    assert.equal(compareTimes('2026-12-13T10:00:00Z', '2026-12-13T10:00:00Z'), 0);
  });

  // a Date keeps milliseconds, and two comments can be posted within one
  it('tells apart two times within one millisecond', () => {
    assert.ok(compareTimes('2026-12-13T10:00:00.123456Z', '2026-12-13T10:00:00.1234561Z') < 0);
    assert.ok(compareTimes('2026-12-13T10:00:00.1234567Z', '2026-12-13T10:00:00.123456Z') > 0);
  });

  // the server drops the trailing zeros of the fraction, so the strings cannot be compared as they are
  it('compares fractions of different lengths by their value', () => {
    assert.ok(compareTimes('2026-12-13T10:00:00.5Z', '2026-12-13T10:00:00.45Z') > 0);
    assert.equal(compareTimes('2026-12-13T10:00:00.5Z', '2026-12-13T10:00:00.500Z'), 0);
    assert.equal(compareTimes('2026-12-13T10:00:00Z', '2026-12-13T10:00:00.000000000Z'), 0);
  });

  // the server writes its own zone, which moves when it switches to summer time
  it('compares times written in different zones by the instant', () => {
    assert.equal(compareTimes('2026-12-13T11:00:00+01:00', '2026-12-13T10:00:00Z'), 0);
    assert.ok(compareTimes('2026-03-29T03:00:00.1+02:00', '2026-03-29T01:59:59.9+01:00') > 0);
  });

  // what the server sends for a post with no comment yet
  it('takes the zero time as earlier than any comment', () => {
    assert.ok(compareTimes('0001-01-01T00:00:00Z', '2026-12-13T10:00:00Z') < 0);
  });

  it('gives NaN for anything that is not a time of the server', () => {
    assert.ok(Number.isNaN(compareTimes('', '2026-12-13T10:00:00Z')));
    assert.ok(Number.isNaN(compareTimes('2026-12-13T10:00:00Z', 'yesterday')));
    assert.ok(Number.isNaN(compareTimes('2026-12-13 10:00:00', '2026-12-13T10:00:00Z')));
  });
});

describe('isNewSince', () => {
  const since = '2026-12-13T10:00:00.5Z';

  it('marks a comment posted after the last visit', () => {
    assert.equal(isNewSince(comment('2026-12-13T10:00:00.6Z'), since, readers), true);
    assert.equal(isNewSince(comment('2026-12-13T10:00:00.6Z'), since, nobody), true);
  });

  it('leaves the comment the last visit ended on, and the ones before it', () => {
    assert.equal(isNewSince(comment(since), since, readers), false);
    assert.equal(isNewSince(comment('2026-12-13T09:00:00Z'), since, readers), false);
  });

  it('marks nothing on the first visit', () => {
    assert.equal(isNewSince(comment('2026-12-13T10:00:00.6Z'), null, readers), false);
  });

  it("leaves the reader's own comment", () => {
    const own = comment('2026-12-13T11:00:00Z', { user: { id: 'reader' } as User });

    assert.equal(isNewSince(own, since, readers), false);
  });

  it('leaves a comment held for approval, which the newest time of the post leaves out', () => {
    assert.equal(isNewSince(comment('2026-12-13T11:00:00Z', { pendingApproval: true }), since, readers), false);
  });

  it('leaves a deleted comment and the line of a hidden author', () => {
    assert.equal(isNewSince(comment('2026-12-13T11:00:00Z', { delete: true }), since, readers), false);
    assert.equal(isNewSince(comment('2026-12-13T11:00:00Z', { hidden: true }), since, readers), false);
  });

  it('marks every comment after a visit to a post that had none', () => {
    assert.equal(isNewSince(comment('2026-12-13T11:00:00Z'), '0001-01-01T00:00:00Z', readers), true);
  });

  it('marks nothing against a stored value that is not a time', () => {
    assert.equal(isNewSince(comment('2026-12-13T11:00:00Z'), 'junk', readers), false);
  });
});

describe('isNewComment', () => {
  // a reader who posts and then signs out, here or in another frame, still wrote those comments
  it('leaves the comments of a reader the widget showed before they signed out', () => {
    const own = comment('2026-12-13T11:00:00Z', { user: { id: 'signed-out' } as User });
    const other = comment('2026-12-13T11:00:00Z');
    noteReader({ id: 'signed-out' } as User);
    change((s) => {
      s.lastVisit = '2026-12-13T10:00:00Z';
      s.user = null;
    });

    assert.equal(isNewComment(own), false);
    assert.equal(isNewComment(other), true);
  });
});

describe('normalizeVisits', () => {
  it('keeps a list of visits', () => {
    const stored: Visit[] = [['remark', page, '2026-12-13T10:00:00Z']];

    assert.deepEqual(normalizeVisits(stored), stored);
  });

  it('reads anything but a list as no visit', () => {
    assert.deepEqual(normalizeVisits(null), []);
    assert.deepEqual(normalizeVisits({ remark: { [page]: '2026-12-13T10:00:00Z' } }), []);
    assert.deepEqual(normalizeVisits('x'), []);
  });

  it('drops the entries that are not visits', () => {
    const good: Visit = ['remark', page, '2026-12-13T10:00:00Z'];

    assert.deepEqual(normalizeVisits([good, null, ['remark', page], ['remark', page, 5], 'x', good]), [good, good]);
  });
});

describe('lastVisitOf', () => {
  const visits: Visit[] = [
    ['remark', page, '2026-12-13T10:00:00Z'],
    ['other', page, '2026-12-13T11:00:00Z'],
  ];

  it('finds the visit to the page on the site', () => {
    assert.equal(lastVisitOf(visits, 'remark', page), '2026-12-13T10:00:00Z');
    assert.equal(lastVisitOf(visits, 'other', page), '2026-12-13T11:00:00Z');
  });

  it('finds none for a page the reader has not opened', () => {
    assert.equal(lastVisitOf(visits, 'remark', 'https://example.com/other/'), null);
    assert.equal(lastVisitOf([], 'remark', page), null);
  });
});

describe('withVisit', () => {
  it('adds the first visit to a page as the latest', () => {
    const before: Visit[] = [['remark', 'https://example.com/a/', '2026-12-13T09:00:00Z']];

    assert.deepEqual(withVisit(before, 'remark', page, '2026-12-13T10:00:00Z'), [
      ['remark', 'https://example.com/a/', '2026-12-13T09:00:00Z'],
      ['remark', page, '2026-12-13T10:00:00Z'],
    ]);
  });

  it('moves a page visited again to the end, with the later time', () => {
    const before: Visit[] = [
      ['remark', page, '2026-12-13T09:00:00Z'],
      ['remark', 'https://example.com/a/', '2026-12-13T09:30:00Z'],
    ];

    assert.deepEqual(withVisit(before, 'remark', page, '2026-12-13T10:00:00Z'), [
      ['remark', 'https://example.com/a/', '2026-12-13T09:30:00Z'],
      ['remark', page, '2026-12-13T10:00:00Z'],
    ]);
  });

  // an older answer landing after a newer one must not bring back comments already read
  it('keeps the later time when an earlier one comes after it', () => {
    const before: Visit[] = [['remark', page, '2026-12-13T10:00:00Z']];

    assert.deepEqual(withVisit(before, 'remark', page, '2026-12-13T09:00:00Z'), [
      ['remark', page, '2026-12-13T10:00:00Z'],
    ]);
  });

  it('replaces a kept value that is not a time', () => {
    const before: Visit[] = [['remark', page, 'junk']];

    assert.deepEqual(withVisit(before, 'remark', page, '2026-12-13T10:00:00Z'), [
      ['remark', page, '2026-12-13T10:00:00Z'],
    ]);
  });

  it('keeps the same page on another site apart', () => {
    const before: Visit[] = [['other', page, '2026-12-13T12:00:00Z']];

    assert.deepEqual(withVisit(before, 'remark', page, '2026-12-13T10:00:00Z'), [
      ['other', page, '2026-12-13T12:00:00Z'],
      ['remark', page, '2026-12-13T10:00:00Z'],
    ]);
  });

  it(`forgets the oldest pages past ${MAX_VISITS}`, () => {
    const before: Visit[] = Array.from(
      { length: MAX_VISITS },
      (_, i) => ['remark', `https://example.com/${i}/`, '2026-12-13T10:00:00Z'],
    );

    const after = withVisit(before, 'remark', page, '2026-12-13T11:00:00Z');

    assert.equal(after.length, MAX_VISITS);
    assert.equal(lastVisitOf(after, 'remark', 'https://example.com/0/'), null);
    assert.equal(lastVisitOf(after, 'remark', 'https://example.com/1/'), '2026-12-13T10:00:00Z');
    assert.equal(lastVisitOf(after, 'remark', page), '2026-12-13T11:00:00Z');
  });
});
