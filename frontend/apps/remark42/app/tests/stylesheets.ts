// what the tests of the stylesheets share: the widget's stylesheets and their declarations. There is
// no CSS parser here, on purpose: the widget's stylesheets are plain nested CSS, and a pattern reads
// every `property: value` in them

import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';

export type Stylesheet = { path: string; css: string };
export type Declaration = { property: string; value: string };

const app = join(import.meta.dirname!, '..');

export function withoutComments(css: string): string {
  return css.replace(/\/\*[\s\S]*?\*\//g, '');
}

/**
 * A stylesheet split at its `@name … { … }` blocks, comments left out: `outside` is the rest of
 * it, `inside` what those blocks hold, nested blocks included.
 */
export function splitAtRule(css: string, name: string): { outside: string; inside: string } {
  const plain = withoutComments(css);
  const opening = new RegExp(String.raw`@${name}\b[^{};]*\{`, 'gi');
  let outside = '';
  let inside = '';
  let from = 0;
  for (const match of plain.matchAll(opening)) {
    if (match.index < from) {
      continue;
    }
    outside += plain.slice(from, match.index);
    let depth = 1;
    let end = match.index + match[0].length;
    for (; end < plain.length && depth > 0; end++) {
      depth += plain[end] === '{' ? 1 : plain[end] === '}' ? -1 : 0;
    }
    inside += `${plain.slice(match.index + match[0].length, end - 1)}\n`;
    from = end;
  }

  return { outside: outside + plain.slice(from), inside };
}

/**
 * The parts of a value that are the arguments of a call to `name`, such as `rgb`, each with its
 * own nested calls in full: `rgb(calc(var(--r) * 2) 0 0)` gives `calc(var(--r) * 2) 0 0`.
 */
export function argumentsOf(value: string, name: RegExp): string[] {
  const opening = new RegExp(String.raw`(?<![\w-])(?:${name.source})\(`, 'gi');

  return Array.from(value.matchAll(opening), (match) => {
    const start = match.index + match[0].length;
    let depth = 1;
    let end = start;
    for (; end < value.length && depth > 0; end++) {
      depth += value[end] === '(' ? 1 : value[end] === ')' ? -1 : 0;
    }

    return value.slice(start, depth === 0 ? end - 1 : end);
  });
}

/** Every stylesheet of the widget, by its path under app/, written with forward slashes. */
export function stylesheets(): Stylesheet[] {
  return readdirSync(app, { recursive: true, encoding: 'utf8' })
    .filter((file) => file.endsWith('.css'))
    .sort()
    .map((file) => ({ path: file.replaceAll('\\', '/'), css: readFileSync(join(app, file), 'utf8') }));
}

/**
 * The declarations of a stylesheet in the order written, nested ones included, each value without
 * its `!important`. A selector is not taken for one, since what follows its colon runs into `{`
 * and a value ends at `;` or `}`.
 */
export function declarations(css: string): Declaration[] {
  return Array.from(
    withoutComments(css).matchAll(/(?<![\w-])(--[\w-]+|-?[a-zA-Z][\w-]*)\s*:\s*([^;{}]+)(?=[;}])/g),
    ([, property, value]) => ({ property, value: value.replace(/\s*!important\s*$/i, '').trim() }),
  );
}

/**
 * A value with what cannot hold a keyword or a colour taken out: quoted strings, url() and the
 * names of the variables it reads, so `url(#fade)` is no hex colour and `var(--align-left)` names
 * no side.
 */
export function bare(value: string): string {
  return value
    .replace(/"[^"]*"|'[^']*'/g, '""')
    .replace(/url\([^)]*\)/gi, 'url()')
    .replace(/--[\w-]+/g, '--x');
}
