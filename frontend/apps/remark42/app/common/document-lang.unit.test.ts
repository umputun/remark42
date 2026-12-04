import { test } from 'node:test';
import assert from 'node:assert/strict';

import { getDocumentLang } from './document-lang.ts';

for (const locale of ['en', 'ru', 'de', 'ar', 'he', 'uk', 'pt-BR']) {
  test(`keeps ${locale}`, () => {
    assert.equal(getDocumentLang(locale), locale);
  });
}

for (const [locale, lang] of [['zh-tw', 'zh-TW']]) {
  test(`writes the catalogue ${locale} as the language tag ${lang}`, () => {
    assert.equal(getDocumentLang(locale), lang);
  });
}
