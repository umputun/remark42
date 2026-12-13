import { describe, it } from 'node:test';
import assert from 'node:assert/strict';

// first, so the modules after it find a browser to read as they load
import '../../tests/browser-globals.ts';
import { tokenStaysSignedIn } from './auth.utils.ts';

/** a token with these claims, signed with nothing: only the payload is read */
function token(claims: Record<string, unknown>): string {
  const payload = btoa(JSON.stringify(claims)).replace(/=+$/, '').replace(/\+/g, '-').replace(/\//g, '_');
  return `header.${payload}.signature`;
}

describe('tokenStaysSignedIn', () => {
  it('signs in for the session when the email was asked for with session cookies', () => {
    assert.equal(tokenStaysSignedIn(token({ sess_only: true, handshake: { id: 'reader::r@example.com' } })), false);
  });

  it('stays signed in when the email was asked for without them', () => {
    assert.equal(tokenStaysSignedIn(token({ handshake: { id: 'reader::r@example.com' } })), true);
  });

  it('asks for session cookies with a token it cannot read', () => {
    assert.equal(tokenStaysSignedIn('not a token'), false);
    assert.equal(tokenStaysSignedIn('header.!!!.signature'), false);
  });
});
