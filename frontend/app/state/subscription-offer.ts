// The box that offers a subscription to replies under the comment the reader has just posted: which
// comment holds it, and the reader's "Don't ask again", kept per site in localStorage. Where the
// browser blocks storage, the answer lasts for the page view.

import { LS_NO_SUBSCRIPTION_OFFER_KEY } from '../common/constants.ts';
import { getJsonItem, setJsonItem } from '../common/local-storage.ts';
import { replyChannels } from '../common/reply-channels.ts';
import { isSubscriptionOffer, siteId } from '../common/settings.ts';
import type { User } from '../common/types.ts';
import { declinedSites, offersSubscription, withDeclined } from '../components/subscription-offer/offer-rules.ts';
import { change } from './state.ts';

/** declined in this page view, which is all that is kept where storage is blocked */
let declinedHere = false;

function declined(): boolean {
  return declinedHere || declinedSites(getJsonItem(LS_NO_SUBSCRIPTION_OFFER_KEY)).includes(siteId);
}

/** whether a comment the reader posts now gets the box */
export function offersAfterPosting(user: User | null): boolean {
  return offersSubscription({ user, ...replyChannels(), enabled: isSubscriptionOffer, declined: declined() });
}

/** "Not now": the box goes, and comes back under the next comment the reader posts */
export function closeSubscriptionOffer(): void {
  change((s) => {
    s.subscriptionOffer = null;
  });
}

/** "Don't ask again": the box goes, and this browser does not offer it on this site again */
export function declineSubscriptionOffer(): void {
  declinedHere = true;
  setJsonItem(LS_NO_SUBSCRIPTION_OFFER_KEY, withDeclined(getJsonItem(LS_NO_SUBSCRIPTION_OFFER_KEY), siteId));
  closeSubscriptionOffer();
}
