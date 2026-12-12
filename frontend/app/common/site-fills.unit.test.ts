import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { describe, it } from 'node:test';

import { DARK_FILLS, markSiteFills, normalizeFill, passedNames, siteFills } from './site-fills.ts';

// the dark theme's declarations in custom-properties.css, by name
function darkTheme(): Map<string, string> {
  const css = readFileSync(new URL('../styles/custom-properties.css', import.meta.url), 'utf8')
    .replace(/\/\*[\s\S]*?\*\//g, '');
  const body = /:root\.dark\s*\{([^}]*)\}/.exec(css)?.[1] ?? '';
  return new Map(Array.from(body.matchAll(/(--[\w-]+)\s*:\s*([^;]+);/g), ([, name, value]) => [name, value.trim()]));
}

describe('the dark theme fills a site may set', () => {
  it("are the values custom-properties.css gives the dark theme, so the default is not taken for a site's", () => {
    const dark = darkTheme();
    for (const [name, value] of Object.entries(DARK_FILLS)) {
      assert.equal(dark.get(name), value, `${name} of the dark theme`);
    }
  });

  it('are compared with their spacing evened out', () => {
    assert.equal(normalizeFill(' 0,153 ,  153 '), '0, 153, 153');
    assert.equal(normalizeFill('90, 160, 255'), '90, 160, 255');
    assert.equal(normalizeFill(''), '');
  });

  it('lists the names a site passed in either set of colors', () => {
    const name = JSON.stringify({ __colors__: { '--primary-color': '0, 153, 153' }, __dark_colors__: { '--x': '1' } });
    assert.deepEqual([...passedNames(name)], ['--primary-color', '--x']);
    assert.deepEqual([...passedNames('')], []);
    assert.deepEqual([...passedNames('not json')], []);
  });

  // what each element reads for each fill, the default unless given
  const reads = (...given: Array<Record<string, string>>) =>
    given.map((values) => (name: string) => values[name] ?? DARK_FILLS[name]);

  it('leaves the default to be darkened when neither element differs and nothing was passed', () => {
    assert.deepEqual([...siteFills(reads({}, {}), new Set())], []);
  });

  it('counts a fill passed at the default value as set by the site', () => {
    const passed = passedNames(JSON.stringify({ __dark_colors__: { '--primary-color': '0, 153, 153' } }));
    assert.deepEqual([...siteFills(reads({}, {}), passed)], ['--primary-color']);
  });

  it('counts a value that differs on the root or on the node of the widget as set by the site', () => {
    assert.deepEqual([...siteFills(reads({ '--primary-color': '0, 100, 200' }, {}), new Set())], ['--primary-color']);
    assert.deepEqual([...siteFills(reads({}, { '--primary-brighter-color': '1,2,3' }), new Set())], [
      '--primary-brighter-color',
    ]);
    // the site's dark value on the body equals the default while the root keeps its light one
    assert.deepEqual([
      ...siteFills(reads({ '--primary-color': '0, 100, 200' }, { '--primary-color': '0, 153, 153' }), new Set()),
    ], [
      '--primary-color',
    ]);
  });

  // the marks set on a fake root, with the computed values of each fake element stood in for
  function marked(rootFills: Record<string, string>, nodeFills: Record<string, string>): string[] {
    const values = new Map<object, Record<string, string>>();
    const marks = new Set<string>();
    const root = { toggleAttribute: (name: string, on: boolean) => (on ? marks.add(name) : marks.delete(name)) };
    const node = { toggleAttribute: () => assert.fail('the node is never marked') };
    values.set(root, rootFills);
    values.set(node, nodeFills);
    const real = globalThis.getComputedStyle;
    globalThis.getComputedStyle = ((el: object) => ({
      getPropertyValue: (name: string) => values.get(el)?.[name] ?? DARK_FILLS[name],
    })) as unknown as typeof getComputedStyle;
    try {
      markSiteFills(root as unknown as HTMLElement, node as unknown as Element, new Set());
    } finally {
      globalThis.getComputedStyle = real;
    }
    return [...marks];
  }

  it('marks a fill that differs on the root, with the node at the default', () => {
    assert.deepEqual(marked({ '--primary-color': '0, 100, 200' }, {}), ['data-primary-color']);
  });

  it('marks a fill that differs on the node, with the root at the default', () => {
    assert.deepEqual(marked({}, { '--primary-brighter-color': '90, 160, 255' }), ['data-primary-brighter-color']);
  });

  it('marks nothing while both are at the default', () => {
    assert.deepEqual(marked({}, {}), []);
  });
});
