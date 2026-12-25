// The two requests that start a subscription to replies, for the box under a posted comment and the
// panels under the comment form. A reader who is subscribed already is an answer here, not an error.

import { emailVerificationForSubscribe, telegramSubscribe } from './api.ts';

/** how long the server keeps a link to the Telegram bot, see telegramSubscribeCtrl in the backend */
const TELEGRAM_LINK_LIFETIME = 10 * 60 * 1000;

/** a link to the bot and the time the server forgets it */
export type TelegramLink = { token: string; bot: string; expires: number };

/** whether the server refused because the reader is subscribed: the status says so, whatever code picks the message */
const isSubscribedAlready = (err: unknown) => (err as { status?: number } | null)?.status === 409;

/** @returns whether the address is subscribed now, was before, or has to be confirmed by the link sent to it */
export async function requestEmailSubscription(address: string): Promise<'subscribed' | 'already' | 'unconfirmed'> {
  try {
    const { updated } = await emailVerificationForSubscribe(address);
    return updated ? 'subscribed' : 'unconfirmed';
  } catch (err) {
    if (isSubscribedAlready(err)) {
      return 'already';
    }
    throw err;
  }
}

/** @returns a link to the bot, or null when the reader is subscribed already */
export async function requestTelegramLink(): Promise<TelegramLink | null> {
  // counted from before the request, so the link is never used past the server's own deadline
  const expires = Date.now() + TELEGRAM_LINK_LIFETIME;
  try {
    const { token, bot } = await telegramSubscribe();
    return { token, bot, expires };
  } catch (err) {
    if (isSubscribedAlready(err)) {
      return null;
    }
    throw err;
  }
}
