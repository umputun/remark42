import assert from 'node:assert/strict';
import { describe, it, type Mock } from 'node:test';

import { resolveBaseUrl } from './base-url.ts';

/**
 * The host comes from the embedding page, so it is attacker-controlled wherever that page is, and
 * whatever survives this check becomes the origin every request and the iframe src are built from.
 * The page protocol is just an argument here, so every combination is one line.
 */
/** The message each console.error call carried, which is the part these cases assert on. */
function messages(spy: Mock<typeof console.error>): string[] {
  return spy.mock.calls.map((call) => String(call.arguments[0]));
}

describe('resolveBaseUrl', () => {
  it('accepts an http host on an http page', (t) => {
    const errors = t.mock.method(console, 'error', () => {});

    assert.equal(resolveBaseUrl('http://example.com', 'http:'), 'http://example.com');
    assert.equal(errors.mock.callCount(), 0);
  });

  it('accepts an https host on an https page', (t) => {
    const errors = t.mock.method(console, 'error', () => {});

    assert.equal(resolveBaseUrl('https://example.com', 'https:'), 'https://example.com');
    assert.equal(errors.mock.callCount(), 0);
  });

  it('keeps the host exactly as given, path and port included', (t) => {
    t.mock.method(console, 'error', () => {});

    assert.equal(resolveBaseUrl('http://example.com:8080/sub', 'http:'), 'http://example.com:8080/sub');
  });

  it('says so when the widget was not configured at all', () => {
    assert.throws(() => resolveBaseUrl(undefined, 'http:'), /remark_config.host wasn't configured/);
  });

  it('treats an empty host as unconfigured instead of as a url', () => {
    assert.throws(() => resolveBaseUrl('', 'http:'), /remark_config.host wasn't configured/);
  });

  // mixed content is the browser's call, not this function's: refusing here would take the widget
  // down over an arrangement that may well be intended
  it('reports a protocol mismatch but still returns the host', (t) => {
    const errors = t.mock.method(console, 'error', () => {});

    assert.equal(resolveBaseUrl('https://example.com', 'http:'), 'https://example.com');
    assert.deepEqual(messages(errors), ['Remark42: Protocol mismatch.']);
  });

  it('reports the mismatch in the other direction too', (t) => {
    const errors = t.mock.method(console, 'error', () => {});

    assert.equal(resolveBaseUrl('http://example.com', 'https:'), 'http://example.com');
    assert.deepEqual(messages(errors), ['Remark42: Protocol mismatch.']);
  });

  // this is the guard that matters: whatever comes back is used as the widget's own origin, so a
  // scheme that executes would run as the page
  it('refuses a javascript url', (t) => {
    const errors = t.mock.method(console, 'error', () => {});

    // the scheme is the input under test
    assert.throws(() => resolveBaseUrl('javascript:alert(1)', 'http:'), /Invalid host URL/);
    assert.ok(messages(errors).includes('Remark42: Wrong protocol in host URL.'));
  });

  it('refuses a data url', (t) => {
    t.mock.method(console, 'error', () => {});

    assert.throws(() => resolveBaseUrl('data:text/html,<script>alert(1)</script>', 'http:'), /Invalid host URL/);
  });

  it('refuses other schemes that are not http', (t) => {
    t.mock.method(console, 'error', () => {});

    for (const host of ['ftp://example.com', 'file:///etc/passwd', 'ws://example.com', 'blob:http://example.com/x']) {
      assert.throws(() => resolveBaseUrl(host, 'http:'), /Invalid host URL/, host);
    }
  });

  it('refuses a protocol-relative host, which has no protocol to check', (t) => {
    t.mock.method(console, 'error', () => {});

    assert.throws(() => resolveBaseUrl('//example.com', 'http:'), /Invalid host URL/);
  });

  it('refuses a bare hostname', (t) => {
    t.mock.method(console, 'error', () => {});

    assert.throws(() => resolveBaseUrl('example.com', 'http:'), /Invalid host URL/);
  });

  it('refuses something that is not a url at all', (t) => {
    t.mock.method(console, 'error', () => {});

    assert.throws(() => resolveBaseUrl('not a url', 'http:'), /Invalid host URL/);
  });

  // the check compares exactly and not by prefix: a scheme whose name merely begins with those
  // four letters is not http, and whatever survives here becomes the widget's own origin
  it('refuses a scheme merely starting with http', (t) => {
    t.mock.method(console, 'error', () => {});

    assert.throws(() => resolveBaseUrl('httpx://example.com', 'http:'), /Invalid host URL/);
    assert.throws(() => resolveBaseUrl('https-x://example.com', 'http:'), /Invalid host URL/);
  });

  // the widget appends its request paths to the host as text, so a host ending in a fragment or in
  // an open query would send every request, with the reader's session, to the one url it names
  it('refuses a host carrying a query or a fragment, even an empty one', (t) => {
    const errors = t.mock.method(console, 'error', () => {});

    for (
      const host of [
        'https://example.com/api/v1/admin/wait?site=blog#',
        'https://example.com/api/v1/user?site=blog&x=',
        'https://example.com/sub?',
        'https://example.com/sub#',
      ]
    ) {
      assert.throws(() => resolveBaseUrl(host, 'https:'), /Invalid host URL/, host);
    }
    assert.ok(messages(errors).includes('Remark42: Wrong character in host URL.'));
  });

  it('refuses a host with a closing parenthesis or an encoded slash', (t) => {
    const errors = t.mock.method(console, 'error', () => {});

    const hosts = ['https://example.com/a)b', 'https://example.com/a%2Fb', 'https://example.com/a%2fb'];
    for (const host of [...hosts, 'https://example.com/a%5Cb', 'https://example.com/a%5cb']) {
      assert.throws(() => resolveBaseUrl(host, 'https:'), /Invalid host URL/, host);
    }
    assert.ok(messages(errors).includes('Remark42: Wrong character in host URL.'));
  });

  it('accepts the base paths an instance can be served under', () => {
    const paths = ['/', '/remark42', '/remark42/', '/a/b-c_d.e~f', '/my%20comments', '/%D0%B1%D0%BB%D0%BE%D0%B3'];
    for (const path of paths) {
      assert.equal(resolveBaseUrl(`https://example.com${path}`, 'https:'), `https://example.com${path}`);
    }
  });
});
