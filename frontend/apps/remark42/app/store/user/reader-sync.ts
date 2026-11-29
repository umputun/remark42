// The reader across the widget frames of one site, on this page or in another tab: a frame tells
// the others when the reader signed in or out in it, and each shows the reader it is told about.
// What it needs from the browser, the API and the store is passed in, so this runs under plain node.

import type { User } from '../../common/types';
import type { StoreAction, StoreDispatch } from '../index';
import type { USER_SET_ACTION } from './types.ts';

export type ReaderNotice = 'signin' | 'signout';

/** what following the reader across frames needs from outside */
export interface ReaderSyncDeps {
  /** the browser's BroadcastChannel, read when following starts; undefined where it has none */
  channel: () => typeof BroadcastChannel | undefined;
  /** the reader as the server knows them now */
  getUser: () => Promise<User | null>;
  /** forgets the session this frame holds, the copy of the token included */
  dropSession: () => void;
  /** the action that shows a reader */
  setUser: (user: User | null) => USER_SET_ACTION;
  /** what the frame does once the reader it shows has changed */
  readerChanged: (dispatch: StoreDispatch) => void;
}

/** following the reader across frames, and telling the other frames about this one */
export function createReaderSync({ channel, getUser, dropSession, setUser, readerChanged }: ReaderSyncDeps) {
  let readerChannel: BroadcastChannel | null = null;
  // counts the notices, so only the answer to the newest one is shown
  let readerProbe = 0;

  /** Makes this frame show the reader that signed in or out in another one, and tell the others */
  const follow = (): StoreAction => (dispatch, getState) => {
    const Channel = channel();
    if (typeof Channel !== 'function') {
      return;
    }
    try {
      readerChannel = new Channel('remark42-reader');
    } catch {
      // Firefox refuses it to a frame it denies storage, and the widget works on without it
      return;
    }
    readerChannel.onmessage = (event: MessageEvent) => {
      // a sign-out elsewhere ends the session here too, the copy of the token this frame holds included
      if (event.data === 'signout') {
        dropSession();
      }
      const probe = ++readerProbe;
      getUser().then(
        (user) => {
          // an earlier notice's answer can come back after a later one's
          if (probe !== readerProbe) {
            return;
          }
          const before = getState().user?.id;
          dispatch(setUser(user));
          if (user?.id !== before) {
            readerChanged(dispatch);
          }
        },
        () => undefined
      );
    };
  };

  /** tells the other frames that the reader signed in or out here */
  const announce = (notice: ReaderNotice) => {
    readerChannel?.postMessage(notice);
  };

  return { follow, announce };
}
