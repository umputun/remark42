import { LS_HIDDEN_USERS_KEY } from '../common/constants.ts';
import { getItem } from '../common/local-storage.ts';
import type { User } from '../common/types.ts';

/**
 * Reading the hidden-users record out of whatever storage holds.
 *
 * The cases worth having are the ones about finding something other than what this widget wrote,
 * since the key is readable and writable by anything else on the page, and a shape that reaches
 * the caller unchecked would be spread over the comment list.
 */
export function parseHiddenUsers(raw: string | null): Record<string, User> {
  try {
    const hiddenUsers: Record<string, User> = JSON.parse(raw || '{}');

    // a list, a string or a null would all survive JSON.parse, and only a plain object can be
    // indexed by user id the way the caller does
    if (typeof hiddenUsers === 'object' && hiddenUsers !== null && !Array.isArray(hiddenUsers)) {
      // an entry that is no user would throw where the users are listed
      return Object.fromEntries(
        Object.entries(hiddenUsers).filter(([, user]) => typeof user === 'object' && user !== null),
      );
    }
  } catch (e) {
    console.error('incorrect hidden user data in local storage', e);
  }

  return {};
}

/** The users this reader has hidden, as stored in the browser. */
export function getHiddenUsers() {
  return parseHiddenUsers(getItem(LS_HIDDEN_USERS_KEY));
}
