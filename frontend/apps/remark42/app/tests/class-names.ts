// What class-names.unit.test.ts reads out of the widget's sources: the class names a stylesheet
// has in its selectors and the ones a script holds as strings. Read as text, with no parser of
// CSS or JavaScript behind it, which is enough for sources written the way the widget's are.

import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';

const app = join(import.meta.dirname!, '..');

/** A stylesheet with its comments taken out. */
export function withoutComments(css: string): string {
  return css.replace(/\/\*[\s\S]*?\*\//g, '');
}

/** Every stylesheet of the widget, by its path under app/, written with forward slashes. */
export function stylesheets(): Array<{ path: string; css: string }> {
  return readdirSync(app, { recursive: true, encoding: 'utf8' })
    .filter((file) => file.endsWith('.css'))
    .sort()
    .map((file) => ({ path: file.replaceAll('\\', '/'), css: readFileSync(join(app, file), 'utf8') }));
}

// Classes the scripts write that no rule styles. They are older than the rules' own names and are
// kept as they were: a site's own styles and the browser tests find elements by them.
export const HOOKS = [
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

/** The class a site gives the node of the last comments widget; every class of that widget starts with it. */
export const LAST_COMMENTS_CLASS = 'remark42__last-comments';

type Prelude = {
  text: string;
  /** an at-rule such as a media query, not a selector */
  at: boolean;
  /** inside another style rule, whose selector it continues */
  nested: boolean;
  /** for a style rule, its selectors written out in full, with every & replaced by its parent */
  resolved: string[];
};

/** A list of selectors taken apart at its top-level commas. */
function selectorList(text: string): string[] {
  const parts: string[] = [];
  let depth = 0;
  let start = 0;

  for (let i = 0; i <= text.length; i++) {
    const char = text[i];

    if (char === '(' || char === '[') {
      depth++;
    } else if (char === ')' || char === ']') {
      depth--;
    } else if (i === text.length || (char === ',' && depth === 0)) {
      parts.push(text.slice(start, i).trim());
      start = i + 1;
    }
  }

  return parts;
}

// a nested selector in full: & stands for each selector of the parent, and a selector without
// one is a descendant of it
function resolve(parts: string[], parents: string[] | undefined): string[] {
  if (!parents) {
    return parts;
  }

  return parents.flatMap((parent) =>
    parts.map((part) => (part.includes('&') ? part.replaceAll('&', parent) : `${parent} ${part}`))
  );
}

// the text before each opening brace: a selector, or the head of an at-rule; and an at-rule that
// is a statement of its own, such as `@layer a, b;`. The steps of an animation are left out, as
// they are neither
function preludes(css: string): Prelude[] {
  const source = withoutComments(css).replace(/"(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*'/g, "''");
  const found: Prelude[] = [];
  const open: Array<{ kind: 'rule' | 'at' | 'keyframes'; resolved?: string[] }> = [];
  let start = 0;

  for (let i = 0; i < source.length; i++) {
    const char = source[i];

    if (char === ';') {
      const text = source.slice(start, i).replace(/\s+/g, ' ').trim();
      if (text.startsWith('@')) {
        found.push({ text, at: true, nested: open.length > 0, resolved: [] });
      }
      start = i + 1;
    } else if (char === '}') {
      open.pop();
      start = i + 1;
    } else if (char === '{') {
      const text = source.slice(start, i).replace(/\s+/g, ' ').trim();
      const at = text.startsWith('@');
      const steps = open.some((frame) => frame.kind === 'keyframes');
      const parent = [...open].reverse().find((frame) => frame.kind === 'rule');
      const resolved = at || steps ? [] : resolve(selectorList(text), parent?.resolved);

      if (!steps) {
        found.push({ text, at, nested: parent !== undefined, resolved });
      }
      open.push({
        kind: steps || /^@(-\w+-)?keyframes\b/.test(text) ? 'keyframes' : at ? 'at' : 'rule',
        resolved,
      });
      start = i + 1;
    }
  }

  return found;
}

/** The class names in the selectors of a stylesheet, each once, in the order they first appear. */
export function classesOf(css: string): string[] {
  const names = new Set<string>();

  for (const { text, at } of preludes(css)) {
    if (!at) {
      for (const [, name] of text.matchAll(/\.(-?[A-Za-z_][\w-]*)/g)) {
        names.add(name);
      }
    }
  }

  return [...names];
}

/** The names of the animations a stylesheet defines, each once. */
export function keyframesOf(css: string): string[] {
  const names = new Set<string>();

  for (const { text, at } of preludes(css)) {
    const name = at && /^@(?:-\w+-)?keyframes\s+(-?[A-Za-z_][\w-]*)$/.exec(text)?.[1];
    if (name) {
      names.add(name);
    }
  }

  return [...names];
}

/** The head of every at-rule, such as `@media (width <= 768px)` or `@keyframes spin`. */
export function atRules(css: string): string[] {
  return preludes(css)
    .filter(({ at }) => at)
    .map(({ text }) => text);
}

/**
 * A custom property a stylesheet declares: on which selector, written out in full, its value, and
 * the at-rules it stands in, such as `@media print`, which apply it only where they hold.
 */
export type CustomProperty = { selector: string; name: string; value: string; conditions: string[] };

/**
 * Every custom property a stylesheet declares, in the order of the stylesheet, once for each
 * selector of the rule that holds it: nested rules are written out as ruleSelectors writes them,
 * `:root.light, :root.dark { --a: 1 }` declares --a on each of the two, and a declaration in an
 * at-rule nested in a rule belongs to that rule, as CSS nesting has it. A step of an animation is
 * a selector of its own, such as `to`, under the condition of its @keyframes.
 */
export function customProperties(css: string): CustomProperty[] {
  const source = withoutComments(css);
  // strings blanked to the same length, so a brace in one counts for nothing and the positions
  // still point into the source
  const masked = source.replace(
    /"(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*'/g,
    (m) => m[0] + ' '.repeat(m.length - 2) + m[0],
  );
  const found: CustomProperty[] = [];
  const open: Array<{ kind: 'rule' | 'at' | 'keyframes'; text: string; resolved: string[] }> = [];
  let start = 0;

  for (let i = 0; i < masked.length; i++) {
    const char = masked[i];

    if (char === '{') {
      const text = masked.slice(start, i).replace(/\s+/g, ' ').trim();
      const parent = [...open].reverse().find((frame) => frame.kind === 'rule');
      if (open[open.length - 1]?.kind === 'keyframes') {
        open.push({ kind: 'rule', text, resolved: [text] });
      } else if (/^@(-\w+-)?keyframes\b/.test(text)) {
        open.push({ kind: 'keyframes', text, resolved: [] });
      } else if (text.startsWith('@')) {
        open.push({ kind: 'at', text, resolved: [] });
      } else {
        open.push({ kind: 'rule', text, resolved: resolve(selectorList(text), parent?.resolved) });
      }
      start = i + 1;
    } else if (char === ';' || char === '}') {
      const declaration = /^\s*(--[\w-]+)\s*:\s*([\s\S]*?)\s*$/.exec(source.slice(start, i));
      const rule = [...open].reverse().find((frame) => frame.kind === 'rule');
      if (declaration && rule) {
        const conditions = open.filter((frame) => frame.kind !== 'rule').map((frame) => frame.text);
        for (const selector of rule.resolved) {
          found.push({ selector, name: declaration[1], value: declaration[2].replace(/\s+/g, ' '), conditions });
        }
      }
      if (char === '}') {
        open.pop();
      }
      start = i + 1;
    }
  }

  return found;
}

/** The selector of every style rule, nested ones written out in full, a list taken apart. */
export function ruleSelectors(css: string): string[] {
  return preludes(css).flatMap(({ at, resolved }) => (at ? [] : resolved));
}

// an @import in either notation, with or without url() and a media query or layer after it
const IMPORT = /@import\s+(?:url\(\s*(?:'([^']+)'|"([^"]+)"|([^'"()\s]+))\s*\)|'([^']+)'|"([^"]+)")[^;]*;/g;

/** The files a stylesheet imports, as written. */
export function imported(css: string): string[] {
  return [...withoutComments(css).matchAll(IMPORT)].map((m) => m.slice(1).find((path) => path !== undefined)!);
}

/** Whether a stylesheet has an @import of any form. */
export function importsAny(css: string): boolean {
  return /@import\b/i.test(withoutComments(css));
}

const NAME = /^-?[A-Za-z_][\w-]*$/;

/**
 * The words of every string of a script that could be a class attribute: one name or several
 * with spaces between them. Strings in quotes only, since a class name is never put together
 * from pieces: a template literal with a value in it is not read. With onlyNames false, the words
 * of every string, whatever they look like: where a class goes, a word that is no name is a
 * mistake to report and not a string to pass over.
 */
export function literalWords(script: string, onlyNames = true): string[] {
  const words: string[] = [];
  let i = 0;

  while (i < script.length) {
    const char = script[i];
    const next = script[i + 1];

    if (char === '/' && next === '/') {
      i = script.indexOf('\n', i);
      i = i < 0 ? script.length : i;
    } else if (char === '/' && next === '*') {
      i = script.indexOf('*/', i + 2);
      i = i < 0 ? script.length : i + 2;
    } else if (char === '`') {
      // to the closing one; a string inside a ${} of it is not a class name of its own
      i++;
      while (i < script.length && script[i] !== '`') {
        i += script[i] === '\\' ? 2 : 1;
      }
      i++;
    } else if (char === "'" || char === '"') {
      let end = i + 1;

      while (end < script.length && script[end] !== char && script[end] !== '\n') {
        end += script[end] === '\\' ? 2 : 1;
      }
      // a quote with no partner on its line is an apostrophe in a regular expression, not a string
      if (script[end] === char) {
        const parts = script
          .slice(i + 1, end)
          .split(' ')
          .filter((part) => part !== '');

        if (!onlyNames || parts.every((part) => NAME.test(part))) {
          words.push(...parts);
        }
      }
      i = end + 1;
    } else {
      i++;
    }
  }

  return words;
}

// where a script puts a class on an element: an assignment to className, an attribute or option
// named class, className or mix, a variable named for the class it holds (rootClass), the
// arguments of classes(), of classList's methods and of the helpers that take a class, the list of
// classes an element(tag, [...]) helper is given, as last comments draws its nodes, and the values
// of the tables a component looks its modifiers up in. classList.remove() and contains() name a
// class without putting it on anything, so they are read for its name and do not count as writing it
const WRITING =
  /\b(?:(?:className|class|mix|\w+Class)\s*[:=](?!=)|classes\(|classList\.(?:add|toggle|replace)\(|(?:preloaderElement|voteButton)\(|element\(\s*'[\w-]+'\s*,\s*\[|(?:KIND|SIZE|VARIANT)\s*=\s*\{)/g;
const NAMING = /\bclassList\.(?:remove|contains)\(/g;
const TABLE = /^(?:KIND|SIZE|VARIANT)\b/;

/**
 * The words of the strings a script writes where a class goes: what follows each sink up to the
 * end of its expression, a top-level comma, semicolon or closing bracket. Read with literalWords,
 * so a string in a nested call or a conditional counts as well, and one in a comparison or in an
 * option of a helper does not.
 */
const COMPARED = /'[^'\n]*'\s*[!=]==?|[!=]==?\s*'[^'\n]*'/g;
const OPTION = /([{,]\s*)(?!(?:class|className|mix)\b)\w+\s*:\s*'[^'\n]*'/g;

// whether an expression broken at a line goes on to the next one: the line so far ends in an
// operator, or the next one starts with one, as a formatter wraps a long conditional
function continues(script: string, from: number, at: number): boolean {
  const before = script.slice(from, at).trimEnd();
  const after = script.slice(at).trimStart();

  return before === '' || /[=?:&|+(]$/.test(before) || /^[?:&|+.]/.test(after);
}

export function classPositionWords(script: string): string[] {
  return wordsAfter(script, NAMING).concat(classWritingWords(script));
}

/** The words of the strings a script writes where they put a class on an element. */
export function classWritingWords(script: string): string[] {
  return wordsAfter(script, WRITING);
}

/**
 * A script with its comments taken out, its strings left as they are: a class assignment that is
 * commented out writes nothing.
 */
export function withoutScriptComments(script: string): string {
  let out = '';
  let i = 0;

  while (i < script.length) {
    const char = script[i];
    const next = script[i + 1];

    if (char === '/' && next === '/') {
      const end = script.indexOf('\n', i);
      i = end < 0 ? script.length : end;
    } else if (char === '/' && next === '*') {
      const end = script.indexOf('*/', i + 2);
      i = end < 0 ? script.length : end + 2;
      out += ' ';
    } else if (char === '`' || char === "'" || char === '"') {
      let end = i + 1;

      while (end < script.length && script[end] !== char && (char === '`' || script[end] !== '\n')) {
        end += script[end] === '\\' ? 2 : 1;
      }
      // a quote with no partner on its line is an apostrophe in a regular expression, not a string
      const to = script[end] === char ? end + 1 : i + 1;
      out += script.slice(i, to);
      i = to;
    } else {
      out += char;
      i++;
    }
  }

  return out;
}

/**
 * The classes a script writes twice on one element: a name repeated among the plain strings a
 * classes() call is given, or within one of them. A name given twice under conditions, as in
 * `on ? 'a b' : 'a'`, is not a repeat.
 */
export function repeatedClasses(original: string): string[] {
  const script = withoutScriptComments(original);
  const repeated: string[] = [];

  for (const match of script.matchAll(/\bclasses\(/g)) {
    const args: string[] = [];
    let depth = 1;
    let start = match.index + match[0].length;
    let end = start;

    for (; end < script.length && depth > 0; end++) {
      const char = script[end];

      if (char === "'" || char === '"' || char === '`') {
        end = script.indexOf(char, end + 1);
        if (end < 0) {
          end = script.length;
        }
      } else if (char === '(' || char === '[' || char === '{') {
        depth++;
      } else if (char === ')' || char === ']' || char === '}') {
        depth--;
      }
      if ((depth === 1 && char === ',') || depth === 0) {
        args.push(script.slice(start, end).trim());
        start = end + 1;
      }
    }
    const words = args.filter((arg) => /^'[^']*'$/.test(arg)).flatMap((arg) => literalWords(arg, false));
    repeated.push(...words.filter((word, i) => words.indexOf(word) !== i));
  }

  return repeated;
}

function wordsAfter(original: string, sinks: RegExp): string[] {
  const script = withoutScriptComments(original);
  const words: string[] = [];

  for (const match of script.matchAll(sinks)) {
    // a sink that opens a bracket ends where that bracket closes
    const opens = /[([{]$/.test(match[0]);
    let depth = opens ? 1 : 0;
    let end = match.index + match[0].length;

    for (; end < script.length; end++) {
      const char = script[end];

      if (char === "'" || char === '"' || char === '`') {
        end = script.indexOf(char, end + 1);
        if (end < 0) {
          end = script.length;
        }
      } else if (char === '(' || char === '[' || char === '{') {
        depth++;
      } else if (char === ')' || char === ']' || char === '}') {
        if (--depth < 0) {
          break;
        }
        if (depth === 0 && opens) {
          break;
        }
      } else if (depth === 0 && (char === ',' || char === ';')) {
        break;
      } else if (depth === 0 && char === '\n' && !continues(script, match.index + match[0].length, end)) {
        break;
      }
    }
    // a string compared with something, as in `size === 'large' && …`, is a value and not a class,
    // and so is an option of a helper that makes the class, as in `buttonClassName({ kind: 'link' })`;
    // in a table every value is a class
    const compared = script.slice(match.index + match[0].length, end).replace(COMPARED, '');
    const expression = TABLE.test(match[0]) ? compared : compared.replace(OPTION, '$1');
    words.push(...literalWords(expression, false));
  }

  return words;
}

/** The text of a stylesheet that is neither a comment nor an @import. */
export function besidesImports(css: string): string {
  return withoutComments(css).replace(IMPORT, '').trim();
}

/**
 * Whether a selector can only match inside the node of last comments: some compound of it, outside
 * :not(), :is() and the like, has a class of the widget, and the node itself is not followed by a
 * sibling combinator, which would reach the site's own elements next to it.
 */
export function limitedTo(selector: string, widget: string): boolean {
  // an attribute selector holds no combinator, whatever spaces or signs its value has
  let plain = selector.replace(/\[[^\]]*\]/g, '[]');
  for (let previous = ''; previous !== plain;) {
    previous = plain;
    plain = plain.replace(/:[\w-]+\([^()]*\)/g, '');
  }

  return (
    new RegExp(`\\.${widget}(?:[-_][\\w-]+)?(?![\\w-])`).test(plain) &&
    !new RegExp(`\\.${widget}(?![\\w-])[^\\s>~+]*\\s*[~+]`).test(plain)
  );
}

/**
 * A script without its test ids, which are names the browser suite finds an element by and not
 * classes, even where one is spelled like a class.
 */
export function withoutTestIds(script: string): string {
  return script.replace(/(['"]?)data-testid\1\s*:\s*'[^'\n]*'|dataset\.testid\s*=\s*'[^'\n]*'/g, '');
}

/** Whether a name starts as one of the names does and goes on: `comment-body` after `comment`. */
export function extendsOneOf(word: string, names: string[]): boolean {
  return names.some((name) => word.startsWith(`${name}-`) || word.startsWith(`${name}_`));
}
