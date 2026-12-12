// Waits for the link in a subscription email to be opened. The link confirms the subscription from
// another tab or another device, so the widget asks the server whether it has: each time the page
// becomes visible again, and every few seconds until the token in the email expires.

import { getEmailSubscription } from '../../../common/api.ts';

// how often the widget asks whether the link in the email has confirmed the subscription
export const CONFIRMATION_POLL_INTERVAL = 10 * 1000;
// how long it keeps asking: the confirmation token the email carries expires after 30 minutes
export const CONFIRMATION_POLL_DURATION = 30 * 60 * 1000;

export function sameAddress(a: string, b: string) {
  return a.trim().toLowerCase() === b.trim().toLowerCase();
}

/**
 * @param userId  the reader the subscription has to belong to; another tab may have signed in as
 *   someone else meanwhile
 * @param accepts  whether the subscribed address is the one waited for
 * @param onConfirmed  called once, with the address, when the server has the subscription
 * @returns what stops the watch
 */
export function watchConfirmation(
  userId: () => string | undefined,
  accepts: (address: string) => boolean,
  onConfirmed: (address: string) => void,
): () => void {
  let active = true;

  async function check() {
    // nobody signed in has a subscription to ask about, and the refusal would end a session a sign-in
    // is setting up; the wait goes on for the reader to come back
    if (document.hidden || !userId()) {
      return;
    }
    const subscription = await getEmailSubscription().catch(() => null);
    if (!active || !subscription?.address || subscription.user.id !== userId()) {
      return;
    }
    if (!accepts(subscription.address)) {
      return;
    }
    stop();
    onConfirmed(subscription.address);
  }

  // the reader may confirm in webmail in this browser and come back later than that, so the check on
  // returning to the page has no deadline; only the timer stops
  const deadline = Date.now() + CONFIRMATION_POLL_DURATION;
  const timer = setInterval(() => {
    if (Date.now() > deadline) {
      clearInterval(timer);
      return;
    }
    void check();
  }, CONFIRMATION_POLL_INTERVAL);
  document.addEventListener('visibilitychange', check);

  function stop() {
    active = false;
    clearInterval(timer);
    document.removeEventListener('visibilitychange', check);
  }
  return stop;
}
