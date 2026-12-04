import { spawnSync } from 'node:child_process';
import { readdirSync, readFileSync } from 'node:fs';
import { join, relative } from 'node:path';
import process from 'node:process';
import { pathToFileURL } from 'node:url';

import { app } from './translations.ts';

/** The repository's root, three levels above the widget. */
export const root = join(app, '..', '..', '..');

/** A `remark_config = { ... }` object literal as a page or the documentation writes it. */
export type Snippet = { path: string; line: number; literal: string };

/**
 * The names a snippet may use without declaring them: the variables the demo page, index.html,
 * declares above its configuration. Any other name the type check cannot find is an error.
 *
 * What the check does not cover: the value of a listed variable, which is not typed and so passes
 * whatever it holds; a configuration written in another shape, such as `window.remark_config =
 * config` or one filled in by a template; and the served pages that build their configuration from
 * the URL (comments.html, iframe.html, deleteme.html), which are not read.
 */
export const pageVariables = ['remarkBase', 'theme'];

/**
 * Where site owners copy their configuration from, under the repository at `base`: the
 * documentation, the demo pages the server serves and the pages the browser suite embeds the widget
 * in. The other served pages build their configuration from the URL and are not examples of it.
 */
export function snippetSources(base: string = root): string[] {
  const docs = join(base, 'site', 'content');
  const hostsite = join(base, 'e2e', 'hostsite');
  return [
    ...readdirSync(docs, { recursive: true, encoding: 'utf8' })
      .filter((name) => name.endsWith('.md'))
      .map((name) => join(docs, name)),
    ...['index.html', 'counter.html', 'last-comments.html'].map((name) =>
      join(base, 'backend', 'app', 'webassets', 'assets', name)
    ),
    ...readdirSync(hostsite)
      .filter((name) => name.endsWith('.html'))
      .map((name) => join(hostsite, name)),
  ].sort();
}

/**
 * The end of the object literal opening at `start`, past its closing brace, or -1 when it is not
 * closed. Strings and comments are skipped so that a brace inside them does not count.
 */
export function literalEnd(text: string, start: number): number {
  let depth = 0;
  for (let i = start; i < text.length; i++) {
    const c = text[i];
    if (c === '"' || c === "'" || c === '`') {
      for (i++; i < text.length && text[i] !== c; i++) {
        if (text[i] === '\\') i++;
      }
    } else if (c === '/' && text[i + 1] === '/') {
      i = text.indexOf('\n', i);
      if (i < 0) return -1;
    } else if (c === '/' && text[i + 1] === '*') {
      i = text.indexOf('*/', i + 2);
      if (i < 0) return -1;
      i++;
    } else if (c === '{') {
      depth++;
    } else if (c === '}' && --depth === 0) {
      return i + 1;
    }
  }
  return -1;
}

/** Every `remark_config = { ... }` in a file, with the line its literal opens on. */
export function extractSnippets(path: string, text: string): { snippets: Snippet[]; errors: string[] } {
  const snippets: Snippet[] = [];
  const errors: string[] = [];
  for (const match of text.matchAll(/\bremark_config\s*=\s*\{/g)) {
    const start = match.index! + match[0].length - 1;
    const line = text.slice(0, start).split('\n').length;
    const end = literalEnd(text, start);
    if (end < 0) {
      errors.push(`${path}:${line}: the remark_config literal is not closed`);
      continue;
    }
    snippets.push({ path, line, literal: text.slice(start, end) });
  }
  return { snippets, errors };
}

/** A module of snippets to type-check, and where in it each literal sits. */
export type CheckModule = { source: string; starts: number[]; canary: number };

/**
 * A literal the type must reject. If it passes, `window.remark_config` is not typed by
 * `RemarkConfig` at all, as when the declarations no longer resolve, and every snippet would pass.
 */
export const canaryLiteral = '{ site_id: 1 }';

/**
 * A module assigning each literal to `window.remark_config`, typed by the widget's declarations,
 * and the canary last. Each assignment sits in an exported function, so nothing runs and nothing is
 * unused; `starts` holds the module line each literal opens on, in the order of `snippets`, and
 * `canary` the canary's line.
 */
export function checkModule(snippets: Snippet[], declarations: string): CheckModule {
  let source = `import type {} from '${pathToFileURL(declarations).href}';\n`;
  const starts: number[] = [];
  const assign = (name: string, literal: string) => {
    source += `export function ${name}(): void {\n`;
    const line = source.split('\n').length;
    source += `window.remark_config = ${literal};\n}\n`;
    return line;
  };
  snippets.forEach((snippet, i) => starts.push(assign(`snippet${i}`, snippet.literal)));
  const canary = assign('canary', canaryLiteral);
  return { source, starts, canary };
}

/**
 * The type errors in the checker's output, each named by the snippet's file and line, and whether
 * the canary was rejected. A name the snippet takes from its page, such as a variable holding the
 * theme, cannot be found outside it and is not an error of the configuration; it is left out when
 * it is one of `pageVariables`. Any other unknown name, a misspelt one or one in the declarations,
 * is an error.
 */
export function snippetErrors(
  output: string,
  snippets: Snippet[],
  module: CheckModule,
): { errors: string[]; canaryRejected: boolean } {
  const errors: string[] = [];
  let canaryRejected = false;
  for (const block of output.split(/^(?=TS\d+ \[ERROR\])/m)) {
    const code = block.match(/^TS(\d+) \[ERROR\]/)?.[1];
    if (!code) continue;
    const message = block.split('\n')[0].replace(/^TS\d+ \[ERROR\]: /, '');
    // the first location is the error's own; a later one points at the declaration involved
    const at = block.match(/^ {4}at (\S+):(\d+):\d+$/m);
    if (!at || !at[1].endsWith('/$deno$eval.ts')) {
      errors.push(`${at ? `${at[1]}:${at[2]}` : 'unknown location'}: ${message}`);
      continue;
    }
    const line = Number(at[2]);
    if (line === module.canary) {
      canaryRejected = true;
      continue;
    }
    let i = module.starts.length - 1;
    while (i >= 0 && module.starts[i] > line) i--;
    if (i < 0) {
      errors.push(`line ${line} of the generated module: ${message}`);
      continue;
    }
    const snippet = snippets[i];
    const name = message.match(/^Cannot find name '([\w$]+)'/)?.[1];
    if ((code === '2304' || code === '2552') && name && pageVariables.includes(name)) {
      continue;
    }
    errors.push(`${relative(root, snippet.path)}:${snippet.line + line - module.starts[i]}: ${message}`);
  }
  return { errors, canaryRejected };
}

if (import.meta.main) {
  const snippets: Snippet[] = [];
  const errors: string[] = [];
  for (const path of snippetSources()) {
    const found = extractSnippets(path, readFileSync(path, 'utf8'));
    snippets.push(...found.snippets);
    errors.push(...found.errors);
  }
  // an extraction that finds nothing would pass every page, a page that lost its config included
  if (!snippets.length) {
    errors.push('no remark_config snippet found');
  }

  const module = checkModule(snippets, join(app, 'app', 'typings', 'global.d.ts'));
  const checked = spawnSync(
    'deno',
    ['eval', '--check', '--ext', 'ts', '--no-remote', '--no-npm', '--config', join(root, 'deno.json'), module.source],
    { cwd: app, encoding: 'utf8', env: { ...process.env, NO_COLOR: '1' } },
  );
  const output = `${checked.stdout}${checked.stderr}`;
  const result = snippetErrors(output, snippets, module);
  errors.push(...result.errors);
  // the canary passed: the snippets were not checked against RemarkConfig, or not checked at all,
  // as when the module does not parse
  if (!result.canaryRejected) {
    errors.push(`the type check did not reject ${canaryLiteral}, so nothing was checked:\n${output}`);
  }

  if (errors.length) {
    console.error(errors.join('\n'));
    process.exit(1);
  }
  console.log(
    `${snippets.length} remark_config snippets checked in ${new Set(snippets.map((s) => s.path)).size} files`,
  );
}
