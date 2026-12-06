import { test } from 'node:test';
import assert from 'node:assert/strict';

import { getDirection } from './direction.ts';

for (const locale of ['ar', 'fa', 'he']) {
  test(`treats ${locale} as rtl`, () => {
    assert.equal(getDirection(locale), 'rtl');
  });
}

for (const locale of ['en', 'ru', 'de', 'zh-tw']) {
  test(`treats ${locale} as ltr`, () => {
    assert.equal(getDirection(locale), 'ltr');
  });
}

test('defaults an unknown locale to ltr', () => {
  assert.equal(getDirection('xx'), 'ltr');
});
