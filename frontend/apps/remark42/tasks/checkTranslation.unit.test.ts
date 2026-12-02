import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import { keyErrors, valueErrors } from './checkTranslation.ts';
import { extractMessages } from './extract-messages.ts';

const extract = (text: string) => extractMessages([{ path: 'app/a.ts', text }]);

describe('keyErrors', () => {
  it('passes when the source and every catalogue have the same keys', () => {
    const extraction = extract(`{ id: 'a.x', defaultMessage: 'X' }`);
    assert.deepEqual(keyErrors(extraction, { en: { 'a.x': 'X' }, ru: { 'a.x': 'Икс' } }), []);
  });

  it('reports a message removed from the source once, not once per catalogue', () => {
    const extraction = extract(`{ id: 'a.x', defaultMessage: 'X' }`);
    const errors = keyErrors(extraction, {
      en: { 'a.x': 'X', 'a.gone': 'Gone' },
      ru: { 'a.x': 'Икс', 'a.gone': 'Нет' },
      fr: { 'a.x': 'X', 'a.gone': 'Parti' },
    });

    assert.equal(errors.length, 1);
    assert.match(errors[0], /^a\.gone is in en\.json but no longer in the source/);
  });

  it('reports only the extraction error for a definition it cannot read', () => {
    const extraction = extract('{ id: `a.x`, defaultMessage: `Hello ${name}` }');
    const errors = keyErrors(extraction, { en: { 'a.x': 'Hello' }, ru: { 'a.x': 'Привет' } });

    assert.equal(extraction.errors.length, 1);
    assert.deepEqual(errors, extraction.errors);
  });

  it('reports a key of one catalogue that the source does not have', () => {
    const extraction = extract(`{ id: 'a.x', defaultMessage: 'X' }`);
    const errors = keyErrors(extraction, { en: { 'a.x': 'X' }, ru: { 'a.x': 'Икс', 'a.stray': 'Лишний' } });

    assert.equal(errors.length, 1);
    assert.match(errors[0], /^"a\.stray" key not found in "ru" locale dict/);
  });

  it('reports a message of the source that en.json lacks', () => {
    const extraction = extract(`{ id: 'a.x', defaultMessage: 'X' }, { id: 'a.new', defaultMessage: 'New' }`);
    const errors = keyErrors(extraction, { en: { 'a.x': 'X' }, ru: { 'a.x': 'Икс' } });

    assert.equal(errors.length, 1);
    assert.match(errors[0], /^"a\.new" was extracted from the source but is missing from the "en" locale dict/);
  });
});

describe('valueErrors', () => {
  it('reports a placeholder and markup the English string does not have', () => {
    const errors = valueErrors({
      en: { 'a.time': '{day} at {time}', 'a.link': 'See <a>this</a>' },
      ru: { 'a.time': '{day} в {tme}', 'a.link': 'Смотри <b>это</b>' },
    });

    assert.equal(errors.length, 2);
    assert.match(errors[0], /"a\.time" in "ru" uses \{tme\}/);
    assert.match(errors[1], /"a\.link" in "ru" has markup the widget cannot resolve/);
  });
});
