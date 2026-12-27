import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import { countCharacters, cutToLimit } from './text-limit.ts';

describe('the limit on the length of a comment', () => {
  it('counts an emoji once', () => {
    assert.equal(countCharacters('ab😀'), 3);
  });

  it('keeps a text up to the limit', () => {
    assert.equal(cutToLimit('a😀b', 3), 'a😀b');
  });

  it('cuts a longer text between characters, never inside one', () => {
    assert.equal(cutToLimit('abcd', 3), 'abc');
    assert.equal(cutToLimit('ab😀😀', 3), 'ab😀');
  });
});
