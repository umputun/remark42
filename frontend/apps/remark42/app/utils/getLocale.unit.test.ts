import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { describe, it } from 'node:test';

import { getLocale, resolveLocale } from './getLocale.ts';

const supportedLocales: string[] = JSON.parse(
  readFileSync(new URL('../../tasks/supportedLocales.json', import.meta.url), 'utf8')
);

describe('resolveLocale', () => {
  it('takes the codes the widget used before standard tags as those tags', () => {
    assert.equal(resolveLocale('ua'), 'uk');
    assert.equal(resolveLocale('bp'), 'pt-BR');
  });

  it('takes those codes in any case', () => {
    assert.equal(resolveLocale('UA'), 'uk');
    assert.equal(resolveLocale('Bp'), 'pt-BR');
  });

  it('keeps a standard tag as it is', () => {
    for (const locale of ['uk', 'pt-BR', 'en', 'ru', 'zh-tw']) {
      assert.equal(resolveLocale(locale), locale);
    }
  });

  it('spells a tag in another case as its catalogue is named', () => {
    assert.equal(resolveLocale('pt-br'), 'pt-BR');
    assert.equal(resolveLocale('PT-BR'), 'pt-BR');
    assert.equal(resolveLocale('zh-TW'), 'zh-tw');
    assert.equal(resolveLocale('ZH-TW'), 'zh-tw');
    assert.equal(resolveLocale('DE'), 'de');
  });

  it('finds every catalogue whatever the case it is given in', () => {
    for (const name of supportedLocales) {
      assert.equal(resolveLocale(name.toUpperCase()), name);
      assert.equal(resolveLocale(name.toLowerCase()), name);
    }
  });

  it('keeps a locale it has no catalogue for as it is', () => {
    assert.equal(resolveLocale('de-AT'), 'de-AT');
    assert.equal(resolveLocale('Xx'), 'Xx');
    // the K is the Kelvin sign, U+212A, which full Unicode lowercasing turns into k
    assert.equal(resolveLocale('u\u212A'), 'u\u212A');
  });

  it('takes no name from the prototype of the alias table', () => {
    assert.equal(resolveLocale('constructor'), 'constructor');
    assert.equal(resolveLocale('toString'), 'toString');
    assert.equal(resolveLocale('__proto__'), '__proto__');
  });

  it('is English when the page sets none', () => {
    assert.equal(resolveLocale(undefined), 'en');
    assert.equal(resolveLocale(''), 'en');
  });
});

describe('getLocale', () => {
  it('resolves the locale of a configuration', () => {
    assert.equal(getLocale({ locale: 'bp' }), 'pt-BR');
    assert.equal(getLocale({ locale: 'PT-br' }), 'pt-BR');
    assert.equal(getLocale({}), 'en');
  });
});
