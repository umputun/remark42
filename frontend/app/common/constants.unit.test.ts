import assert from 'node:assert/strict';
import { afterEach, beforeEach, describe, it } from 'node:test';

import { refuseStorage } from '../tests/browser-globals.ts';

/** whether the widget takes the storage as available when it loads now; the query makes each load a new one */
let loads = 0;
const availableNow = async (): Promise<boolean> =>
  (await import(`./constants.ts?load=${++loads}`)).IS_STORAGE_AVAILABLE;

describe('IS_STORAGE_AVAILABLE', () => {
  const storage = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')!;
  beforeEach(() => localStorage.setItem('kept', 'before'));
  afterEach(() => {
    refuseStorage(false);
    Object.defineProperty(globalThis, 'localStorage', storage);
    localStorage.removeItem('kept');
  });

  it('is true for a storage that takes a write', async () => {
    assert.equal(await availableNow(), true);
  });

  it('is true for a full storage, which can still be read', async () => {
    refuseStorage();
    assert.equal(await availableNow(), true);
  });

  it('is false for a storage with no room at all', async () => {
    localStorage.removeItem('kept');
    refuseStorage();
    assert.equal(await availableNow(), false);
  });

  it('is false where the browser refuses access', async () => {
    Object.defineProperty(globalThis, 'localStorage', {
      configurable: true,
      get() {
        throw new Error('SecurityError');
      },
    });
    assert.equal(await availableNow(), false);
  });
});
