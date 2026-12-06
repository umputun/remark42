import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, relative } from 'node:path';
import { describe, it } from 'node:test';

import {
  checkModule,
  extractSnippets,
  literalEnd,
  root,
  snippetErrors,
  snippetSources,
} from './check-config-snippets.ts';

describe('literalEnd', () => {
  it('ends at the brace that closes the opening one', () => {
    const text = 'x = { a: { b: 1 } }; y = {}';
    assert.equal(text.slice(4, literalEnd(text, 4)), '{ a: { b: 1 } }');
  });

  it('skips braces inside strings and comments', () => {
    const text = `{ a: '}', b: "{", c: \`}\`, // }\n d: 1 /* } */ }`;
    assert.equal(literalEnd(text, 0), text.length);
  });

  it('reports a literal that is never closed', () => {
    assert.equal(literalEnd('{ a: { b: 1 }', 0), -1);
  });
});

describe('extractSnippets', () => {
  it('finds every literal with the line it opens on', () => {
    const text =
      'one\n<script>\n  var remark_config = {\n    site_id: "a",\n  };\n</script>\nwindow.remark_config = { site_id: "b" };\n';
    const { snippets, errors } = extractSnippets('page.html', text);
    assert.deepEqual(errors, []);
    assert.deepEqual(snippets, [
      { path: 'page.html', line: 3, literal: '{\n    site_id: "a",\n  }' },
      { path: 'page.html', line: 7, literal: '{ site_id: "b" }' },
    ]);
  });

  it('reports a literal that is not closed', () => {
    const { snippets, errors } = extractSnippets('doc.md', 'a\nvar remark_config = { site_id: "a",\n');
    assert.deepEqual(snippets, []);
    assert.deepEqual(errors, ['doc.md:2: the remark_config literal is not closed']);
  });
});

describe('snippetErrors', () => {
  const snippets = [
    {
      path: join(root, 'a.md'),
      line: 10,
      literal: '{\n  site_id: "a",\n  theme: theme,\n  host: remrakBase,\n}',
    },
    { path: join(root, 'b.html'), line: 4, literal: '{ site_idd: "b", host: s }' },
  ];
  const module = checkModule(snippets, '/x/global.d.ts');
  const error = (code: number, message: string, line: number, file = '/repo/$deno$eval.ts') =>
    `TS${code} [ERROR]: ${message}\n    some code\n    ~~~~\n    at file://${file}:${line}:3\n\n`;
  const canary = error(2322, "Type 'number' is not assignable to type 'string'.", module.canary);

  it('places each literal, and the canary after them, on the module line it records', () => {
    const lines = module.source.split('\n');
    assert.equal(lines[module.starts[0] - 1], 'window.remark_config = {');
    assert.equal(lines[module.starts[1] - 1], 'window.remark_config = { site_idd: "b", host: s };');
    assert.equal(lines[module.canary - 1], 'window.remark_config = { site_id: 1 };');
  });

  it('names the file and line of the snippet an error is in', () => {
    const output = error(
      2561,
      "Object literal may only specify known properties, but 'site_idd' does not exist.",
      module.starts[1],
    ) +
      error(2322, "Type 'number' is not assignable to type 'string'.", module.starts[0] + 1) + canary;
    assert.deepEqual(snippetErrors(output, snippets, module), {
      errors: [
        `b.html:4: Object literal may only specify known properties, but 'site_idd' does not exist.`,
        `a.md:11: Type 'number' is not assignable to type 'string'.`,
      ],
      canaryRejected: true,
    });
  });

  it('leaves out the names of pageVariables, and no other', () => {
    const output = error(2304, "Cannot find name 'theme'.", module.starts[0] + 2) +
      error(2552, "Cannot find name 'remrakBase'. Did you mean 'remarkBase'?", module.starts[0] + 3) +
      error(2304, "Cannot find name 's'.", module.starts[1]) + canary;
    assert.deepEqual(snippetErrors(output, snippets, module), {
      errors: [
        `a.md:13: Cannot find name 'remrakBase'. Did you mean 'remarkBase'?`,
        `b.html:4: Cannot find name 's'.`,
      ],
      canaryRejected: true,
    });
  });

  it('reports an error in the declarations, and a canary that was not rejected', () => {
    const output = error(2304, "Cannot find name 'ThemeSettingg'.", 35, '/repo/app/typings/global.d.ts');
    assert.deepEqual(snippetErrors(output, snippets, module), {
      errors: [`file:///repo/app/typings/global.d.ts:35: Cannot find name 'ThemeSettingg'.`],
      canaryRejected: false,
    });
  });
});

describe('snippetSources', () => {
  it('reads the documentation, the demo pages and the browser suite pages, and no other page', () => {
    const base = mkdtempSync(join(tmpdir(), 'snippets-'));
    try {
      const files = [
        'site/content/docs/a/index.md',
        'site/content/docs/b.md',
        'site/content/docs/c.html',
        'backend/app/webassets/assets/index.html',
        'backend/app/webassets/assets/counter.html',
        'backend/app/webassets/assets/last-comments.html',
        'backend/app/webassets/assets/iframe.html',
        'e2e/hostsite/post.html',
        'e2e/hostsite/embed.js',
      ];
      for (const file of files) {
        mkdirSync(dirname(join(base, file)), { recursive: true });
        writeFileSync(join(base, file), '');
      }
      assert.deepEqual(snippetSources(base).map((path) => relative(base, path)), [
        'backend/app/webassets/assets/counter.html',
        'backend/app/webassets/assets/index.html',
        'backend/app/webassets/assets/last-comments.html',
        'e2e/hostsite/post.html',
        'site/content/docs/a/index.md',
        'site/content/docs/b.md',
      ]);
    } finally {
      rmSync(base, { recursive: true });
    }
  });
});
