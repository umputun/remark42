// The reader across the widget frames of one site, on this page or in another tab: a frame tells
// the others when the reader signed in or out in it, and each shows the reader it is told about.
// The page the sign-in link of the login email opens tells them too, by the channel's name and the
// 'signin' message written out in backend/app/templates/static/email_login.html.tmpl.
// What it needs from the browser, the API and the state is passed in, so this runs outside a browser.

import type { User } from '../common/types.ts';

/** 'expired' is a session the server refused, after which the browser may still hold another one */
export type ReaderNotice = 'signin' | 'signout' | 'expired';

/** why the server is asked who the reader is: a notice, or its refusal of a request made here for another reader */
export type LookupReason = ReaderNotice | 'replaced';

/** what following the reader across frames needs from outside */
export interface ReaderSyncDeps {
  /** the browser's BroadcastChannel, read when following starts; undefined where it has none */
  channel: () => typeof BroadcastChannel | undefined;
  /** the reader as the server knows them now */
  getUser: () => Promise<User | null>;
  /** has this frame take a sign-in made on another page as its own, and says whether it waited for one */
  takeSignin: () => Promise<boolean>;
  /** forgets the session this frame holds, the copy of the token included */
  dropSession: () => void;
  /** the reader this frame shows */
  shown: () => User | null;
  /** shows nobody, as the session of the reader shown has ended */
  end: () => void;
  /** shows the reader the server knows. `before` is the one shown until then, or until their session ended */
  show: (user: User | null, before: User | null, reason: LookupReason) => void;
}

/** Opens the channel the frames tell each other about the reader on, or gives null where there is none */
export function openReaderChannel(Channel: typeof BroadcastChannel | undefined): BroadcastChannel | null {
  if (typeof Channel !== 'function') {
    return null;
  }
  try {
    return new Channel('remark42-reader');
  } catch {
    // Firefox refuses it to a frame it denies storage, and the widget works on without it
    return null;
  }
}

/** following the reader across frames, and telling the other frames about this one */
export function createReaderSync({ channel, getUser, takeSignin, dropSession, shown, end, show }: ReaderSyncDeps) {
  let readerChannel: BroadcastChannel | null = null;
  // counts the lookups, so only the answer to the newest one is shown
  let readerProbe = 0;
  /** the reader shown until their session ended, while the server is asked who has one now */
  let ended: User | null = null;

  /**
   * Asks the server who the reader is and shows them, unless this frame has asked again or signed the reader in or
   * out by then. Once a session has ended nobody is shown meanwhile, as a request could go out on another one
   */
  const lookUp = async (reason: LookupReason): Promise<void> => {
    const probe = ++readerProbe;
    if (reason === 'expired' || reason === 'replaced') {
      ended = shown() ?? ended;
      end();
    }
    // a sign-in taken here has its reader already, and a second lookup that failed would show nobody
    if (await (reason === 'signin' ? takeSignin() : false)) {
      return;
    }
    const user = await getUser();
    if (probe !== readerProbe) {
      return;
    }
    const before = shown() ?? ended;
    ended = null;
    show(user, before, reason);
  };

  /** Makes this frame show the reader that signed in or out in another one, and tell the others */
  const follow = (): void => {
    readerChannel = openReaderChannel(channel());
    if (!readerChannel) {
      return;
    }
    readerChannel.onmessage = (event: MessageEvent) => {
      // a sign-out elsewhere ends the session here too, the copy of the token this frame holds included
      if (event.data === 'signout') {
        dropSession();
      }
      lookUp(event.data).catch(() => undefined);
    };
  };

  /** tells the other frames that the reader signed in or out here, or that their session ended */
  const announce = (notice: ReaderNotice) => {
    if (notice !== 'expired') {
      // the answer to a lookup still on its way is older than this
      readerProbe++;
      ended = null;
    }
    readerChannel?.postMessage(notice);
  };

  return { follow, lookUp, announce };
}
