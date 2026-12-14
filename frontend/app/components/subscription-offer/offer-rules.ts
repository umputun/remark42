// When the box under a posted comment offers a subscription to replies, and how the sites where the
// reader declined it for good are kept. Plain functions over plain values.

import type { User } from '../../common/types.ts';
import { isUserAnonymous } from '../../utils/isUserAnonymous.ts';

export interface OfferConditions {
  user: User | null;
  /** the reply channels the page offers */
  email: boolean;
  telegram: boolean;
  /** the page did not turn the offer off */
  enabled: boolean;
  /** the reader pressed "Don't ask again" on this site in this browser */
  declined: boolean;
}

/**
 * A registered reader with no subscription by either channel, on a page that offers at least one and
 * did not turn the offer off, who has not declined it. An anonymous reader cannot subscribe.
 */
export function offersSubscription({ user, email, telegram, enabled, declined }: OfferConditions): boolean {
  if (!user || isUserAnonymous(user) || !enabled || declined) {
    return false;
  }
  if (user.email_subscription || user.telegram_subscription) {
    return false;
  }
  return email || telegram;
}

/** the sites a stored value lists; anything but a list of strings lists none */
export function declinedSites(stored: unknown): string[] {
  return Array.isArray(stored) ? stored.filter((site): site is string => typeof site === 'string') : [];
}

/** the stored list with the site added once */
export function withDeclined(stored: unknown, site: string): string[] {
  const sites = declinedSites(stored);
  return sites.includes(site) ? sites : [...sites, site];
}
