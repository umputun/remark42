import '../../tests/browser-globals.ts';

import { describe, it } from 'node:test';
import assert from 'node:assert/strict';

import { displayWebsite, safeWebsite } from './profile-website.ts';

// the unsafe schemes are test data that must be rejected, never followed
const SCRIPT_URL = ['javascript', 'alert(1)'].join(':');

describe('safeWebsite', () => {
  it('keeps absolute http and https links to a domain', () => {
    assert.equal(safeWebsite('https://www.example.com/blog/'), 'https://www.example.com/blog/');
    assert.equal(safeWebsite('http://example.com'), 'http://example.com/');
  });

  it('drops empty, unsafe and non-domain addresses', () => {
    for (
      const value of [
        undefined,
        '',
        SCRIPT_URL,
        'ftp://example.com',
        'example.com',
        'http://localhost',
        'http://app.localhost',
        'http://127.1',
        'http://0x7f.0.0.1',
        'http://[::1]',
        'https://user:pass@example.com',
      ]
    ) {
      assert.equal(safeWebsite(value), null, String(value));
    }
  });
});

describe('displayWebsite', () => {
  it('shows host and path without scheme, www and trailing slash', () => {
    assert.equal(displayWebsite('https://www.example.com/blog/'), 'example.com/blog');
    assert.equal(displayWebsite('https://example.com/'), 'example.com');
    assert.equal(displayWebsite('https://example.com/a?b=c'), 'example.com/a?b=c');
  });
});
