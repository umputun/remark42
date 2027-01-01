import assert from 'node:assert/strict';
import { afterEach, it } from 'node:test';

import { commentNode } from './comment-node.ts';

/** an element of the page, in the text of a comment or not */
const node = (id: string, inText: boolean) => ({
  id,
  closest: (selector: string) => (inText && selector === '.raw-content' ? {} : null),
});

const page = globalThis as { document?: unknown };

afterEach(() => {
  delete page.document;
});

it('finds a comment by its id, and nothing in the text of a comment', () => {
  const [inText, comment] = [node('remark42__comment-1', true), node('remark42__comment-1', false)];
  page.document = {
    querySelectorAll: () => [node('remark42__comment-2', false), inText, comment, node('remark42__comment-3', true)],
  };

  assert.equal(commentNode('remark42__comment-1'), comment);
  assert.equal(commentNode('remark42__comment-3'), undefined);
});
