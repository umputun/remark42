import { waitFor } from '@testing-library/dom';

import * as api from 'common/api';
import * as postMessage from 'utils/post-message';
import type { Comment, User } from 'common/types';
import type { StoreState } from 'store';
import { render } from 'tests/utils';
import { resetTextareaIds } from 'components/comment-form/form-deps';
import * as emojiData from 'components/comment-form/emoji-data';
import { mountThread } from 'components/thread/thread-element.js';

import { drawRoot } from 'tests/root';

let mockMobile = false;
jest.mock('common/constants', () => ({
  ...jest.requireActual('common/constants'),
  get IS_MOBILE() {
    return mockMobile;
  },
}));
let mockMaxShown: number | undefined;
let mockNoFooter = false;
jest.mock('common/settings', () => {
  const actual = jest.requireActual('common/settings');
  return {
    ...actual,
    get maxShownComments() {
      return mockMaxShown ?? actual.maxShownComments;
    },
    get noFooter() {
      return mockNoFooter;
    },
  };
});

/** the widget as it draws a state, in a container on the page */
function drawWidget(state: Partial<StoreState>, locale = 'en') {
  return render(drawRoot, state, locale).container;
}

/** a thread of the state, in the list root puts threads in */
function drawThread(state: Partial<StoreState>, id: string) {
  return render((root, { store, intl }) => {
    const list = document.createElement('div');
    list.setAttribute('role', 'list');
    const item = document.createElement('div');
    list.append(item);
    root.append(list);
    return mountThread(item, { id, level: 0 }, { store: store as never, intl, revealed: () => new Set() });
  }, state).container;
}

/**
 * The widget's HTML. The date and time a comment shows follow the time zone the tests run in, and
 * the suggestion list of a form takes a random id; neither is part of what the widget draws.
 */
function markup(container: Element) {
  return container.innerHTML
    .replace(/(<time[^>]*>)[^<]*(<\/time>)/g, '$1TIME$2')
    .replace(/text-expander-\d+/g, 'text-expander-ID');
}

const NOW = Date.parse('2026-11-21T18:10:00.000Z');

const reader: User = {
  id: 'reader',
  name: 'reader name',
  picture: 'http://localhost/reader.png',
  ip: '',
  admin: false,
  block: false,
  verified: false,
};
const admin: User = { ...reader, id: 'admin', name: 'admin name', admin: true };

function comment(id: string, pid: string, extra: Partial<Comment> = {}): Comment {
  return {
    id,
    pid,
    text: `<p>text of ${id}</p>`,
    orig: `text of ${id}`,
    score: 1,
    vote: 0,
    controversy: 0,
    voted_ips: [],
    time: '2026-11-21T18:05:00Z',
    locator: { url: 'http://localhost/post/1', site: 'remark' },
    user: { id: `user_${id}`, name: `name ${id}`, picture: '', ip: '', admin: false, block: false, verified: false },
    ...extra,
  };
}

/** `[id, parent id, extra]`, a parent before its replies */
type Entry = [id: string, pid: string, extra?: Partial<Comment>];

function state(entries: Entry[], extra: Partial<StoreState> = {}, comments: Partial<StoreState['comments']> = {}) {
  const allComments: Record<string, Comment> = {};
  const childComments: Record<string, string[]> = {};
  const topComments: string[] = [];
  for (const [id, pid, more] of entries) {
    allComments[id] = comment(id, pid, more);
    if (pid) {
      (childComments[pid] ||= []).push(id);
    } else {
      topComments.push(id);
    }
  }

  return {
    comments: {
      sort: '-active',
      isFetching: false,
      page: { countLeft: 0, lastComment: '', loaded: topComments.length, undeleted: topComments.length },
      childComments,
      topComments,
      pinnedComments: [],
      allComments,
      activeComment: null,
      ...comments,
    },
    collapsedThreads: {},
    theme: 'light',
    info: { url: 'http://localhost/post/1', count: entries.length, read_only: false },
    hiddenUsers: {},
    bannedUsers: [],
    user: null,
    ...extra,
  } as Partial<StoreState>;
}

const threads: Entry[] = [
  ['c1', '', { text: '<p>first comment with <a href="https://example.com/">a link</a></p>' }],
  ['c2', 'c1'],
  ['c3', 'c2'],
  ['c4', '', { delete: true, text: '' }],
  ['c5', ''],
];

const { IntersectionObserver } = window;
let inView = true;

/**
 * Every comment is in view, or none is. The widget makes one observer for the page and keeps it,
 * so the one class installed for the whole file reads the flag each time it observes a comment.
 */
function setInView(now: boolean) {
  inView = now;
}

beforeAll(() => {
  window.IntersectionObserver = class {
    constructor(private callback: IntersectionObserverCallback) {}
    observe(target: Element) {
      if (inView) {
        setTimeout(() => this.callback([{ target, isIntersecting: true } as IntersectionObserverEntry], this as never));
      }
    }
    unobserve() {
      // nothing to stop
    }
    disconnect() {
      // nothing to stop
    }
  } as unknown as typeof IntersectionObserver;
});
afterAll(() => {
  window.IntersectionObserver = IntersectionObserver;
});

/** waits until this many comments are drawn in full */
async function settled(container: Element, articles: number) {
  await waitFor(() => {
    // a comment out of view is an empty placeholder
    const drawn = Array.from(container.querySelectorAll('article')).filter((a) => a.childElementCount > 0);
    expect(drawn.length).toBe(articles);
  });
}

beforeEach(() => {
  jest.spyOn(Date, 'now').mockReturnValue(NOW);
  jest.spyOn(emojiData, 'loadEmoji').mockImplementation(() => Promise.resolve({}));
  jest.spyOn(postMessage, 'updateIframeHeight').mockImplementation(() => undefined);
  jest.spyOn(postMessage, 'postMessageToParent').mockImplementation(() => true);
  jest.spyOn(api, 'getPostComments').mockImplementation(() => new Promise(() => undefined));
  setInView(true);
});
afterEach(() => {
  resetTextareaIds();
  mockMobile = false;
  mockMaxShown = undefined;
  mockNoFooter = false;
  window.history.replaceState(null, '', window.location.pathname);
  localStorage.clear();
  jest.restoreAllMocks();
});

describe('root', () => {
  it('while the reader is fetched', () => {
    jest.spyOn(api, 'getUser').mockImplementation(() => new Promise(() => undefined));
    expect(markup(drawWidget(state(threads)))).toMatchSnapshot();
  });

  it.each([
    ['signed out', null],
    ['signed in', reader],
    ['signed in as an admin', admin],
  ])('%s, with threads', async (_, user) => {
    jest.spyOn(api, 'getUser').mockResolvedValue(user);
    const container = drawWidget(state(threads, { user }));
    await settled(container, 5);
    expect(markup(container)).toMatchSnapshot();
  });

  it('signed out, with no comments', async () => {
    jest.spyOn(api, 'getUser').mockResolvedValue(null);
    const container = drawWidget(state([]));
    await waitFor(() => expect(container.querySelector('[class*="threads"]')).not.toBeNull());
    expect(markup(container)).toMatchSnapshot();
  });

  it('while the comments load', async () => {
    jest.spyOn(api, 'getUser').mockResolvedValue(reader);
    const container = drawWidget(state([], { user: reader }, { isFetching: true }));
    await waitFor(() => expect(container.querySelector('[class*="threads"]')).not.toBeNull());
    expect(markup(container)).toMatchSnapshot();
  });

  it('on a read-only post', async () => {
    jest.spyOn(api, 'getUser').mockResolvedValue(reader);
    const container = drawWidget(
      state(threads, { user: reader, info: { url: 'http://localhost/post/1', count: 5, read_only: true } })
    );
    await settled(container, 5);
    expect(markup(container)).toMatchSnapshot();
  });

  it('with pinned comments', async () => {
    jest.spyOn(api, 'getUser').mockResolvedValue(reader);
    const container = drawWidget(state(threads, { user: reader }, { pinnedComments: ['c1', 'c5'] }));
    await settled(container, 7);
    expect(markup(container)).toMatchSnapshot();
  });

  it.each(['-active', '+active', '-score', '+score', '-time', '+time', '-controversy', '+controversy'] as const)(
    'sorted by %s',
    async (sort) => {
      jest.spyOn(api, 'getUser').mockResolvedValue(null);
      const container = drawWidget(state([['c1', '']], {}, { sort }));
      await settled(container, 1);
      expect(markup(container.querySelector('[data-nosnippet]')!.parentElement!)).toMatchSnapshot();
    }
  );

  it('in the dark theme', async () => {
    jest.spyOn(api, 'getUser').mockResolvedValue(reader);
    const container = drawWidget(state(threads, { user: reader, theme: 'dark' }));
    await settled(container, 5);
    expect(markup(container)).toMatchSnapshot();
  });

  it('without the footer, in a right-to-left locale', async () => {
    mockNoFooter = true;
    jest.spyOn(api, 'getUser').mockResolvedValue(null);
    const container = drawWidget(state([['c1', '']]), 'he');
    await settled(container, 1);
    expect(markup(container)).toMatchSnapshot();
  });

  it('with comments out of view', async () => {
    setInView(false);
    jest.spyOn(api, 'getUser').mockResolvedValue(null);
    const container = drawWidget(state(threads));
    await waitFor(() => expect(container.querySelectorAll('article')).toHaveLength(5));
    expect(markup(container)).toMatchSnapshot();
  });

  it('with more comments on the server than it sent', async () => {
    jest.spyOn(api, 'getUser').mockResolvedValue(null);
    const container = drawWidget(
      state(threads, {}, { page: { countLeft: 4, lastComment: 'c5', loaded: 3, undeleted: 3 } })
    );
    await settled(container, 5);
    expect(markup(container)).toMatchSnapshot();
  });

  const many: Entry[] = Array.from({ length: 12 }, (_, i) => [`m${i}`, ''] as Entry);

  it('on a phone, without max_shown_comments', async () => {
    mockMobile = true;
    jest.spyOn(api, 'getUser').mockResolvedValue(null);
    const container = drawWidget(state(many));
    await settled(container, 10);
    expect(markup(container)).toMatchSnapshot();
  });

  it('on a desktop, with max_shown_comments', async () => {
    mockMaxShown = 3;
    jest.spyOn(api, 'getUser').mockResolvedValue(null);
    const container = drawWidget(state(many));
    await settled(container, 3);
    expect(markup(container)).toMatchSnapshot();
  });

  it('opened on a link to a comment', async () => {
    window.history.replaceState(null, '', '#remark42__comment-c3');
    jest.spyOn(api, 'getUser').mockResolvedValue(null);
    // the link is followed once the comments have come
    jest.spyOn(api, 'getPostComments').mockResolvedValue({
      comments: [],
      info: { url: 'http://localhost/post/1', count: 5, read_only: false },
    });
    const container = drawWidget(state(threads));
    await waitFor(() => expect(container.querySelector('.comment_highlighting')).not.toBeNull());
    await settled(container, 5);
    expect(markup(container)).toMatchSnapshot();
  });
});

describe('thread', () => {
  it('nested, with a reply on each level', async () => {
    const container = drawThread(state(threads), 'c1');
    await settled(container, 3);
    expect(markup(container)).toMatchSnapshot();
  });

  it('collapsed', async () => {
    const container = drawThread({ ...state(threads), collapsedThreads: { c1: true } }, 'c1');
    await settled(container, 1);
    expect(markup(container)).toMatchSnapshot();
  });

  it('below the deepest indent, drawn flat', async () => {
    const chain: Entry[] = Array.from({ length: 9 }, (_, i) => [`d${i}`, i === 0 ? '' : `d${i - 1}`] as Entry);
    const container = drawThread(state(chain), 'd0');
    await settled(container, 9);
    expect(markup(container)).toMatchSnapshot();
  });

  it('with a reply by a hidden user', async () => {
    const container = drawThread(
      state([
        ['c1', ''],
        ['c2', 'c1', { hidden: true }],
        ['c3', 'c1'],
      ]),
      'c1'
    );
    await settled(container, 2);
    expect(markup(container)).toMatchSnapshot();
  });

  it('in the dark theme', async () => {
    const container = drawThread({ ...state(threads), theme: 'dark' }, 'c1');
    await settled(container, 3);
    expect(markup(container)).toMatchSnapshot();
  });
});
