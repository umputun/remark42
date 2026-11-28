import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import { getLocale, resolveLocale } from './getLocale.ts';

describe('resolveLocale', () => {
  it('takes the codes the widget used before standard tags as those tags', () => {
    assert.equal(resolveLocale('ua'), 'uk');
    assert.equal(resolveLocale('bp'), 'pt-BR');
  });

  it('keeps a standard tag as it is', () => {
    for (const locale of ['uk', 'pt-BR', 'en', 'ru', 'zh-tw']) {
      assert.equal(resolveLocale(locale), locale);
    }
  });

  it('takes no name from the prototype of the alias table', () => {
    assert.equal(resolveLocale('constructor'), 'constructor');
    assert.equal(resolveLocale('toString'), 'toString');
  });

  it('is English when the page sets none', () => {
    assert.equal(resolveLocale(undefined), 'en');
    assert.equal(resolveLocale(''), 'en');
  });
});

describe('getLocale', () => {
  it('resolves the locale of a configuration', () => {
    assert.equal(getLocale({ locale: 'bp' }), 'pt-BR');
    assert.equal(getLocale({}), 'en');
  });
});
