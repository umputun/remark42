// The wait for the link in a subscription email, kept outside the parts that start it: the box under
// a comment and the email panel under a reply form both go away, and a reader who opens the link
// afterwards is still marked subscribed, which every part then draws from the reader's state.

import { sameAddress, watchConfirmation } from '../components/comment-form/__subscribe-by-email/confirmation-watch.ts';
import type { User } from '../common/types.ts';
import { state } from './state.ts';
import { setUserSubscribed } from './user.ts';

/** the watch running, and the address it waits for */
let confirmation: { address: string; stop: () => void } | null = null;

/**
 * Waits for the link sent to the address, in place of any earlier wait, one for the same address
 * included: each email carries a new link with a deadline of its own. Called when an email is sent.
 *
 * The wait belongs to the reader who asked for the link: while another account, or nobody, is signed
 * in, it asks nothing and keeps waiting for that reader to come back. An email sent for a reader who
 * has gone by then starts no wait, which would end that of the reader who is here now
 * @param reader  the id of the reader who asked
 */
export function awaitConfirmation(address: string, reader: User['id'] | undefined): void {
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
      setUserSubscribed(reader, 'email', true);
    },
  );
}
