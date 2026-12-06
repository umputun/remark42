import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import { bare, type Declaration, declarations, splitAtRule, stylesheets } from '../tests/stylesheets.ts';

const SIDE: Record<string, string> = { left: 'start', right: 'end' };
const CORNER: Record<string, string> = { top: 'start', bottom: 'end' };

/** The logical name of a property that names the left or the right side, undefined for any other. */
export function logicalName(written: string): string | undefined {
  const property = written.toLowerCase();
  let match = /^(margin|padding|scroll-margin|scroll-padding)-(left|right)$/.exec(property);
  if (match) {
    return `${match[1]}-inline-${SIDE[match[2]]}`;
  }
  match = /^border-(left|right)(-width|-style|-color)?$/.exec(property);
  if (match) {
    return `border-inline-${SIDE[match[1]]}${match[2] ?? ''}`;
  }
  match = /^border-(top|bottom)-(left|right)-radius$/.exec(property);
  if (match) {
    return `border-${CORNER[match[1]]}-${SIDE[match[2]]}-radius`;
  }
  match = /^(left|right)$/.exec(property);

  return match ? `inset-inline-${SIDE[match[1]]}` : undefined;
}

// the properties whose `left` and `right` keywords have a logical form, and what that form is
const SIDED_VALUES = new Map([
  ['text-align', 'start or end'],
  ['text-align-last', 'start or end'],
  ['float', 'inline-start or inline-end'],
  ['clear', 'inline-start or inline-end'],
  ['offset-anchor', 'start or end'],
  ['offset-position', 'start or end'],
]);

// the properties whose value names other properties
const NAMES_PROPERTIES = ['transition', 'transition-property', 'will-change'];

/**
 * The declarations that name the left or the right side. The widget is shown in right-to-left
 * languages too, and the stylesheets ship as written, so a side is named by where the text starts
 * and ends, and the browser turns that into left or right for each element. Top and bottom, width
 * and height stay as they are: they differ only in a vertical writing mode, which no locale of
 * the widget has. A printed page has no writing direction, so the properties of `@page` keep
 * their physical names; the keywords in its margin boxes are checked all the same.
 */
export function physicalSides(css: string): string[] {
  const { outside, inside } = splitAtRule(css, 'page');

  return [...sides(declarations(outside), true), ...sides(declarations(inside), false)];
}

function sides(list: Declaration[], names: boolean): string[] {
  return list.flatMap(({ property, value }) => {
    const logical = names ? logicalName(property) : undefined;
    if (logical) {
      return [`${property}: ${value} (write ${logical})`];
    }
    const name = property.toLowerCase();
    const plain = bare(value).toLowerCase();
    const sided = SIDED_VALUES.get(name);
    if (sided && /\b(left|right)\b/.test(plain)) {
      return [`${property}: ${value} (write ${sided})`];
    }
    if (NAMES_PROPERTIES.includes(name)) {
      return plain.split(/[\s,()]+/).flatMap((word) => {
        const named = logicalName(word);

        return named ? [`${property}: ${value} (write ${named})`] : [];
      });
    }

    return [];
  });
}

describe('sides in the stylesheets', () => {
  it('finds a property or a keyword that names left or right', () => {
    const css = `
      .a { margin-left: 4px; padding-right: 0; left: 0; }
      .b { border-left: 1px solid; border-right-color: var(--c); border-top-left-radius: 2px; }
      .c { text-align: right; &.d { float: left } }
      .e { transition: opacity 0.1s, margin-left 0.2s; will-change: left; text-align-last: right; }
      .f { TEXT-ALIGN: LEFT; offset-position: left center; clear: right !important; }
      .g { --motion: initial; transition: var(--motion, margin-left) 200ms; }
      @media print { .h { margin-right: 1cm; } }
      /* use @page for print margins */ .i { padding-left: 2rem; }
      @page { @bottom-center { text-align: right; } }
    `;
    assert.deepEqual(physicalSides(css), [
      'margin-left: 4px (write margin-inline-start)',
      'padding-right: 0 (write padding-inline-end)',
      'left: 0 (write inset-inline-start)',
      'border-left: 1px solid (write border-inline-start)',
      'border-right-color: var(--c) (write border-inline-end-color)',
      'border-top-left-radius: 2px (write border-start-start-radius)',
      'text-align: right (write start or end)',
      'float: left (write inline-start or inline-end)',
      'transition: opacity 0.1s, margin-left 0.2s (write margin-inline-start)',
      'will-change: left (write inset-inline-start)',
      'text-align-last: right (write start or end)',
      'TEXT-ALIGN: LEFT (write start or end)',
      'offset-position: left center (write start or end)',
      'clear: right (write inline-start or inline-end)',
      'transition: var(--motion, margin-left) 200ms (write margin-inline-start)',
      'margin-right: 1cm (write margin-inline-end)',
      'padding-left: 2rem (write padding-inline-start)',
      'text-align: right (write start or end)',
    ]);
  });

  it('accepts the logical forms, and the properties of the other axis', () => {
    const css = `
      .a { margin-inline-start: 4px; padding-inline: 0 2px; inset-inline-end: 0; top: 0; bottom: 0; }
      .b { border-inline-start: 1px solid; border-start-start-radius: 2px; margin-top: 1px; width: 10px; }
      .c { text-align: start; float: inline-end; text-align: center; }
      .left:hover { align-items: flex-start; }
      .d { --align-left: start; text-align: var(--align-left); transition: margin-inline-start 0.2s, top 0.1s; }
      .e { content: 'left'; background: url(left.svg); will-change: transform; }
      @page { margin-left: 2cm; @top-left { content: 'x'; } }
      @page :first { margin-right: 1cm; }
    `;
    assert.deepEqual(physicalSides(css), []);
  });

  it('are named by where the text starts and ends in every stylesheet of the widget', () => {
    const sheets = stylesheets();
    assert.ok(sheets.length > 0, 'no stylesheet found under app/');
    for (const { path, css } of sheets) {
      assert.deepEqual(physicalSides(css), [], `${path} names a physical side`);
    }
  });
});
