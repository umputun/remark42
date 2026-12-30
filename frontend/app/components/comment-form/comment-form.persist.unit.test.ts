import assert from 'node:assert/strict';
import { beforeEach, describe, it } from 'node:test';

// first, so the modules after it find a browser to read as they load
import '../../tests/browser-globals.ts';
import { dropEdit, editSaved, editText, keepEdit } from './comment-form.persist.ts';

describe('the text of an unsaved edit', () => {
  beforeEach(() => dropEdit('c1'));

  it('is what the next form of the same comment starts from, until it is dropped', () => {
    assert.equal(editText('c1', 'A'), 'A');
    keepEdit('c1', 'A', 'draft');
    assert.equal(editText('c1', 'A'), 'draft');
    assert.equal(editText('c2', 'A'), 'A');
    dropEdit('c1');
    assert.equal(editText('c1', 'A'), 'A');
  });

  it('gives way to a text published after the edit began, also when typed on since', () => {
    keepEdit('c1', 'A', 'draft');
    keepEdit('c1', 'B', 'draft!');
    assert.equal(editText('c1', 'B'), 'B');
    keepEdit('c1', 'B', 'another draft');
    assert.equal(editText('c1', 'B'), 'another draft');
  });

  it('outlives a load that leaves the published text out', () => {
    keepEdit('c1', 'A', 'draft');
    assert.equal(editText('c1', undefined), 'draft');
    keepEdit('c1', undefined, 'draft!');
    assert.equal(editText('c1', 'A'), 'draft!');
  });

  it('is gone once saved, and does not come back when the comment is changed back', () => {
    keepEdit('c1', 'A', 'B');
    editSaved('c1', 'B');
    assert.equal(editText('c1', 'A'), 'A');
  });

  it('is kept over the save of an earlier one', () => {
    keepEdit('c1', 'A', 'C');
    editSaved('c1', 'B');
    assert.equal(editText('c1', 'B'), 'C');
    keepEdit('c1', 'B', 'C!');
    assert.equal(editText('c1', 'B'), 'C!');
  });
});
