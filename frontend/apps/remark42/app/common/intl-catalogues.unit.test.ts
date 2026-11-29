import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';

import { createIntl } from './intl.ts';

const localesDir = join(import.meta.dirname!, '..', '..', '..', '..', '..', 'backend', 'app', 'webassets', 'assets');
const supportedLocales: string[] = JSON.parse(
  readFileSync(join(import.meta.dirname!, '..', '..', 'tasks', 'supportedLocales.json'), 'utf8'),
);
const catalogues = readdirSync(localesDir)
  .filter((file) => supportedLocales.includes(file.replace('.json', '')))
  .map((file): [string, Record<string, string>] => [
    file.replace('.json', ''),
    JSON.parse(readFileSync(join(localesDir, file), 'utf8')),
  ]);

const richText = [
  { id: 'root.powered-by', defaultMessage: 'Powered by <a>Remark42</a>' },
  { id: 'commentForm.notice-about-styling', defaultMessage: '<a>Markdown</a> can be used for formatting' },
];

// only the handled tag is stripped; a self-closing tag stays, as the binding keeps it
const withoutTags = (message: string) => message.replace(/<\/?a>/g, '');

test('every supported locale has a catalogue to check', () => {
  assert.equal(catalogues.length, supportedLocales.length);
});

// reads the real files, so a malformed entry added to any locale later fails here: the binding
// falls back to English on one, and the assertion below expects the locale's own words.
// structural validation of every other value is tasks/checkTranslation.ts's job
for (const [locale, messages] of catalogues) {
  test(`${locale} renders its own words in its rich-text messages`, () => {
    const intl = createIntl(locale, messages);

    for (const descriptor of richText) {
      const rendered = ([] as unknown[])
        .concat(intl.formatMessage(descriptor, { a: (chunk: string) => chunk }) as never)
        .join('');
      // an empty entry counts as missing, matching the binding
      const translated = messages[descriptor.id] || undefined;

      assert.equal(rendered, withoutTags(translated ?? descriptor.defaultMessage));
    }
  });
}

test('formats dates and times in the widget locale, not always in English', () => {
  const at = new Date(2026, 0, 2, 15, 4);

  assert.notEqual(createIntl('ru', {}).formatDate(at), createIntl('en', {}).formatDate(at));
  assert.notEqual(createIntl('ru', {}).formatTime(at), createIntl('en', {}).formatTime(at));
});
