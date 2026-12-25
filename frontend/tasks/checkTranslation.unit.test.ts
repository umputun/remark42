import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import { frameNameErrors, keyErrors, valueErrors } from './checkTranslation.ts';
import { extractMessages } from './extract-messages.ts';
import { frameNamesSource } from './translations.ts';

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
    assert.match(errors[0], /"a\.time" in "ru" has braces the widget cannot resolve: .* are \{day\}, \{time\}\./);
    assert.match(errors[1], /"a\.link" in "ru" has markup the widget cannot resolve/);
  });

  it('reports an English string that is broken itself, and not its translations', () => {
    const errors = valueErrors({
      en: { 'a.count': 'Comments: {count', 'a.link': 'See <a>this', 'a.time': 'at {time}' },
      ru: { 'a.count': 'Комментариев: {count}', 'a.link': 'Смотри <a>это</a>', 'a.time': 'в {time}' },
    });

    assert.equal(errors.length, 2);
    assert.match(errors[0], /"a\.count" in "en" has braces the widget cannot resolve/);
    assert.match(errors[1], /"a\.link" in "en" has markup the widget cannot resolve/);
  });

  it('reports a placeholder named like a property every object has', () => {
    const errors = valueErrors({ en: { 'a.time': 'at {time}' }, ru: { 'a.time': 'в {constructor}' } });

    assert.equal(errors.length, 1);
  });

  it('reports braces that are not a placeholder: one left open, and a plural', () => {
    const errors = valueErrors({
      en: { 'a.time': 'at {time}', 'b.count': '{n} comments' },
      ru: { 'a.time': 'в {time', 'b.count': '{n, plural, one {# комментарий} other {# комментариев}}' },
    });

    assert.equal(errors.length, 2);
    assert.match(errors[0], /"a\.time" in "ru" has braces the widget cannot resolve/);
    assert.match(errors[1], /"b\.count" in "ru" has braces the widget cannot resolve/);
  });
});

describe('frameNameErrors', () => {
  const extraction = extract(
    `{ id: 'user.comments', defaultMessage: 'Comments' }, { id: 'profile.title', defaultMessage: 'Profile' }`,
  );
  const catalogues = {
    en: { 'user.comments': 'Comments', 'profile.title': 'Profile' },
    ru: { 'user.comments': 'Комментарии', 'profile.title': 'Профиль' },
    'pt-BR': { 'user.comments': 'Comentários' },
  };

  it('passes when the table is the one the catalogues give', () => {
    assert.deepEqual(frameNameErrors(extraction, catalogues, frameNamesSource(catalogues)), []);
  });

  it('writes a locale missing a frame name with the English one', () => {
    assert.match(frameNamesSource(catalogues), /^ {2}'pt-br': \['Comentários', 'Profile'\],$/m);
  });

  it('reports a table that a catalogue no longer matches', () => {
    const written = frameNamesSource(catalogues);
    const changed = { ...catalogues, ru: { ...catalogues.ru, 'user.comments': 'Отзывы' } };
    const errors = frameNameErrors(extraction, changed, written);
    assert.equal(errors.length, 1);
    assert.match(errors[0], /does not match the catalogues/);
  });

  it('reports a frame name whose message is gone from the source', () => {
    const errors = frameNameErrors(
      extract(`{ id: 'user.comments', defaultMessage: 'Comments' }`),
      catalogues,
      frameNamesSource(catalogues),
    );
    assert.deepEqual(errors, [
      '"profile.title" names a frame in app/common/frame-names.ts but is no longer in the source.',
    ]);
  });

  it('reports a frame name whose message is gone from every catalogue, without the table', () => {
    const en = { 'user.comments': 'Comments' };
    const errors = frameNameErrors(extract(`{ id: 'user.comments', defaultMessage: 'Comments' }`), { en }, '');
    assert.deepEqual(errors, [
      '"profile.title" names a frame in app/common/frame-names.ts but is no longer in the source.',
    ]);
  });

  it('writes a line break in a name as an escape, so the string stays on one line', () => {
    const source = frameNamesSource({ en: { 'user.comments': 'Comments\nhere', 'profile.title': 'Pro"file' } });
    assert.match(source, /^ {2}en: \['Comments\\nhere', 'Pro"file'\],$/m);
  });

  it('quotes a name holding an apostrophe so that it stays one string', () => {
    const source = frameNamesSource({ en: { 'user.comments': "Readers' notes", 'profile.title': 'Profile' } });
    assert.match(source, /^ {2}en: \["Readers' notes", 'Profile'\],$/m);
  });
});
