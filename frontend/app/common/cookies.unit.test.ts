import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

// first, so the modules after it find a browser to read as they load
import '../tests/browser-globals.ts';
import { authCookieForms, clearAuthCookie, readCookies } from './cookies.ts';

describe('readCookies', () => {
  // a site's own cookie on the parent domain comes first when it is older than remark42's
  it('reads every cookie of the name, in the order listed', () => {
    assert.deepEqual(readCookies('XSRF-TOKEN', 'XSRF-TOKEN=site; a=1; XSRF-TOKEN=ours'), ['site', 'ours']);
  });

  it('returns nothing when the cookie is absent', () => {
    assert.deepEqual(readCookies('XSRF-TOKEN', 'a=1'), []);
    assert.deepEqual(readCookies('XSRF-TOKEN', ''), []);
  });

  it('does not let a name suffix or prefix match another cookie', () => {
    assert.deepEqual(readCookies('XSRF-TOKEN', 'MY-XSRF-TOKEN=a; XSRF-TOKEN-2=b; __Host-XSRF-TOKEN-EMBEDDED=c'), []);
  });

  it('decodes each value and hands a malformed one back raw', () => {
    assert.deepEqual(readCookies('JWT', 'JWT=a%3Bb; JWT=%E0%A4%A; JWT='), ['a;b', '%E0%A4%A', '']);
  });

  it('keeps an equals sign inside the value', () => {
    assert.deepEqual(readCookies('JWT', 'JWT=a=b'), ['a=b']);
  });
});

/**
 * The attributes decide whether the write reaches the cookie at all, and the arrangement they exist
 * for, the widget embedded on another origin over https, is the one no local browser has. Both sides
 * of that branch are reachable here because the third-party flag is an argument
 */
describe('authCookieForms', () => {
  const strict = 'path=/; sameSite=Strict';
  const none = 'path=/; sameSite=None; secure';

  it('is strict when the widget shares its page origin', () => {
    assert.deepEqual(authCookieForms(false, true, false), [`${strict}; secure`]);
    assert.deepEqual(authCookieForms(false, false, false), [strict]);
  });

  it('is the partitioned form in a third-party frame', () => {
    assert.deepEqual(authCookieForms(true, true, false), [`${none}; partitioned`]);
  });

  // SameSite=None without Secure is rejected outright, and so is Partitioned
  it('claims no attribute it cannot have over http', () => {
    assert.deepEqual(authCookieForms(true, false, true), [strict]);
  });

  it('is both forms when asked for, the one of this context first', () => {
    assert.deepEqual(authCookieForms(true, true, true), [`${none}; partitioned`, none]);
    assert.deepEqual(authCookieForms(false, true, true), [`${strict}; secure`, `${strict}; secure; partitioned`]);
  });
});

describe('clearAuthCookie', () => {
  it('writes an empty value that has expired', () => {
    Object.assign(globalThis, { document: { cookie: '' } });
    clearAuthCookie('XSRF-TOKEN');
    assert.match(document.cookie, /^XSRF-TOKEN=; path=\/; .*; expires=Thu, 01 Jan 1970 00:00:00 GMT$/);
  });
});
