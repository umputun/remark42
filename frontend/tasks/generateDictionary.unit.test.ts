import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import { extractMessages } from './extract-messages.ts';
import { englishFrom, updated } from './generateDictionary.ts';

const frames =
  `{ id: 'user.comments', defaultMessage: 'Comments' }, { id: 'profile.title', defaultMessage: 'Profile' }`;
const extract = (text: string) => extractMessages([{ path: 'app/a.ts', text }]);

describe('englishFrom', () => {
  it('gives the texts of the source', () => {
    assert.deepEqual(englishFrom(extract(frames), { 'user.comments': 'Old' }, false), {
      english: { 'user.comments': 'Comments', 'profile.title': 'Profile' },
      errors: [],
    });
  });

  it('stops at a message it cannot read, and does not take it for one that is gone', () => {
    const { errors } = englishFrom(extract(`${frames}, { id: 'a', defaultMessage: 'b' + c }`), { a: 'b' }, false);
    assert.equal(errors.length, 1);
    assert.match(errors[0], /^app\/a\.ts: 3 message definitions but 2 could be read/);
  });

  it('stops at a message that is gone from the source until the removal is confirmed', () => {
    const { errors } = englishFrom(extract(frames), { gone: 'Gone' }, false);
    assert.equal(errors.length, 1);
    assert.match(errors[0], /^1 of the 1 messages in en\.json are no longer in the source: gone\./);
    assert.deepEqual(englishFrom(extract(frames), { gone: 'Gone' }, true).errors, []);
  });

  it('stops when a frame has lost its name, confirmed or not', () => {
    const { errors } = englishFrom(extract(`{ id: 'user.comments', defaultMessage: 'Comments' }`), {}, true);
    assert.equal(errors.length, 1);
    assert.match(errors[0], /^profile\.title no longer in the source/);
  });
});

describe('updated', () => {
  it('keeps translations, fills the rest with English, and drops what English no longer has', () => {
    const catalogue = updated({ b: 'Б', gone: 'Нет', empty: '' }, { b: 'B', a: 'A', empty: 'Empty' });
    assert.deepEqual(Object.entries(catalogue), [['a', 'A'], ['b', 'Б'], ['empty', 'Empty']]);
  });
});
