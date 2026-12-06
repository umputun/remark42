import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { describe, it } from 'node:test';

import { declarations, stylesheets, withoutComments } from '../tests/stylesheets.ts';

const source = (path: string) => readFileSync(new URL(`../${path}`, import.meta.url), 'utf8');

// the variables a script sets on an element, which no stylesheet declares. Each is checked both
// ways below: the stylesheet still reads it, and the script still sets it
const SET_BY_SCRIPT = [
  {
    stylesheet: 'components/comment/raw-content.css',
    script: 'common/sized-images.ts',
    names: ['--width', '--height'],
  },
];

/**
 * The variables a stylesheet declares, as `--name: value` or as an `@property --name` rule. A rule
 * counts only when a browser takes it: it gives `syntax` and `inherits`, and an `initial-value`
 * unless the syntax is `'*'`. A browser drops any other, and a var() of its name has no value.
 */
export function declaredIn(css: string): Set<string> {
  const registered = Array.from(withoutComments(css).matchAll(/@property\s+(--[\w-]+)\s*\{([^}]*)\}/g))
    .filter(([, , body]) => {
      const given = new Map(declarations(`${body};`).map(({ property, value }) => [property, value]));
      const universal = /^(['"])\*\1$/.test(given.get('syntax') ?? '');

      return given.has('syntax') && given.has('inherits') && (universal || given.has('initial-value'));
    })
    .map(([, name]) => name);

  return new Set([...declarations(css).map(({ property }) => property), ...registered]);
}

/**
 * The variables a stylesheet reads through var() that are declared neither in it nor in
 * `declared`. var() of an undeclared name is no error to a browser: the declaration that reads it
 * is dropped, or takes the fallback, without a word.
 */
export function undeclared(css: string, declared: Set<string>): string[] {
  const own = declaredIn(css);
  const read = Array.from(withoutComments(css).matchAll(/var\(\s*(--[\w-]+)/g), ([, name]) => name);

  return Array.from(new Set(read)).filter((name) => !own.has(name) && !declared.has(name));
}

describe('variables in the stylesheets', () => {
  it('finds a variable that is read and declared nowhere', () => {
    const css = `
      .a { --local: 1px; margin: var(--local) var(--shared); }
      .b { color: var(--colour-tex); width: calc(var( --missing ) * 2); height: var(--missing, 3px); }
      /* .c { color: var(--commented-out); } */
      @property --no-initial { syntax: '<color>'; inherits: false; }
      @property --no-inherits { syntax: '*'; initial-value: 1px; }
      .d { color: var(--no-initial); margin: var(--no-inherits); }
    `;
    assert.deepEqual(undeclared(css, new Set(['--shared', '--colour-text'])), [
      '--colour-tex',
      '--missing',
      '--no-initial',
      '--no-inherits',
    ]);
  });

  it('accepts a variable declared in the stylesheet itself or among the shared ones', () => {
    const css = `
      .a { --local: 1px; &:hover { margin: var(--local) var(--shared); } }
      @property --registered { syntax: '<length>'; inherits: false; initial-value: 0px; }
      @property --anything { syntax: "*"; inherits: true }
      .b { width: var(--registered); height: var(--anything); }
      .c { --_gap: 4px; --2x: 8px; gap: var(--_gap) var(--2x); }
    `;
    assert.deepEqual(undeclared(css, new Set(['--shared'])), []);
  });

  it('are declared, each in its own stylesheet or in custom-properties.css', () => {
    const sheets = stylesheets();
    const shared = declaredIn(source('styles/custom-properties.css'));
    assert.ok(sheets.length > 0, 'no stylesheet found under app/');
    assert.ok(shared.size > 0, 'custom-properties.css declares nothing');

    for (const { path, css } of sheets) {
      const allowed = SET_BY_SCRIPT.filter(({ stylesheet }) => stylesheet === path).flatMap(({ names }) => names);
      assert.deepEqual(
        undeclared(css, shared).filter((name) => !allowed.includes(name)),
        [],
        `${path} reads a variable nothing declares`,
      );
    }
  });

  for (const { stylesheet, script, names } of SET_BY_SCRIPT) {
    it(`leaves ${names.join(' and ')} of ${stylesheet} to ${script}`, () => {
      const css = withoutComments(source(stylesheet));
      const code = source(script);
      for (const name of names) {
        assert.ok(css.includes(`var(${name})`), `${stylesheet} no longer reads ${name}`);
        assert.ok(code.includes(`setProperty('${name}'`), `${script} no longer sets ${name}`);
      }
    });
  }
});
