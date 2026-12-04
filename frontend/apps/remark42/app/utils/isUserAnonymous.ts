import type { User } from '../common/types.ts';

/**
 * Defines whether current client is logged in via `Anonymous provider`
 */
export function isUserAnonymous(user: User | null) {
  return user === null || user?.id.substring(0, 10) === 'anonymous_';
}
