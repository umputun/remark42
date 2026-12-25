/**
 * Reading and writing a JSON value in sessionStorage, which the Telegram subscription uses to keep
 * its state across reloads.
 *
 * Kept as a decoder over whatever sessionStorage happens to hold, testable as what it is. The
 * interesting cases are the ones a browser test cannot produce on purpose -- a value that is not
 * JSON, a stored `null`, a key that was never written -- and each of them decides whether a caller
 * gets its initial value or something it cannot use.
 *
 * `storage` is passed in instead of being read from the global, so a test needs no browser; the
 * Telegram subscription hands in `sessionStorage`.
 */

/** The part of the Storage interface used here, so a plain object satisfies it in a test. */
export type SessionStore = Pick<Storage, 'getItem' | 'setItem'>;

/**
 * Reads a stored value, falling back to initial whenever the stored one cannot be used.
 *
 * A missing key and unparsable content are the same answer on purpose: both mean there is nothing
 * to restore. A stored `null` is not the same, and is returned, since a caller that wrote null
 * meant it.
 */
export function readStored<T>(storage: SessionStore, key: string, initial?: T): T | undefined {
  const item = storage.getItem(key);

  if (item === null) {
    return initial;
  }

  try {
    return JSON.parse(item) as T;
  } catch {
    return initial;
  }
}

/**
 * Writes a value under key, in the form readStored expects to find. A full storage is reported and
 * costs the value alone, since the caller has more to do than to store it.
 */
export function writeStored<T>(storage: SessionStore, key: string, value: T): void {
  try {
    storage.setItem(key, JSON.stringify(value));
  } catch (e) {
    console.error(`remark42: error on write ${key} to sessionStorage`, e);
  }
}
