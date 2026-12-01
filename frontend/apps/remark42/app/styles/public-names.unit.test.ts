// The class names and colour variables of the widget are what a site owner's custom.css targets,
// so they are a contract: app/styles/public-names.json lists every one of them, and the Custom
// styles page of the documentation lists the same. These checks keep the three in step, so a
// name can only change on purpose.

import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, it } from 'node:test';

import { classesOf, customProperties, HOOKS, imported, stylesheets } from '../tests/class-names.ts';

const app = join(import.meta.dirname!, '..');
const LIST = 'app/styles/public-names.json';
const DOCS_PATH = 'site/content/docs/configuration/frontend/custom-styles.md';
// the documentation is outside the widget's directory, and an image built from that directory
// alone has no copy of the site. Anywhere the site is, the page has to be
const repo = join(app, '..', '..', '..', '..');
const docsFile = join(repo, DOCS_PATH);
const hasSite = existsSync(join(repo, 'site'));

type PublicNames = { classes: Record<string, string[]>; variables: string[] };
const names: PublicNames = JSON.parse(readFileSync(join(app, 'styles', 'public-names.json'), 'utf8'));
const listed = Object.values(names.classes).flat();

const RENAME = 'Site owners target these names from their custom.css, so renaming or removing one is a breaking ' +
  `change for them: keep the name, or, when the change is deliberate, take it out of ${LIST} and ` +
  `${DOCS_PATH} and say so in the release notes.`;
const ADD = `Add it to ${LIST}, under the part of the widget it belongs to, and to ${DOCS_PATH}: ` +
  'from then on site owners may rely on it.';

const ROOT = [':root', ':root.light', ':root.dark'];

/** Every custom property of the comments widget, in the order remark.css joins its stylesheets. */
function widgetProperties() {
  return imported(readFileSync(join(app, 'remark.css'), 'utf8')).flatMap((path) =>
    customProperties(readFileSync(join(app, path), 'utf8')).map((property) => ({ ...property, path }))
  );
}

/** The text of a page between `<!-- marker -->` and `<!-- /marker -->`. */
export function section(page: string, marker: string): string {
  const start = page.indexOf(`<!-- ${marker} -->`);
  const end = page.indexOf(`<!-- /${marker} -->`);
  assert.ok(start >= 0 && end > start, `${DOCS_PATH} has no ${marker} section`);

  return page.slice(start, end);
}

/** The class names the elements of a page's markup have, each once; markup in a comment has none. */
export function markupClasses(html: string): string[] {
  const markup = html.replace(/<!--[\s\S]*?-->/g, '');
  // the attribute in any case, its value in double quotes, single quotes or none
  const values = markup.matchAll(/\sclass\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>`]+))/gi);
  const names = [...values].flatMap(([, double, single, bare]) =>
    (double ?? single ?? bare).split(/\s+/).filter(Boolean)
  );

  return [...new Set(names)];
}

/** The names a part of the documentation lists, by the heading of its part. */
export function documentedClasses(text: string): Record<string, string[]> {
  const parts: Record<string, string[]> = {};
  for (const part of text.split(/^### /m).slice(1)) {
    const [title, ...rest] = part.split('\n');
    parts[title.trim()] = [...rest.join('\n').matchAll(/`([^`]+)`/g)].map(([, name]) => name);
  }

  return parts;
}

describe('reading the markup', () => {
  it('finds the classes of elements, and none in a comment', () => {
    const html =
      '<div class="a b"><p class="b  c"></p></div>\n<!-- <div class="d"></div>\n --><span data-class="e"></span>' +
      `<i class=' f'></i><b CLASS = g></b><u\nclass="h"><!-- i -->`;
    assert.deepEqual(markupClasses(html), ['a', 'b', 'c', 'f', 'g', 'h']);
  });
});

describe('reading the documentation', () => {
  it('finds the names of each part and the values of each variable', () => {
    const page = '<!-- a -->\n### One\n\n`b`, `c_d`\n\n### Two\n\n`e`\n<!-- /a -->';
    assert.deepEqual(documentedClasses(section(page, 'a')), { One: ['b', 'c_d'], Two: ['e'] });
    assert.deepEqual(
      customProperties(
        ':root { --a: 1, 2,\n 3; } :root.light, :root.dark { --b: "x { y }" } .c { top: 0; & .d { --e: 5; } --f: 6; ' +
          '@media print { --g: 7; } } @keyframes k { to { --h: 8; } }',
      ),
      [
        { selector: ':root', name: '--a', value: '1, 2, 3', conditions: [] },
        { selector: ':root.light', name: '--b', value: '"x { y }"', conditions: [] },
        { selector: ':root.dark', name: '--b', value: '"x { y }"', conditions: [] },
        { selector: '.c .d', name: '--e', value: '5', conditions: [] },
        { selector: '.c', name: '--f', value: '6', conditions: [] },
        { selector: '.c', name: '--g', value: '7', conditions: ['@media print'] },
        { selector: 'to', name: '--h', value: '8', conditions: ['@keyframes k'] },
      ],
    );
  });
});

describe('the public names', () => {
  const styled = new Set(stylesheets().flatMap(({ css }) => classesOf(css)));
  const used = new Set([...styled, ...HOOKS]);

  it('are each listed once', () => {
    const twice = listed.filter((name, i) => listed.indexOf(name) !== i);
    assert.deepEqual(twice, [], `listed more than once in ${LIST}`);
  });

  it('are all still in the stylesheets or written by the scripts', () => {
    for (const name of listed) {
      assert.ok(used.has(name), `.${name} is gone from the widget. ${RENAME}`);
    }
  });

  it('are every class the widget styles or writes', () => {
    for (const name of used) {
      assert.ok(listed.includes(name), `.${name} is a new class of the widget. ${ADD}`);
    }
  });

  it('take in every variable the widget declares on the root of its document', () => {
    const declared = new Set(
      widgetProperties()
        .filter(({ selector }) => ROOT.includes(selector))
        .map(({ name }) => name),
    );
    assert.deepEqual(
      [...declared].filter((name) => !names.variables.includes(name)),
      [],
      `a new variable on the root. ${ADD}`,
    );
    for (const name of names.variables) {
      assert.ok(declared.has(name), `${name} is no longer declared on the root. ${RENAME}`);
    }
  });
});

// a value the owner's custom.css sets on the root reaches an element only while nothing between
// them declares the variable again, so the widget declares its variables on the root alone
describe('the variables of the comments widget', () => {
  it('are declared on the root of its document and nowhere below it', () => {
    for (const { path, selector, name, conditions } of widgetProperties()) {
      assert.ok(
        !names.variables.includes(name) || ROOT.includes(selector),
        `${path} declares ${name} on ${selector}, where a value set on the root no longer reaches`,
      );
      // the documentation gives one value per theme, which a condition would make only sometimes true
      assert.ok(
        !names.variables.includes(name) || conditions.length === 0,
        `${path} declares ${name} under ${conditions.join(' ')}, which the documented values cannot say`,
      );
    }
  });
});

// The widget's document, iframe.html, has classes in its own markup, on the preloader it shows
// until the widget draws. global.css styles them whether or not an element has them, and no script
// writes preloader_view_iframe, so the checks of the scripts would not notice it going. The file is
// outside the widget's directory too, and the test stage of the Docker image has no copy of it
const FRAME_PATH = 'backend/app/webassets/assets/iframe.html';
const frameFile = join(repo, FRAME_PATH);
const FRAME_CLASSES = ['preloader', 'preloader_view_iframe'];

describe("the markup of the widget's document", { skip: !existsSync(frameFile) && 'the assets are not here' }, () => {
  const markup = new Set(markupClasses(existsSync(frameFile) ? readFileSync(frameFile, 'utf8') : ''));

  it('keeps the classes of the list it has', () => {
    for (const name of FRAME_CLASSES) {
      assert.ok(markup.has(name), `.${name} is gone from ${FRAME_PATH}. ${RENAME}`);
    }
  });

  it('has no other class', () => {
    for (const name of markup) {
      assert.ok(
        FRAME_CLASSES.includes(name) && listed.includes(name),
        `.${name} is a new class of ${FRAME_PATH}. ${ADD} Add it to FRAME_CLASSES here as well.`,
      );
    }
  });
});

describe('the Custom styles page', { skip: !hasSite && 'the site is not here' }, () => {
  const page = hasSite && existsSync(docsFile) ? readFileSync(docsFile, 'utf8') : '';

  it('is where the error messages say', () => {
    assert.ok(existsSync(docsFile), `${DOCS_PATH} is missing`);
  });

  it('lists the class names of the list, part by part', () => {
    assert.deepEqual(
      documentedClasses(section(page, 'class names')),
      names.classes,
      `${DOCS_PATH} and ${LIST} list different names`,
    );
  });

  it('gives each colour variable the value it has in each theme', () => {
    // in the order remark.css joins the stylesheets and each declares them, so the last one is the
    // one in force
    const declared = new Map<string, Map<string, string>>();
    for (const { selector, name, value } of widgetProperties()) {
      declared.set(selector, new Map([...(declared.get(selector) ?? []), [name, value]]));
    }
    const base = declared.get(':root') ?? new Map();
    const value = (theme: string, name: string) => declared.get(`:root.${theme}`)?.get(name) ?? base.get(name);
    const expected = names.variables.map(
      (name) => `| \`${name}\` | \`${value('light', name)}\` | \`${value('dark', name)}\` |`,
    );
    const documented = section(page, 'color variables')
      .split('\n')
      .filter((line) => line.startsWith('| `'))
      // the formatter pads the cells of a table to its widest one
      .map((line) => line.replace(/ {2,}/g, ' '));
    assert.deepEqual(documented, expected, `${DOCS_PATH} gives the colour variables other values than the stylesheets`);
  });
});
