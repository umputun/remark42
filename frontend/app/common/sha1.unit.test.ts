import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import { sha1Hex } from './sha1.ts';

describe('sha1Hex', () => {
  it('gives the digests of the standard vectors', () => {
    assert.equal(sha1Hex(''), 'da39a3ee5e6b4b0d3255bfef95601890afd80709');
    assert.equal(sha1Hex('abc'), 'a9993e364706816aba3e25717850c26c9cd0d89d');
    // 56 bytes, which pushes the length into a second block
    assert.equal(
      sha1Hex('abcdbcdecdefdefgefghfghighijhijkijkljklmklmnlmnomnopnopq'),
      '84983e441c3bd26ebaae4aa1f95129e5e54670f1',
    );
    assert.equal(sha1Hex('a'.repeat(1000)), '291e9a6c66994949b57ba5e650361e98fc36b1ba');
  });

  it('hashes the UTF-8 bytes of the text', () => {
    assert.equal(sha1Hex('анна@пример.рф'), '6d93c246efa5a4845299b8c371737c7f554285f0');
  });

  // the id the server gives the reader who signs in as good@example.com, from rest_private_test.go
  it('matches the id of a reader signed in by email', () => {
    assert.equal(`email_${sha1Hex('good@example.com')}`, 'email_f5dfe9d2e6bd75fc74ea5fabf273b45b5baeb195');
  });
});
