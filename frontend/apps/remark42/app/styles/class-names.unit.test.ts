// Class names are plain strings: a stylesheet has the name in a selector and a script writes the
// same name on an element. Nothing renames them and nothing ties the two together but these checks.

import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { dirname, join, relative, resolve } from 'node:path';
import { describe, it } from 'node:test';

import {
  atRules,
  besidesImports,
  classesOf,
  classPositionWords,
  classWritingWords,
  repeatedClasses,
  extendsOneOf,
  imported,
  importsAny,
  keyframesOf,
  LAST_COMMENTS_CLASS,
  limitedTo,
  literalWords,
  ruleSelectors,
  stylesheets,
  withoutComments,
  withoutTestIds,
} from '../tests/class-names.ts';

const app = join(import.meta.dirname, '..');
const read = (file: string) => readFileSync(join(app, file), 'utf8');
const files = (readdirSync(app, { recursive: true }) as string[]).map((file) => file.replaceAll('\\', '/')).sort();

// the two lists the build joins into remark.css and last-comments.css
const LISTS = ['remark.css', 'last-comments.css'];
const sheets = stylesheets()
  .map(({ path }) => path)
  .filter((path) => !LISTS.includes(path));
const scripts = files.filter((file) => /\.(js|ts)$/.test(file) && !/\.test\.ts$/.test(file) && !file.endsWith('.d.ts'));

// Stylesheets whose classes arrive from outside the scripts: on the pages the server serves, in
// the comment text it renders, where a code highlighter marks tokens with them, and on the node a
// site gives last comments.
const FROM_OUTSIDE = [
  'styles/global.css',
  'styles/custom-properties.css',
  'styles/last-comments-properties.css',
  'components/comment/raw-content.css',
];

// Classes more than one stylesheet may name: the theme the page is in, set on the root of the
// widget's document and on the widget itself, which any component may style itself under.
const SHARED = ['dark'];

// Classes the scripts write that no rule styles. They are older than the rules' own names and are
// kept as they were: a site's own styles and the browser tests find elements by them.
const HOOKS = [
  'auth-back-button',
  'auth-button',
  'auth-form',
  'auth-input-email',
  'auth-input-username',
  'auth-submit',
  'oauth-icon',
  'profile-title',
  'profile_current',
  'sort-picker',
];

const defined = new Map<string, string[]>();
// by the name in lower case: a page without a doctype, which last comments may be loaded into,
// matches class names whatever their case
const definedAnyCase = new Map<string, string[]>();
const animations = new Map<string, string[]>();
for (const sheet of sheets) {
  const css = read(sheet);
  for (const name of classesOf(css)) {
    defined.set(name, [...(defined.get(name) ?? []), sheet]);
    definedAnyCase.set(name.toLowerCase(), [...(definedAnyCase.get(name.toLowerCase()) ?? []), `${sheet} (.${name})`]);
  }
  for (const name of keyframesOf(css)) {
    animations.set(name, [...(animations.get(name) ?? []), sheet]);
  }
}

const written = new Map<string, string[]>();
// what a script writes where a class goes, which has to be a class whatever it is called
const placed = new Map<string, string[]>();
// what a script puts on an element, which is what has to hold each class a stylesheet has
const put = new Map<string, string[]>();
for (const script of scripts) {
  // a test id is not a class, even one spelled like a class: it neither writes one nor needs a rule
  const source = withoutTestIds(read(script));
  for (const word of literalWords(source)) {
    written.set(word, [...(written.get(word) ?? []), script]);
  }
  for (const word of classPositionWords(source)) {
    placed.set(word, [...(placed.get(word) ?? []), script]);
  }
  for (const word of classWritingWords(source)) {
    put.set(word, [...(put.get(word) ?? []), script]);
  }
}

describe('reading the sources', () => {
  it('finds the classes of selectors, and of nothing else', () => {
    const css = `
      /* .commented */
      .first, .second:not(.third) > a[href$='.pdf'] { margin: 0.5em; content: '.quoted'; }
      @media (width <= 768px) { .first { & .nested:hover { top: .5px; } } }
      @keyframes spin { 0.5% { opacity: 0; } to { opacity: 1; } }
      @layer site, widget;
    `;

    assert.deepEqual(classesOf(css), ['first', 'second', 'third', 'nested']);
    assert.deepEqual(keyframesOf(css), ['spin']);
    assert.deepEqual(atRules(css), ['@media (width <= 768px)', '@keyframes spin', '@layer site, widget']);
    assert.deepEqual(ruleSelectors(css), [
      '.first',
      ".second:not(.third) > a[href$='']",
      '.first',
      '.first .nested:hover',
    ]);
  });

  it('writes a nested selector out in full', () => {
    const css = `.a, .b { & + .c { top: 0; } .d { top: 0; } :not(&) { top: 0; } }`;

    assert.deepEqual(ruleSelectors(css), ['.a', '.b', '.a + .c', '.b + .c', '.a .d', '.b .d', ':not(.a)', ':not(.b)']);
  });

  it('finds the names a script holds as strings', () => {
    const script = `
      // 'commented'
      const KIND = { link: 'one two' }; /* 'also-commented' */
      node.className = active ? "three" : \`four_\${size}\`;
      const text = 'not a class.';
      const apostrophe = /'/;
      node.id = 'five';
    `;

    assert.deepEqual(literalWords(script), ['one', 'two', 'three', 'five']);
  });

  it('leaves the test ids out of a script', () => {
    const script = `
      const arrow = element('svg', { 'data-testid': 'one-id', class: 'one' });
      const root = element('span', { "data-testid": 'two-id' });
      form.dataset.testid = 'three-id';
      node.className = 'two';
    `;

    assert.deepEqual(literalWords(withoutTestIds(script)), ['svg', 'one', 'span', 'two']);
  });

  it('finds the strings a script writes where a class goes, and only those', () => {
    const script = `
      node.className = active ? 'one' : undefined;
      const box = element('div', { class: classes('two', size && SIZE[size]), title: 'not-a-class' });
      input.classList.toggle('three', kind === 'not-a-class-either');
      render({ mix: 'four', label: 'not-either' });
      node.className = buttonClassName({ kind: 'link', className: 'nine' });
      button.className = classes(
        'five',
        'six seven',
      );
      node.className = on ? undefined : 'ten';
      node.className = collapsed
        ? 'eleven'
        : 'twelve';
      node.className = 'thirteen  fourteen';
      node.className =
        'fifteen';
      const item = element('div', ['sixteen', deleted && 'seventeen'], 'not-a-class-at-all');
      node.id = 'eight';
      const KIND = { hollow: 'eighteen', link: 'eighteen nineteen' };
      const preloader = preloaderElement('twenty');
      viewClass = admin ? 'twenty-one' : undefined;
      const tooltip = element('div', { role: 'not-a-role-class', title: 'Not a message class' });
      const select = element('select', { class: 'twenty-two' });
    `;

    assert.deepEqual([...new Set(classPositionWords(script))].sort(), [
      'eighteen',
      'eleven',
      'fifteen',
      'five',
      'four',
      'fourteen',
      'nine',
      'nineteen',
      'one',
      'seven',
      'seventeen',
      'six',
      'sixteen',
      'ten',
      'thirteen',
      'three',
      'twelve',
      'twenty',
      'twenty-one',
      'twenty-two',
      'two',
    ]);
  });

  it('reads classList.remove() and contains() for a name, and only what adds a class as writing it', () => {
    const script = `
      node.classList.remove('one');
      if (node.classList.contains('two')) node.classList.add('three');
      node.classList.toggle('four', on);
    `;

    assert.deepEqual(classWritingWords(script).sort(), ['four', 'three']);
    assert.deepEqual(classPositionWords(script).sort(), ['four', 'one', 'three', 'two']);
  });

  it('takes every word a script writes where a class goes, a name or not', () => {
    assert.deepEqual(classPositionWords(`node.className = '.dotted good';`), ['.dotted', 'good']);
  });

  it('finds a class a classes() call is given twice', () => {
    const script = `
      node.className = classes('one', 'one', on && 'two');
      node.className = classes('three four', 'four', on ? 'five' : 'five six');
      node.className = classes('seven', on && 'seven');
      node.className = classes('eight eight');
    `;

    assert.deepEqual(repeatedClasses(script), ['one', 'four', 'eight']);
    // a quote with no partner after it, as in a regular expression, ends the reading
    assert.deepEqual(repeatedClasses(`x = classes('a', /'/.test(y) && 'b');`), []);
  });

  it('reads no class in a comment', () => {
    const script = `
      // node.className = 'one';
      /* node.className = 'two'; */ node.className = 'three';
      link.href = 'https://example.com/'; node.className = 'four';
    `;

    assert.deepEqual(classPositionWords(script).sort(), ['four', 'three']);
  });

  it('tells a selector limited to the widget from one that reaches the page', () => {
    const widget = 'remark42__last-comments';
    for (const selector of [
      '.remark42__last-comments',
      '.dark .remark42__last-comments-item > a',
      '.remark42__last-comments-item + .remark42__last-comments-item',
    ]) {
      assert.ok(limitedTo(selector, widget), selector);
    }
    for (const selector of [
      'p',
      ':not(.remark42__last-comments-item)',
      ':is(.remark42__last-comments, p)',
      '.remark42__last-comments ~ p',
      '.remark42__last-comments[dir=rtl i] + p',
      '.remark42__last-comments[ dir ] ~ p',
      '.remark42__last-commentsx',
    ]) {
      assert.ok(!limitedTo(selector, widget), selector);
    }
  });

  it('reads the files a list imports', () => {
    assert.deepEqual(
      imported(
        `/* @import './no.css'; */ @import './a.css';\n@import "./b/c.css";\n@import url('./d.css') screen;\n@import url(./e.css);`
      ),
      ['./a.css', './b/c.css', './d.css', './e.css']
    );
    assert.ok(importsAny(`@import url("./e.css");`));
    assert.ok(!importsAny(`/* @import './no.css'; */ .a { top: 0; }`));
  });
});

describe('the stylesheets a widget is joined from', () => {
  const listed = new Map<string, string[]>();
  for (const list of LISTS) {
    for (const path of imported(read(list))) {
      const sheet = relative(app, resolve(app, dirname(list), path)).replaceAll('\\', '/');
      listed.set(sheet, [...(listed.get(sheet) ?? []), list]);
    }
  }

  it('are every stylesheet there is, each on one list', () => {
    for (const sheet of sheets) {
      assert.equal(listed.get(sheet)?.length ?? 0, 1, `${sheet} has to be on one of ${LISTS.join(' and ')}`);
    }
  });

  it('import nothing themselves: only a list imports', () => {
    for (const sheet of sheets) {
      assert.ok(!importsAny(read(sheet)), `${sheet} imports a stylesheet, which only ${LISTS.join(' and ')} may`);
    }
  });

  it('are all files', () => {
    for (const [sheet, lists] of listed) {
      assert.ok(sheets.includes(sheet), `${lists[0]} lists ${sheet}, which is not a stylesheet of the widget`);
    }
  });

  it('are the only ones: a list holds nothing but its files', () => {
    for (const list of LISTS) {
      assert.equal(besidesImports(read(list)), '', `${list} has rules of its own`);
    }
  });

  // the widget's document loads the instance owner's custom.css after remark.css, and a rule in no
  // layer wins over every layered one whatever the selectors: that is what lets the owner's
  // `.comment-username` beat the built-in `.comment-user .comment-username`
  it('of the comments widget are all in the remark42 layer, so custom.css wins over them', () => {
    for (const rule of atRules(read('remark.css'))) {
      assert.match(
        rule,
        /^@import url\(''\) layer\(remark42\)$/,
        `remark.css: "${rule}" puts a file outside the remark42 layer, where it beats custom.css`
      );
    }
  });

  // an important declaration in a layer beats every one outside it, the owner's included
  it('of the comments widget mark nothing important', () => {
    for (const path of imported(read('remark.css'))) {
      const sheet = relative(app, resolve(app, path)).replaceAll('\\', '/');
      assert.ok(
        !/!\s*important/i.test(withoutComments(read(sheet))),
        `${sheet} marks a declaration important, which custom.css could then not override`
      );
    }
  });
});

describe('a class name', () => {
  it('belongs to one stylesheet, in any case', () => {
    for (const [name, where] of definedAnyCase) {
      if (!SHARED.includes(name)) {
        assert.equal(where.length, 1, `.${name} is in ${where.join(' and ')}`);
      }
    }
  });

  it('of an animation belongs to one stylesheet', () => {
    for (const [name, where] of animations) {
      assert.equal(where.length, 1, `@keyframes ${name} is in ${where.join(' and ')}`);
    }
  });

  it('is shared only while more than one stylesheet has it', () => {
    for (const name of SHARED) {
      assert.ok((defined.get(name)?.length ?? 0) > 1, `.${name} is listed as shared and is not`);
    }
  });

  it('that a script writes is one a stylesheet has, or a hook', () => {
    const known = [...defined.keys(), ...HOOKS];
    // every word where a class goes, and a name elsewhere that extends a class or a hook
    const candidates = new Map([...written].filter(([word]) => extendsOneOf(word, known)));
    for (const [word, where] of placed) {
      candidates.set(word, where);
    }
    const unknown = [...candidates]
      .filter(([word]) => !defined.has(word) && !HOOKS.includes(word))
      .map(([word, where]) => `${word} in ${where[0]}`);

    assert.deepEqual(unknown, [], 'a script writes a class no stylesheet has and HOOKS does not list');
  });

  it('that a component stylesheet has is named in a script', () => {
    for (const [name, where] of defined) {
      if (!SHARED.includes(name) && !FROM_OUTSIDE.includes(where[0])) {
        assert.ok(put.has(name), `no script puts .${name} of ${where[0]} on an element`);
      }
    }
  });

  it('is put on an element once', () => {
    const repeated = scripts.flatMap((script) => repeatedClasses(read(script)).map((name) => `${name} in ${script}`));

    assert.deepEqual(repeated, [], 'a script gives an element the same class twice');
  });

  it('listed as a hook is written by a script and has no rule', () => {
    for (const name of HOOKS) {
      assert.ok(put.has(name), `no script puts the hook ${name} on an element`);
      assert.ok(!defined.has(name), `the hook ${name} has a rule in ${defined.get(name)?.[0]}`);
    }
  });
});

// last-comments.css is loaded into the site's own page, where a rule for .comment or for a would
// restyle the site
describe('the stylesheets of last comments', () => {
  const own = imported(read('last-comments.css')).map((path) =>
    relative(app, resolve(app, path)).replaceAll('\\', '/')
  );

  it('name no class but those of the widget and the theme above it', () => {
    for (const sheet of own) {
      for (const name of classesOf(read(sheet))) {
        assert.ok(
          name.startsWith(LAST_COMMENTS_CLASS) || name === 'dark',
          `${sheet} has .${name}, which the site's page may use for anything`
        );
      }
    }
  });

  it('are imported as they are: no layer, media or support condition on an import', () => {
    for (const rule of atRules(read('last-comments.css'))) {
      assert.match(rule, /^@import (?:url\(''\)|'')$/, `last-comments.css: "${rule}"`);
    }
  });

  it('have no at-rule of the page: only conditions over their own rules, and animations of their own', () => {
    for (const sheet of own) {
      for (const rule of atRules(read(sheet))) {
        assert.ok(
          /^@(media|supports|container)\b/.test(rule) || rule.startsWith(`@keyframes ${LAST_COMMENTS_CLASS}`),
          `${sheet}: "${rule}" reaches the site's page`
        );
      }
    }
  });

  it('have no rule that reaches an element outside the widget', () => {
    for (const sheet of own) {
      for (const selector of ruleSelectors(read(sheet))) {
        assert.ok(
          limitedTo(selector, LAST_COMMENTS_CLASS),
          `${sheet}: the rule "${selector}" is not limited to the widget`
        );
      }
    }
  });
});
