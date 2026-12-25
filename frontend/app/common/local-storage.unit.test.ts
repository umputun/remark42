import assert from 'node:assert/strict';
import { describe, it, mock } from 'node:test';

// first, so the module after it finds a browser to read as it loads
import { refuseStorage } from '../tests/browser-globals.ts';
import { getItem, setItem } from './local-storage.ts';

describe('setItem', () => {
  it('keeps what was stored when the browser refuses a write, and reports it', () => {
    const report = mock.method(console, 'error', () => undefined);
    setItem('kept', 'before');
    assert.equal(report.mock.callCount(), 0);

    refuseStorage();
    setItem('kept', 'after');
    refuseStorage(false);

    assert.equal(getItem('kept'), 'before');
    assert.equal(report.mock.callCount(), 1);
    report.mock.restore();
  });
});
