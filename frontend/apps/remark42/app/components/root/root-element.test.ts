import { fireEvent, getByText, waitFor } from '@testing-library/dom';

import * as api from 'common/api';
import { createIntl } from 'common/intl';
import en from 'locales/en.json';
import type { Comment, User } from 'common/types';
import type { StoreState } from 'store';
import * as postMessage from 'utils/post-message';
import { resetTextareaIds } from 'components/comment-form/form-deps';
import * as emojiData from 'components/comment-form/emoji-data';

import { updatePersistedComments } from 'components/comment-form/comment-form.persist';

import { mountRoot } from './root-element.js';

const POST = 'http://localhost/post/1';
let mockMaxShown: number | undefined;
jest.mock('common/settings', () => ({
  ...jest.requireActual('common/settings'),
  url: 'http://localhost/post/1',
  get maxShownComments() {
    return mockMaxShown;
  },
}));

const intl = createIntl('en', en);
const reader: User = { id: 'reader', name: 'reader', picture: '', ip: '', admin: false, block: false, verified: false };

function comment(id: string): Comment {
  return {
    id,
    pid: '',
    text: `<p>${id}</p>`,
    orig: id,
    score: 1,
    vote: 0,
    voted_ips: [],
    time: '2026-11-21T18:05:00Z',
    locator: { url: 'http://localhost/post/1', site: 'remark' },
    user: { id: `user_${id}`, name: `name ${id}`, picture: '', ip: '', admin: false, block: false, verified: false },
  };
}

/** a page of these top-level comments, read by this reader */
function state(ids: string[], change: Partial<StoreState> = {}): StoreState {
  return {
    comments: {
      sort: '-active',
      isFetching: false,
      topComments: ids,
      pinnedComments: [],
      activeComment: null,
      allComments: Object.fromEntries(ids.map((id) => [id, comment(id)])),
      childComments: {},
      page: { countLeft: 0, lastComment: '', loaded: ids.length, undeleted: ids.length },
    },
    collapsedThreads: {},
    theme: 'light',
    info: { url: 'http://localhost/post/1', count: ids.length, read_only: false },
    hiddenUsers: {},
    bannedUsers: [],
    user: reader,
    ...change,
  } as unknown as StoreState;
}

/** a store whose state a test sets, telling its listeners as the widget's store does */
function testStore(initial: StoreState) {
  let current = initial;
  const listeners = new Set<() => void>();
  const store = {
    getState: () => current,
    dispatch: (action: unknown): unknown =>
      typeof action === 'function' ? action(store.dispatch, store.getState, undefined) : action,
    subscribe(listener: () => void) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    set(next: StoreState) {
      current = next;
      listeners.forEach((listener) => listener());
    },
    listeners: () => listeners.size,
  };
  return store;
}

const { IntersectionObserver } = window;
let node: HTMLElement;
let visible = true;

beforeEach(() => {
  window.IntersectionObserver = class {
    constructor(private callback: IntersectionObserverCallback) {}
    observe(target: Element) {
      this.callback([{ target, isIntersecting: visible } as IntersectionObserverEntry], this as never);
    }
    unobserve() {
      // nothing to stop
    }
    disconnect() {
      // nothing to stop
    }
  } as unknown as typeof window.IntersectionObserver;
  jest.spyOn(api, 'getUser').mockResolvedValue(reader);
  jest.spyOn(api, 'getPostComments').mockImplementation(() => new Promise(() => undefined));
  jest.spyOn(emojiData, 'loadEmoji').mockImplementation(() => Promise.resolve({}));
  jest.spyOn(postMessage, 'updateIframeHeight').mockImplementation(() => undefined);
  node = document.createElement('div');
  document.body.append(node);
});
afterEach(() => {
  visible = true;
  mockMaxShown = undefined;
  window.history.replaceState(null, '', window.location.pathname);
  node.remove();
  window.IntersectionObserver = IntersectionObserver;
  resetTextareaIds();
  localStorage.clear();
  jest.useRealTimers();
  jest.restoreAllMocks();
});

const article = (id: string) => node.querySelector<HTMLElement>(`#remark42__comment-${id}`);

/** the widget drawn from the store, once the reader has come */
async function draw(store: ReturnType<typeof testStore>) {
  const root = mountRoot(node, { store: store as never, intl });
  await waitFor(() => expect(node.querySelector('form')).not.toBeNull());
  return root;
}

describe('the plain widget', () => {
  it('keeps the threads it drew when a comment arrives above them', async () => {
    const store = testStore(state(['c1', 'c2']));
    const root = await draw(store);
    const kept = [article('c1'), article('c2')];

    store.set(state(['new', 'c1', 'c2']));

    expect(Array.from(node.querySelectorAll('article[id]'), (a) => a.id.split('-').pop())).toEqual(['new', 'c1', 'c2']);
    expect([article('c1'), article('c2')]).toEqual(kept);
    expect(article('c1')).toBe(kept[0]);
    expect(article('c2')).toBe(kept[1]);
    root.destroy();
  });

  it('keeps the text, focus and caret of the main form while the store changes', async () => {
    const store = testStore(state(['c1']));
    const root = await draw(store);
    const field = node.querySelector<HTMLTextAreaElement>('form textarea')!;
    field.focus();
    field.value = 'a comment in progress';
    field.setSelectionRange(2, 9);
    fireEvent.input(field);

    store.set(state(['new', 'c1'], { theme: 'dark' }));

    expect(node.querySelector('form textarea')).toBe(field);
    expect(field.value).toBe('a comment in progress');
    expect(document.activeElement).toBe(field);
    expect([field.selectionStart, field.selectionEnd]).toEqual([2, 9]);
    expect(node.querySelector('form')!.className).toContain('themeDark');
    root.destroy();
  });

  it('takes away its listeners, its timer and its subscription once destroyed', async () => {
    jest.useFakeTimers();
    // the reader never comes, so the timer that reports the height anyway is still waiting
    jest.spyOn(api, 'getUser').mockImplementation(() => new Promise(() => undefined));
    const added = jest.spyOn(window, 'addEventListener');
    const removed = jest.spyOn(window, 'removeEventListener');
    const store = testStore(state(['c1']));
    const root = mountRoot(node, { store: store as never, intl });
    expect(store.listeners()).toBe(1);
    expect(jest.getTimerCount()).toBeGreaterThan(0);

    root.destroy();

    expect(store.listeners()).toBe(0);
    expect(jest.getTimerCount()).toBe(0);
    // every listener the widget put on the window is taken off it again, the same function each time
    const own = added.mock.calls.map((call: unknown[]) => [call[0], call[1]]);
    expect(own.length).toBeGreaterThan(0);
    const off = removed.mock.calls.map((call: unknown[]) => [call[0], call[1]]);
    for (const [type, listener] of own) {
      expect(off).toContainEqual([type, listener]);
    }
    expect(node.childElementCount).toBe(0);
  });

  it('stops reporting its height once destroyed', async () => {
    const disconnect = jest.spyOn(ResizeObserver.prototype, 'disconnect');
    const store = testStore(state(['c1']));
    const root = await draw(store);
    await waitFor(() => expect(postMessage.updateIframeHeight).toHaveBeenCalled());

    root.destroy();

    expect(disconnect).toHaveBeenCalled();
  });
  // jsdom lays nothing out: an element measures as a 100 px box while it is on the page, and as
  // nothing off it, as a browser measures what the widget sizes from its content
  function measureOnThePage() {
    const size = function (this: HTMLElement) {
      return this.isConnected ? 100 : 0;
    };
    jest.spyOn(HTMLElement.prototype, 'scrollHeight', 'get').mockImplementation(size);
    jest.spyOn(HTMLElement.prototype, 'scrollWidth', 'get').mockImplementation(size);
  }

  it('draws a thread out of view on the page, so its placeholder keeps its size', async () => {
    measureOnThePage();
    visible = false;
    const store = testStore(state(['c1']));
    const root = await draw(store);

    store.set(state(['new', 'c1']));

    expect([article('new')!.style.width, article('new')!.style.height]).toEqual(['100px', '100px']);
    root.destroy();
  });

  it('sizes the main form to a saved draft on the page', async () => {
    measureOnThePage();
    updatePersistedComments(encodeURI(POST), 'a draft\nof several\nlines');
    const root = await draw(testStore(state(['c1'])));

    const field = node.querySelector<HTMLTextAreaElement>('form textarea')!;
    expect(field.value).toBe('a draft\nof several\nlines');
    expect(field.style.height).toBe('100px');
    root.destroy();
  });

  it('gives the main form a new field id when it comes back after the settings', async () => {
    const hidden = { ...reader, id: 'hidden_one', name: 'hidden one' };
    const root = await draw(testStore(state(['c1'], { hiddenUsers: { hidden_one: hidden } } as never)));
    const before = node.querySelector('form textarea')!.id;

    fireEvent.click(getByText(node, 'Show settings'));
    await waitFor(() => expect(node.querySelector('form')).toBeNull());
    fireEvent.click(getByText(node, 'Hide settings'));
    await waitFor(() => expect(node.querySelector('form textarea')).not.toBeNull());

    expect(node.querySelector('form textarea')!.id).not.toBe(before);
    root.destroy();
  });

  it('draws a thread the store holds twice once, and keeps the focus in a later thread', async () => {
    const store = testStore(state(['c1', 'c2']));
    const root = await draw(store);
    const later = article('c2')!;
    const button = later.querySelector('button')!;
    button.focus();

    const twice = state(['c1', 'c2']);
    twice.comments.topComments = ['new', 'new', 'c1', 'c2'];
    twice.comments.allComments.new = comment('new');
    store.set(twice);
    // and once more, with the store as it is
    store.set({ ...twice });

    expect(Array.from(node.querySelectorAll('article[id]'), (a) => a.id.split('-').pop())).toEqual(['new', 'c1', 'c2']);
    expect(article('c2')).toBe(later);
    expect(document.activeElement).toBe(button);
    root.destroy();
  });

  // a reload bringing a thread to the top under the sort by activity moved the thread holding the focus
  it('keeps the focus in a thread the store brings to the top', async () => {
    const store = testStore(state(['c1', 'c2']));
    const root = await draw(store);
    const later = article('c2')!;
    const button = later.querySelector('button')!;
    button.focus();

    store.set(state(['c2', 'c1']));

    expect(Array.from(node.querySelectorAll('article[id]'), (a) => a.id.split('-').pop())).toEqual(['c2', 'c1']);
    expect(article('c2')).toBe(later);
    expect(document.activeElement).toBe(button);
    root.destroy();
  });

  // threads put on the page before they were placed made the thread already there look out of place
  it('keeps a thread with a selection in it in place while newer threads arrive above it', async () => {
    const store = testStore(state(['c1']));
    const root = await draw(store);
    const kept = article('c1')!;
    const list = kept.closest('[role="list"]')!;
    const text = kept.querySelector('p')!;
    document.getSelection()!.selectAllChildren(text);
    const observer = new MutationObserver(() => {});
    observer.observe(list, { childList: true });

    store.set(state(['new1', 'new2', 'c1']));

    const taken = observer.takeRecords().flatMap((r) => Array.from(r.removedNodes));
    observer.disconnect();
    expect(Array.from(node.querySelectorAll('article[id]'), (a) => a.id.split('-').pop())).toEqual([
      'new1',
      'new2',
      'c1',
    ]);
    expect(taken.some((n) => n.contains(kept))).toBe(false);
    expect(document.getSelection()!.toString()).toBe('c1');
    root.destroy();
  });

  // pinned comments put on the page before they were placed made the one already there look out of place
  it('keeps a pinned comment with a selection in it in place while newer pinned comments arrive above it', async () => {
    const pinned = (ids: string[]) => {
      const next = state(['c1', 'p1', 'p2', 'p3']);
      next.comments.pinnedComments = ids;
      return next;
    };
    const store = testStore(pinned(['p3']));
    const root = await draw(store);
    const region = node.querySelector('[role="region"]')!;
    const kept = region.children[0];
    document.getSelection()!.selectAllChildren(kept.querySelector('p')!);
    const observer = new MutationObserver(() => {});
    observer.observe(region, { childList: true });

    store.set(pinned(['p1', 'p2', 'p3']));

    const taken = observer.takeRecords().flatMap((r) => Array.from(r.removedNodes));
    observer.disconnect();
    expect(Array.from(region.children, (a) => a.querySelector('p')!.textContent)).toEqual(['p1', 'p2', 'p3']);
    expect(region.children[2]).toBe(kept);
    expect(taken.some((n) => n.contains(kept))).toBe(false);
    expect(document.getSelection()!.toString()).toBe('p3');
    root.destroy();
  });

  it('counts a thread the store holds twice once against max_shown_comments', async () => {
    mockMaxShown = 2;
    const store = testStore(state(['c1']));
    const root = await draw(store);

    const twice = state(['c1']);
    twice.comments.topComments = ['new', 'new', 'c1'];
    twice.comments.allComments.new = comment('new');
    store.set(twice);

    expect(Array.from(node.querySelectorAll('article[id]'), (a) => a.id.split('-').pop())).toEqual(['new', 'c1']);
    expect(node.textContent).not.toContain('Show more');
    root.destroy();
  });

  it('takes the highlight timer of a followed link away once destroyed', async () => {
    jest.useFakeTimers();
    window.history.replaceState(null, '', '#remark42__comment-c1');
    jest.spyOn(api, 'getPostComments').mockResolvedValue({
      comments: [],
      info: { url: POST, count: 1, read_only: false },
    });
    const root = mountRoot(node, { store: testStore(state(['c1'])) as never, intl });
    // the reader and the comments come, and the link is followed on the next turn
    await jest.advanceTimersByTimeAsync(0);
    expect(article('c1')?.classList.contains('comment_highlighting')).toBe(true);
    // what is left is the 5 s timer that takes the highlight off
    expect(jest.getTimerCount()).toBeGreaterThan(0);

    root.destroy();

    expect(jest.getTimerCount()).toBe(0);
  });
  /** a link to a comment on a page not loaded yet; the answer for the rest of the thread waits */
  async function followFarLink() {
    jest.useFakeTimers();
    window.history.replaceState(null, '', '#remark42__comment-far');
    let rest!: (value: Awaited<ReturnType<typeof api.getPostComments>>) => void;
    const empty = { comments: [], info: { url: POST, count: 9, read_only: false } };
    // every request is answered, so the chain the store keeps its page requests on is free for the
    // next case; the request for the rest of the thread waits until the case answers it
    jest
      .spyOn(api, 'getPostComments')
      .mockResolvedValue(empty)
      .mockResolvedValueOnce(empty)
      .mockImplementationOnce(() => new Promise((resolve) => (rest = resolve)));
    // the linked comment is one of this thread's, so the rest of the thread is asked for
    jest.spyOn(api, 'getComment').mockResolvedValue(comment('far'));
    const store = testStore(state(['c1']));
    store.getState().comments.page.countLeft = 8;
    const root = mountRoot(node, { store: store as never, intl });
    // the reader and the comments come, the link is followed, and the rest of the thread asked for
    for (let i = 0; i < 10 && jest.mocked(api.getPostComments).mock.calls.length < 2; i++) {
      await jest.advanceTimersByTimeAsync(0);
    }
    expect(api.getPostComments).toHaveBeenCalledTimes(2);
    const answer = async () => {
      rest({ comments: [], info: { url: POST, count: 9, read_only: false } });
      for (let i = 0; i < 10; i++) {
        await jest.advanceTimersByTimeAsync(0);
      }
    };
    return { root, answer };
  }

  it('follows a link again once the rest of the thread has come', async () => {
    const { root, answer } = await followFarLink();
    const waiting = jest.getTimerCount();

    await answer();

    // the link is followed again, and the widget sets a timer to scroll to the comment
    expect(jest.getTimerCount()).toBe(waiting + 1);
    root.destroy();
  });

  it('follows a link no further once destroyed while the rest of the thread loads', async () => {
    const { root, answer } = await followFarLink();

    root.destroy();
    await answer();

    expect(jest.getTimerCount()).toBe(0);
  });
  it('loads no more of the thread once destroyed while the linked comment is looked up', async () => {
    jest.useFakeTimers();
    window.history.replaceState(null, '', '#remark42__comment-far');
    const empty = { comments: [], info: { url: POST, count: 9, read_only: false } };
    const getPostComments = jest.spyOn(api, 'getPostComments').mockResolvedValue(empty);
    let found!: (value: Comment) => void;
    jest.spyOn(api, 'getComment').mockImplementation(() => new Promise((resolve) => (found = resolve)));
    const store = testStore(state(['c1']));
    store.getState().comments.page.countLeft = 8;
    const root = mountRoot(node, { store: store as never, intl });
    for (let i = 0; i < 10 && !found; i++) {
      await jest.advanceTimersByTimeAsync(0);
    }
    expect(found).toBeDefined();
    expect(getPostComments).toHaveBeenCalledTimes(1);

    root.destroy();
    found(comment('far'));
    for (let i = 0; i < 10; i++) {
      await jest.advanceTimersByTimeAsync(0);
    }

    // the server said the comment is this thread's, but the widget is gone
    expect(getPostComments).toHaveBeenCalledTimes(1);
  });
});
