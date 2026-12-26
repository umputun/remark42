import { LS_HIDDEN_USERS_KEY } from '../common/constants.ts';
import { getJsonItem } from '../common/local-storage.ts';
import type { Comment, User } from '../common/types.ts';

/**
 * Reading the hidden-users record out of whatever storage holds.
 *
 * The cases worth having are the ones about finding something other than what this widget wrote,
 * since the key is readable and writable by anything else on the page, and a shape that reaches
 * the caller unchecked would be spread over the comment list.
 */
export function parseHiddenUsers(stored: unknown): Record<string, User> {
  // a list, a string and a null are JSON too, and only a plain object can be indexed by user id the
  // way the caller does
  if (typeof stored !== 'object' || stored === null || Array.isArray(stored)) {
    return {};
  }

  // an entry that is no user would throw where the users are listed
  return Object.fromEntries(Object.entries(stored).filter(([, user]) => typeof user === 'object' && user !== null));
}

/** The users this reader has hidden, as stored in the browser. */
export function getHiddenUsers() {
  return parseHiddenUsers(getJsonItem(LS_HIDDEN_USERS_KEY));
}

/**
 * Whether the reader hid the comment's author. Own keys only: a user id is whatever an auth provider
 * hands over, `toString` included
 */
export function isHidden(hiddenUsers: Readonly<Record<User['id'], User>>, comment: Pick<Comment, 'user'>): boolean {
  return Object.prototype.hasOwnProperty.call(hiddenUsers, comment.user.id);
}
