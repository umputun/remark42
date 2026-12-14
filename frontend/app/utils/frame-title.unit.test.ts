import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { describe, it } from 'node:test';

import { FRAME_NAMES } from '../common/frame-names.ts';
import { frameTitle } from './frame-title.ts';
import { resolveLocale } from './getLocale.ts';

const supportedLocales: string[] = JSON.parse(
  readFileSync(new URL('../../tasks/supportedLocales.json', import.meta.url), 'utf8'),
);

describe('frameTitle', () => {
  it('names the comments and the profile frame in the locale the page set', () => {
    assert.equal(frameTitle('ru', false), 'Комментарии | Remark42');
    assert.equal(frameTitle('ru', true), 'Профиль | Remark42');
  });

  it('finds a catalogue the way the frame does: by any case and by the legacy codes', () => {
    assert.equal(frameTitle('ZH-TW', false), '留言 | Remark42');
    assert.equal(frameTitle('pt-br', true), 'Perfil | Remark42');
    assert.equal(frameTitle('ua', false), 'Коментарі | Remark42');
    assert.equal(frameTitle('bp', false), 'Comentários | Remark42');
  });

  it('gives English without a locale and for one with no catalogue', () => {
    assert.equal(frameTitle(undefined, false), 'Comments | Remark42');
    assert.equal(frameTitle('', true), 'Profile | Remark42');
    assert.equal(frameTitle('xx', false), 'Comments | Remark42');
    assert.equal(frameTitle('constructor', true), 'Profile | Remark42');
  });

  it('finds the catalogue resolveLocale finds for every locale, however the page spells it', () => {
    const spellings = supportedLocales.flatMap((name) => [name, name.toUpperCase(), name.toLowerCase()]);
    for (const locale of [...spellings, 'ua', 'UA', 'bp', 'Bp', 'xx', 'uK', 'hasOwnProperty']) {
      const resolved = resolveLocale(locale);
      const names = supportedLocales.includes(resolved) ? FRAME_NAMES[resolved.toLowerCase()] : FRAME_NAMES.en;
      assert.equal(frameTitle(locale, false), `${names[0]} | Remark42`, locale);
      assert.equal(frameTitle(locale, true), `${names[1]} | Remark42`, locale);
    }
  });

  it('reads a locale given as another value the way the frame reads it from its address, as a string', () => {
    assert.equal(frameTitle(['ru'], false), 'Комментарии | Remark42');
    assert.equal(frameTitle(null, true), 'Profile | Remark42');
  });
});
