// The reader across the widget frames of one site, on this page or in another tab: a frame tells
// the others when the reader signed in or out in it, and each shows the reader it is told about.
// The page the sign-in link of the login email opens tells them too, by the channel's name and the
// 'signin' message written out in backend/app/templates/static/email_login.html.tmpl.
// What it needs from the browser, the API and the state is passed in, so this runs outside a browser.

import type { User } from '../common/types.ts';

/** 'expired' is a session the server refused, after which the browser may still hold another one */
export type ReaderNotice = 'signin' | 'signout' | 'expired';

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
  /** shows a reader, and says whether it is another one than before and which notice it follows */
  show: (user: User | null, changed: boolean, notice: ReaderNotice) => void;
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
export function createReaderSync({ channel, getUser, takeSignin, dropSession, shown, show }: ReaderSyncDeps) {
  let readerChannel: BroadcastChannel | null = null;
  // counts the notices, so only the answer to the newest one is shown
  let readerProbe = 0;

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
      const probe = ++readerProbe;
      const lookUp = async () => {
        const taken = event.data === 'signin' ? takeSignin() : Promise.resolve(false);
        // a sign-in taken here has its reader already, and a second lookup that failed would show nobody
        if (await taken) {
          return;
        }
        const user = await getUser();
        // an earlier notice's answer can come back after a later one's
        if (probe !== readerProbe) {
          return;
        }
        show(user, user?.id !== shown()?.id, event.data);
      };
      lookUp().catch(() => undefined);
    };
  };

  /** tells the other frames that the reader signed in or out here */
  const announce = (notice: ReaderNotice) => {
    readerChannel?.postMessage(notice);
  };

  return { follow, announce };
}
