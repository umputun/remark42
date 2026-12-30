// How a reader becomes subscribed to replies: the requests that start a subscription, and the wait for the
// link in a subscription email. The box under a posted comment and the panels under the comment form both
// call these and draw the answer. The reader's state follows here and not in them: both go away, and a
// reader whose subscription comes through afterwards is still marked subscribed. Every answer is about the
// reader who was signed in when the request went out, and changes nothing for the one who is there by then.

import { emailVerificationForSubscribe, telegramCurrentSubscribtion, telegramSubscribe } from '../common/api.ts';
import type { User } from '../common/types.ts';
import { RequestError } from '../utils/errorUtils.ts';
import { sameAddress, watchConfirmation } from './confirmation-watch.ts';
import { state } from './state.ts';
import { setUserSubscribed } from './user.ts';

/** what a typed address has to look like before it is sent; the server has a stricter check of its own */
export const EMAIL = /[^@]+@[^.]+\..+/;

/** the address a reader typed last and has not subscribed. The form it is in goes with its text as their session ends */
let unsent: { reader: User['id']; address: string } | null = null;

/** @param address  empty once there is nothing to keep */
export function keepAddress(reader: User['id'] | undefined, address: string): void {
  if (reader && address) {
    unsent = { reader, address };
  } else if (unsent?.reader === reader) {
    unsent = null;
  }
}

export function keptAddress(reader: User['id'] | undefined): string {
  return unsent && unsent.reader === reader ? unsent.address : '';
}

/** Marks the reader subscribed by email, with no address of theirs left to keep */
export function emailSubscribed(reader: User['id'] | undefined): void {
  keepAddress(reader, '');
  setUserSubscribed(reader, 'email', true);
}

/** how long the server keeps a link to the Telegram bot, see telegramSubscribeCtrl in the backend */
const TELEGRAM_LINK_LIFETIME = 10 * 60 * 1000;

/** a link to the bot and the time the server forgets it */
export type TelegramLink = { token: string; bot: string; expires: number };

/** whether the server refused because the reader is subscribed: the status says so, whatever code picks the message */
const isSubscribedAlready = (err: unknown) => err instanceof RequestError && err.status === 409;

/** @returns whether the address is subscribed now, was before, or has to be confirmed by the link sent to it */
export async function subscribeByEmail(address: string): Promise<'subscribed' | 'already' | 'unconfirmed'> {
  const reader = state.user?.id;
  let answer: 'subscribed' | 'already';
  try {
    const { updated } = await emailVerificationForSubscribe(address);
    if (!updated) {
      awaitConfirmation(address, reader);
      return 'unconfirmed';
    }
    answer = 'subscribed';
  } catch (err) {
    if (!isSubscribedAlready(err)) {
      throw err;
    }
    answer = 'already';
  }
  emailSubscribed(reader);
  return answer;
}

/** @returns a link to the bot, or null when the reader is subscribed already */
export async function requestTelegramLink(): Promise<TelegramLink | null> {
  const reader = state.user?.id;
  // counted from before the request, so the link is never used past the server's own deadline
  const expires = Date.now() + TELEGRAM_LINK_LIFETIME;
  try {
    const { token, bot } = await telegramSubscribe();
    return { token, bot, expires };
  } catch (err) {
    if (!isSubscribedAlready(err)) {
      throw err;
    }
    setUserSubscribed(reader, 'telegram', true);
    return null;
  }
}

/** Asks whether the reader started the bot with this link, and rejects with the server's word when not. */
export async function checkTelegramLink({ token }: TelegramLink): Promise<void> {
  const reader = state.user?.id;
  await telegramCurrentSubscribtion({ token });
  setUserSubscribed(reader, 'telegram', true);
}

/** the watch running, and the address it waits for */
let confirmation: { address: string; stop: () => void } | null = null;

/**
 * Waits for the link sent to the address, in place of any earlier wait, one for the same address
 * included: each email carries a new link with a deadline of its own.
 *
 * The wait belongs to the reader who asked for the link: while another account, or nobody, is signed
 * in, it asks nothing and keeps waiting for that reader to come back. An email sent for a reader who
 * has gone by then starts no wait, which would end that of the reader who is here now
 * @param reader  the id of the reader who asked
 */
function awaitConfirmation(address: string, reader: User['id'] | undefined): void {
  if (state.user?.id !== reader) {
    return;
  }
  confirmation?.stop();
  const waited: { address: string; stop: () => void } = { address, stop: () => undefined };
  confirmation = waited;
  waited.stop = watchConfirmation(
    () => (reader !== undefined && state.user?.id === reader ? reader : undefined),
    (subscribed) => sameAddress(subscribed, address),
    () => {
      if (confirmation === waited) {
        confirmation = null;
      }
      emailSubscribed(reader);
    },
  );
}
