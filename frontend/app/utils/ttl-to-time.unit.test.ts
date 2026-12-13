import { test } from 'node:test';
import assert from 'node:assert/strict';

import { ttlToTime } from './ttl-to-time.ts';

test('a block of any number of minutes ends that many minutes from now', () => {
  const before = Date.now();
  const end = new Date(ttlToTime('90m')).getTime();
  assert.ok(end >= before + 90 * 60_000 && end <= Date.now() + 90 * 60_000);
});
