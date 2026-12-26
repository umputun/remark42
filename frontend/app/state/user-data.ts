// The reader and the hidden users as plain functions over the state. Each is replaced when it changes
// and left as it is when it does not: the panels draw again by identity.

import type { User } from '../common/types.ts';
import type { State } from './state.ts';

/**
 * Whether replies to the reader come by the channel given. The answer that says so can arrive after the
 * reader has signed out or another account has signed in, and says nothing about either
 * @param reader  the id of the reader the answer is about
 */
export function setSubscribed(
  s: State,
  reader: User['id'] | undefined,
  channel: 'email' | 'telegram',
  subscribed: boolean,
): void {
  if (s.user === null || s.user.id !== reader) {
    return;
  }
  // the same reader when nothing changes, so nothing is drawn again for it
  if (channel === 'email' && Boolean(s.user.email_subscription) !== subscribed) {
    s.user = { ...s.user, email_subscription: subscribed };
  } else if (channel === 'telegram' && Boolean(s.user.telegram_subscription) !== subscribed) {
    s.user = { ...s.user, telegram_subscription: subscribed };
  }
}

export function addHidden(s: State, user: User): void {
  s.hiddenUsers = { ...s.hiddenUsers, [user.id]: user };
}

/** own keys only: a user id is whatever an auth provider hands over, `toString` included */
export function removeHidden(s: State, id: User['id']): void {
  if (!Object.prototype.hasOwnProperty.call(s.hiddenUsers, id)) return;
  const rest = { ...s.hiddenUsers };
  delete rest[id];
  s.hiddenUsers = rest;
}
