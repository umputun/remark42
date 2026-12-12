import { describe, it } from 'node:test';
import assert from 'node:assert/strict';

import { isSchemaItem } from './schema-item.ts';

describe('isSchemaItem', () => {
  it('describes a comment whose text the page shows as written', () => {
    assert.equal(isSchemaItem({}), true);
    assert.equal(isSchemaItem({ delete: false, pendingApproval: false, hidden: false }), true);
  });

  it('leaves out a deleted, a held and a hidden comment', () => {
    assert.equal(isSchemaItem({ delete: true }), false);
    assert.equal(isSchemaItem({ pendingApproval: true }), false);
    assert.equal(isSchemaItem({ hidden: true }), false);
  });
});
