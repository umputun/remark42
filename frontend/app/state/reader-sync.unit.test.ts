import { describe, it } from 'node:test';
import assert from 'node:assert/strict';

import type { User } from '../common/types.ts';
import { createReaderSync, type ReaderNotice } from './reader-sync.ts';

/** a channel that records what this frame posts, and lets a test post as another frame */
class FakeChannel {
  static last: FakeChannel | null = null;
  name: string;
  onmessage: ((event: MessageEvent) => void) | null = null;
  posted: unknown[] = [];

  constructor(name: string) {
    this.name = name;
    FakeChannel.last = this;
  }

  postMessage(message: unknown) {
    this.posted.push(message);
  }

  /** a message from another frame, which the channel never delivers to the one that posted it */
  receive(data: ReaderNotice = 'signin') {
    this.onmessage?.({ data } as MessageEvent);
  }
}

/** a frame showing `shown`, with the server answering `getUser` with what the test hands it; `null` is no channel */
function frame(
  shown: User | null,
  getUser: () => Promise<User | null>,
  Channel: unknown = FakeChannel,
  takeSignin: (signin: (user: User) => void) => Promise<boolean> = async () => false,
) {
  FakeChannel.last = null;
  /** every reader the frame was told to show, in order */
  const readers: Array<User | null> = [];
  let dropped = 0;
  let changed = 0;
  let user = shown;
  const sync = createReaderSync({
    channel: () => (Channel === null ? undefined : (Channel as typeof BroadcastChannel)),
    getUser,
    takeSignin: () =>
      takeSignin((u) => {
        user = u;
      }),
    dropSession: () => {
      dropped++;
    },
    shown: () => user,
    end: () => {
      user = null;
    },
    show: (u, before) => {
      readers.push(u);
      user = u;
      if (u?.id !== before?.id) changed++;
    },
  });
  return {
    follow: sync.follow,
    announce: sync.announce,
    shown: () => user,
    readers,
    dropped: () => dropped,
    changed: () => changed,
  };
}

/** lets the answers already given reach the frame */
const settled = () => new Promise((r) => setImmediate(r));

describe('the reader across widget frames', () => {
  it('shows the reader who signed in in another frame and loads the comments for them', async () => {
    const f = frame(null, async () => ({ id: '1' }) as User);

    f.follow();
    FakeChannel.last!.receive();
    await settled();

    assert.deepEqual(f.readers, [{ id: '1' }]);
    assert.equal(f.changed(), 1);
  });

  it('goes on without the notices where the browser refuses the frame a channel', () => {
    class Refused {
      constructor() {
        throw new DOMException('The operation is insecure.', 'SecurityError');
      }
    }
    const f = frame(null, async () => null, Refused);

    assert.doesNotThrow(() => f.follow());
  });

  it('goes on without the notices where the browser has no channel at all', () => {
    const f = frame(null, async () => null, null);

    assert.doesNotThrow(() => f.follow());
    assert.equal(FakeChannel.last, null);
  });

  it('loads nothing again when the reader it shows is the one signed in', async () => {
    let asked = 0;
    const f = frame({ id: '1' } as User, async () => {
      asked++;
      return { id: '1' } as User;
    });

    f.follow();
    FakeChannel.last!.receive();
    await settled();

    assert.equal(asked, 1);
    assert.equal(f.changed(), 0);
  });

  it('tells the other frames when the reader signs in or out here', () => {
    const f = frame(null, async () => null);

    f.follow();
    f.announce('signin');
    f.announce('signout');

    assert.equal(FakeChannel.last!.name, 'remark42-reader');
    assert.deepEqual(FakeChannel.last!.posted, ['signin', 'signout']);
  });

  // with the token sent in a header, a frame holds a copy of it that the cookies going away do not end
  it('forgets the session it holds when the reader signs out in another frame', async () => {
    const f = frame({ id: '1' } as User, async () => null);

    f.follow();
    FakeChannel.last!.receive('signout');

    assert.equal(f.dropped(), 1);
    await settled();
    assert.deepEqual(f.readers, [null]);
  });

  it('keeps a sign-in in another frame from dropping the session it holds', async () => {
    const f = frame(null, async () => ({ id: '1' }) as User);

    f.follow();
    FakeChannel.last!.receive('signin');
    await settled();

    assert.equal(f.dropped(), 0);
  });

  // the token step remembers the address and leaves the open form alone, which following does not. Its
  // reader is shown by then, and a lookup that failed after it would show nobody
  it('leaves a sign-in the step waiting for it here has taken', async () => {
    let asked = 0;
    const f = frame(
      null,
      async () => {
        asked++;
        return null;
      },
      FakeChannel,
      async (signin) => {
        signin({ id: '1' } as User);
        return true;
      },
    );

    f.follow();
    FakeChannel.last!.receive('signin');
    await settled();

    assert.equal(asked, 0);
    assert.deepEqual(f.readers, []);
  });

  it('follows a sign-in once the step waiting here has not taken it', async () => {
    let give: (taken: boolean) => void = () => undefined;
    const f = frame(
      null,
      async () => ({ id: '1' }) as User,
      FakeChannel,
      () => new Promise<boolean>((resolve) => (give = resolve)),
    );

    f.follow();
    FakeChannel.last!.receive('signin');
    await settled();
    assert.deepEqual(f.readers, []);
    give(false);
    await settled();

    assert.deepEqual(f.readers, [{ id: '1' }]);
  });

  it('asks no waiting step to take a sign-out', async () => {
    let offered = 0;
    const f = frame({ id: '1' } as User, async () => null, FakeChannel, async () => {
      offered++;
      return false;
    });

    f.follow();
    FakeChannel.last!.receive('signout');
    await settled();

    assert.equal(offered, 0);
    assert.deepEqual(f.readers, [null]);
  });

  it('shows nobody until the server says who is signed in after a session ended', async () => {
    const answers: Array<(user: User | null) => void> = [];
    const f = frame({ id: '1' } as User, () => new Promise((resolve) => answers.push(resolve)));

    f.follow();
    FakeChannel.last!.receive('expired');
    FakeChannel.last!.receive('expired');
    await settled();
    assert.equal(f.shown(), null);
    answers[1]({ id: '1' } as User);
    await settled();

    assert.deepEqual(f.shown(), { id: '1' });
    assert.equal(f.changed(), 0);
  });

  it('keeps a sign-in made here while the server is asked', async () => {
    let answer: (user: User | null) => void = () => undefined;
    const f = frame({ id: '1' } as User, () => new Promise((resolve) => (answer = resolve)));

    f.follow();
    FakeChannel.last!.receive('expired');
    await settled();
    f.announce('signin');
    answer(null);
    await settled();

    assert.deepEqual(f.readers, []);
  });

  it('shows the reader of the latest notice when an earlier answer comes back last', async () => {
    let answerFirst: (user: User | null) => void = () => undefined;
    const answers = [new Promise<User | null>((resolve) => (answerFirst = resolve)), Promise.resolve(null)];
    const f = frame(null, () => answers.shift()!);

    f.follow();
    FakeChannel.last!.receive('signin');
    FakeChannel.last!.receive('signout');
    await settled();
    assert.deepEqual(f.readers, [null]);
    answerFirst({ id: '1' } as User);
    await settled();

    assert.deepEqual(f.readers, [null]);
  });
});
