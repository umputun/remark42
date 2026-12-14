import { describe, it } from 'node:test';
import assert from 'node:assert/strict';

// first, so the modules after it find a browser to read as they load
import '../../tests/browser-globals.ts';
import { StaticStore } from '../../common/static-store.ts';
import { sha1Hex } from '../../common/sha1.ts';
import type { User } from '../../common/types.ts';
import {
  getPersistedEmail,
  getProviders,
  getTokenInvalidReason,
  isCompleteToken,
  persistEmail,
  resetPersistedEmail,
  signInAddress,
  tokenStaysSignedIn,
} from './auth.utils.ts';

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

describe('getProviders', () => {
  it('puts email and anonymous with the forms and every other provider with the buttons', () => {
    StaticStore.config.auth_providers = ['github', 'email', 'google', 'anonymous'];
    assert.deepEqual(getProviders(), [['github', 'google'], ['email', 'anonymous']]);
  });
});

describe('getTokenInvalidReason', () => {
  it('accepts a token that has not expired', () => {
    assert.equal(getTokenInvalidReason(token({ exp: Date.now() / 1000 + 600 })), null);
  });

  it('names an expired token', () => {
    assert.equal(getTokenInvalidReason(token({ exp: Date.now() / 1000 - 600 })), 'expiredToken');
  });

  it('names a token it cannot read', () => {
    assert.equal(getTokenInvalidReason('not a token'), 'invalidToken');
  });
});

describe('isCompleteToken', () => {
  it('waits for the whole signature', () => {
    assert.equal(isCompleteToken(`header.payload.${'s'.repeat(43)}`), true);
    assert.equal(isCompleteToken(`header.payload.${'s'.repeat(42)}`), false);
    assert.equal(isCompleteToken('header.payload'), false);
  });
});

describe('the address kept for an email sign-in', () => {
  const reader = (address: string) => ({ id: `email_${sha1Hex(address)}` }) as User;

  it('is kept and cleared', () => {
    persistEmail('r@example.com');
    assert.equal(getPersistedEmail(), 'r@example.com');
    resetPersistedEmail();
    assert.equal(getPersistedEmail(), '');
  });

  it('belongs to the reader who signed in with it', () => {
    persistEmail('r@example.com');
    assert.equal(signInAddress(reader('r@example.com')), 'r@example.com');
    assert.equal(signInAddress(reader('other@example.com')), '');
    assert.equal(signInAddress(null), '');
  });

  it('is left out when the subscription would refuse it', () => {
    persistEmail('r?x@example.com');
    assert.equal(signInAddress(reader('r?x@example.com')), '');
    resetPersistedEmail();
  });
});
