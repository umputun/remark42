// The reader, and the lists of blocked and hidden users, as plain functions over the state. A list
// is replaced when it changes and left as it is when it does not: the panels draw again by identity.

import type { BlockedUser, User } from '../common/types.ts';
import type { State } from './state.ts';

type Lists = Pick<State, 'user' | 'bannedUsers' | 'hiddenUsers'>;

/**
 * Whether replies to the reader come by the channel given. The answer that says so can arrive after the
 * reader has signed out or another account has signed in, and says nothing about either
 * @param reader  the id of the reader the answer is about
 */
export function setSubscribed(
  s: Lists,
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

/** a newly blocked user goes first; one blocked already is not listed twice */
export function addBlocked(s: Lists, user: BlockedUser): void {
  if (s.bannedUsers.find((u) => u.id === user.id) === undefined) {
    s.bannedUsers = [user, ...s.bannedUsers];
  }
}

export function removeBlocked(s: Lists, id: User['id']): void {
  if (s.bannedUsers.some((u) => u.id === id)) {
    s.bannedUsers = s.bannedUsers.filter((u) => u.id !== id);
  }
}

export function addHidden(s: Lists, user: User): void {
  s.hiddenUsers = { ...s.hiddenUsers, [user.id]: user };
}

/** own keys only: a user id is whatever an auth provider hands over, `toString` included */
export function removeHidden(s: Lists, id: User['id']): void {
  if (!Object.prototype.hasOwnProperty.call(s.hiddenUsers, id)) return;
  const rest = { ...s.hiddenUsers };
  delete rest[id];
  s.hiddenUsers = rest;
}
