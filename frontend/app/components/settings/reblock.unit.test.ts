import { test } from 'node:test';
import assert from 'node:assert/strict';

import { reblock } from './reblock.ts';

const now = new Date('2026-12-13T10:00:00Z');

test('a temporary block is given back for the time it had left', () => {
  assert.deepEqual(reblock('2026-12-14T10:00:00Z', now), { ttl: '1440m', until: new Date('2026-12-14T10:00:00Z') });
  assert.deepEqual(
    reblock('2026-12-13T10:00:30Z', now),
    { ttl: '1m', until: new Date('2026-12-13T10:00:30Z') },
    'part of a minute counts as one',
  );
});

test('a permanent block is given back as permanent', () => {
  assert.deepEqual(reblock('2126-12-13T10:00:00Z', now), {
    ttl: 'permanently',
    until: new Date('2126-12-13T10:00:00Z'),
  });
});

test('a block that ended meanwhile is given back for a minute', () => {
  assert.deepEqual(reblock('2026-12-13T09:59:00Z', now), { ttl: '1m', until: new Date('2026-12-13T10:01:00Z') });
});

test('a time that cannot be read makes a permanent block, which the question names', () => {
  assert.deepEqual(reblock('not a time', now), { ttl: 'permanently', until: new Date('2126-12-13T10:00:00Z') });
});
