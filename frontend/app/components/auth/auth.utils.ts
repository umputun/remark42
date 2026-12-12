import { isJwtExpired } from '../../common/fetcher-core.ts';
import { StaticStore } from '../../common/static-store.ts';
import { sha1Hex } from '../../common/sha1.ts';
import type { FormProvider, OAuthProvider, User } from '../../common/types.ts';

import type { messages } from './auth.messages.ts';
import { getItem, setItem } from '../../common/local-storage.ts';
import { LS_EMAIL_KEY } from '../../common/constants.ts';

export function getProviders(): [OAuthProvider[], FormProvider[]] {
  const oauthProviders: OAuthProvider[] = [];
  const formProviders: FormProvider[] = [];

  StaticStore.config.auth_providers.forEach((p) => {
    p === 'email' || p === 'anonymous'
      ? formProviders.push(p as FormProvider)
      : oauthProviders.push(p as OAuthProvider);
  });

  return [oauthProviders, formProviders];
}

export function getTokenInvalidReason(token: string): null | keyof typeof messages {
  try {
    if (isJwtExpired(token)) {
      return 'expiredToken';
    }
  } catch {
    return 'invalidToken';
  }

  return null;
}

/**
 * Whether the text is a whole signed token. The expiry is read from the payload, which parses
 * as soon as it is complete, so without this a token still being typed or pasted in pieces would
 * count as ready before its signature is there. 43 characters is the shortest signature a JWT
 * carries, the HMAC-SHA256 one the backend issues
 */
export function isCompleteToken(token: string): boolean {
  return /^[\w-]+\.[\w-]+\.[\w-]{43,}$/.test(token);
}

export function persistEmail(email: string) {
  setItem(LS_EMAIL_KEY, email);
}

export function getPersistedEmail() {
  return getItem(LS_EMAIL_KEY) || '';
}

/**
 * The address the reader signed in with, when this browser still holds it: the server names a
 * reader signed in by email after the SHA-1 of the address, so an address left by another reader
 * of the browser does not match. Empty for everyone else
 */
export function signInAddress(user: User | null): string {
  const address = getPersistedEmail();
  // the subscription refuses an address with "?" or "#", which sign-in takes, so one click would fail
  if (!address || /[?#]/.test(address)) {
    return '';
  }
  return user?.id === `email_${sha1Hex(address)}` ? address : '';
}

export function resetPersistedEmail() {
  setItem(LS_EMAIL_KEY, '');
}
