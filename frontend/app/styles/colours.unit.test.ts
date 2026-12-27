import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import { argumentsOf, bare, declarations, stylesheets } from '../tests/stylesheets.ts';

// what `color` may be besides a variable, in lower case. The last one is of the reader's own theme in forced colors
const KEYWORDS = ['transparent', 'inherit', 'currentcolor', 'none', '-webkit-focus-ring-color', 'highlighttext'];

const HEX = /#[0-9a-f]{3,8}\b/i;
const COLOUR_FUNCTION = /rgba?|hsla?|hwb|lab|lch|oklab|oklch|color/;

// a hex colour, or a colour function with no variable among its arguments, at any depth. A
// colour derived from the current one (`rgb(from currentcolor r g b / 50%)`) writes none
const literal = (value: string) =>
  HEX.test(value) ||
  argumentsOf(value, COLOUR_FUNCTION).some((args) => !args.includes('var(') && !/\bfrom\s+currentcolor\b/i.test(args));

/**
 * The declarations that give a colour by value. A colour is written once, as a variable in
 * custom-properties.css, where the dark theme can change it; anywhere else it is read through
 * var(). So outside the declaration of a variable no value holds a hex colour or a colour
 * function of plain numbers, and `color` is built from a variable, is one of the keywords above or
 * is a function, which the check before has looked into, as stylelint's rule did.
 * A variable is declared by `--name: value` or by the `initial-value` of an `@property` rule.
 */
export function literalColours(css: string): string[] {
  return declarations(css)
    .filter(({ property, value }) => {
      if (property.startsWith('--') || property === 'initial-value') {
        return false;
      }
      const plain = bare(value);
      if (literal(plain)) {
        return true;
      }

      return property === 'color' && !plain.includes('(') && !KEYWORDS.includes(plain.toLowerCase());
    })
    .map(({ property, value }) => `${property}: ${value}`);
}

describe('colours in the stylesheets', () => {
  it('finds a colour given by value, in any property and at any depth', () => {
    const css = `
      .a { color: red; }
      .b { border: 1px solid #0aa; &:hover { background-color: rgb(0 0 0 / 50%); } }
      .c { box-shadow: 0 0 2px hsla(0, 0%, 0%, 0.2) }
      .d { color: red !important; outline-color: #FFF !important; }
      .e { background: rgb(calc(10 * 2) 0 0); outline-color: lab(calc(50%) 0 0); }
      .f { color: color(display-p3 1 0 0); }
    `;
    assert.deepEqual(literalColours(css), [
      'color: red',
      'border: 1px solid #0aa',
      'background-color: rgb(0 0 0 / 50%)',
      'box-shadow: 0 0 2px hsla(0, 0%, 0%, 0.2)',
      'color: red',
      'outline-color: #FFF',
      'background: rgb(calc(10 * 2) 0 0)',
      'outline-color: lab(calc(50%) 0 0)',
      'color: color(display-p3 1 0 0)',
    ]);
  });

  it('accepts a variable, the keywords and the declaration of a variable', () => {
    const css = `
      :root { --color-text: #123456; --shadow: 0 0 2px rgb(0 0 0 / 20%); }
      /* color: red; */
      .a { color: var(--color-text); border: 1px solid var(--color-text); box-shadow: var(--shadow); }
      .b { color: inherit; background-color: transparent; }
      .c:hover { color: currentColor; }
      .d { color: rgb(var(--color-parts)); background: rgb(var(--color-parts) / 50%); }
      .g { --red: 32; color: rgb(calc(var(--red) * 2) 0 0); border-color: hsl(calc(var(--hue) + 10) 50% 50%); }
      .h { color: color-mix(in srgb, currentcolor 60%, transparent); }
      .i { color: rgb(from currentColor r g b / 50%); }
      .j { background: color(from currentcolor srgb r g b / 50%); border-color: color(display-p3 var(--p3-red)); }
      .k { color: contrast-color(currentcolor); background-color: contrast-color(transparent); }
      .e { color: inherit !important; color: currentcolor; }
      .f { mask-image: url(#fade); filter: url("#abc"); content: '#face'; background: url(a.svg#add); }
      @property --registered { syntax: '<color>'; inherits: true; initial-value: #fff; }
    `;
    assert.deepEqual(literalColours(css), []);
  });

  it('are given through variables in every stylesheet of the widget', () => {
    const sheets = stylesheets();
    assert.ok(sheets.length > 0, 'no stylesheet found under app/');
    for (const { path, css } of sheets) {
      assert.deepEqual(literalColours(css), [], `${path} gives a colour by value`);
    }
  });
});
