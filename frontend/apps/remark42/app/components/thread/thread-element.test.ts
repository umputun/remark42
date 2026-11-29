import { fireEvent } from '@testing-library/dom';

import { createIntl } from 'common/intl';
import en from 'locales/en.json';
import { CommentMode, type Comment } from 'common/types';
import type { StoreState } from 'store';
import { resetTextareaIds } from 'components/comment-form/form-deps';
import * as emojiData from 'components/comment-form/emoji-data';

import { mountThread } from './thread-element.js';

const intl = createIntl('en', en);

function comment(id: string, pid: string): Comment {
  return {
    id,
    pid,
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

/** a state holding these comments, `[id, parent id]` with the parent first */
function state(entries: Array<[string, string]>, change: Partial<StoreState['comments']> = {}): StoreState {
  const allComments: Record<string, Comment> = {};
  const childComments: Record<string, string[]> = {};
  for (const [id, pid] of entries) {
    allComments[id] = comment(id, pid);
    if (pid) (childComments[pid] ||= []).push(id);
  }
  return {
    comments: {
      sort: '-active',
      isFetching: false,
      topComments: [],
      pinnedComments: [],
      activeComment: null,
      allComments,
      childComments,
      page: { countLeft: 0, lastComment: '', loaded: 0, undeleted: 0 },
      ...change,
    },
    collapsedThreads: {},
    theme: 'light',
    info: { url: 'http://localhost/post/1', count: entries.length, read_only: false },
    hiddenUsers: {},
    bannedUsers: [],
    user: { id: 'reader', name: 'reader', picture: '', ip: '', admin: false, block: false, verified: false },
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
  };
  return store;
}

const unobserved: Element[] = [];
const { IntersectionObserver } = window;
let visible = true;

beforeAll(() => {
  // every comment is in view at once
  window.IntersectionObserver = class {
    constructor(private callback: IntersectionObserverCallback) {}
    observe(target: Element) {
      this.callback([{ target, isIntersecting: visible } as IntersectionObserverEntry], this as never);
    }
    unobserve(target: Element) {
      unobserved.push(target);
    }
    disconnect() {
      // nothing to stop
    }
  } as unknown as typeof window.IntersectionObserver;
});
afterAll(() => {
  window.IntersectionObserver = IntersectionObserver;
});

let drawn: Array<{ root: HTMLElement; destroy(): void }> = [];

/** the thread of c1 on the page, drawn from the store */
function draw(store: ReturnType<typeof testStore>) {
  const root = document.createElement('div');
  document.body.append(root);
  const thread = mountThread(root, { id: 'c1', level: 0 }, { store: store as never, intl, revealed: () => new Set() });
  drawn.push({ root, destroy: thread.destroy });
  return { root, thread };
}

const article = (root: Element, id: string) => root.querySelector<HTMLElement>(`#remark42__comment-${id}`)!;
const order = (root: Element) => Array.from(root.querySelectorAll('article[id]'), (a) => a.id.split('-').pop());

beforeEach(() => {
  jest.spyOn(emojiData, 'loadEmoji').mockImplementation(() => Promise.resolve({}));
});
afterEach(() => {
  drawn.forEach(({ root, destroy }) => {
    destroy();
    root.remove();
  });
  drawn = [];
  unobserved.length = 0;
  visible = true;
  resetTextareaIds();
  localStorage.clear();
  jest.restoreAllMocks();
});

describe('the plain thread', () => {
  it('keeps the node of every comment that stays, through replies added, removed and moved', () => {
    const store = testStore(
      state([
        ['c1', ''],
        ['a', 'c1'],
        ['b', 'c1'],
        ['c', 'c1'],
      ])
    );
    const { root, thread } = draw(store);
    const before = { a: article(root, 'a'), b: article(root, 'b'), c: article(root, 'c') };

    // c moves before a, b leaves and d arrives between them
    const next = state([
      ['c1', ''],
      ['c', 'c1'],
      ['d', 'c1'],
      ['a', 'c1'],
    ]);
    next.comments.childComments.c1 = ['c', 'd', 'a'];
    // the owner draws the thread again on a change of the store, as the root does
    store.set(next);
    thread.update();

    expect(order(root)).toEqual(['c1', 'c', 'd', 'a']);
    expect(article(root, 'a')).toBe(before.a);
    expect(article(root, 'c')).toBe(before.c);
    expect(root.contains(before.b)).toBe(false);
  });

  it('keeps an open reply form with its text, focus and caret while a reply is added above it', () => {
    const entries: Array<[string, string]> = [
      ['c1', ''],
      ['a', 'c1'],
    ];
    const store = testStore(state(entries, { activeComment: { id: 'a', state: CommentMode.Reply } }));
    const { root, thread } = draw(store);
    const field = article(root, 'a').querySelector('textarea')!;
    field.focus();
    field.value = 'a reply in progress';
    field.setSelectionRange(2, 7);
    fireEvent.input(field);

    const next = state([['c1', ''], ['new', 'c1'], ...entries.slice(1)], {
      activeComment: { id: 'a', state: CommentMode.Reply },
    });
    next.comments.childComments.c1 = ['new', 'a'];
    store.set(next);
    thread.update();

    expect(order(root)).toEqual(['c1', 'new', 'a']);
    expect(article(root, 'a').querySelector('textarea')).toBe(field);
    expect(field.value).toBe('a reply in progress');
    expect(document.activeElement).toBe(field);
    expect([field.selectionStart, field.selectionEnd]).toEqual([2, 7]);
  });

  it('keeps the focus in a reply while two new replies land above it', () => {
    const entries: Array<[string, string]> = [
      ['c1', ''],
      ['a', 'c1'],
    ];
    const store = testStore(state(entries, { activeComment: { id: 'a', state: CommentMode.Reply } }));
    const { root, thread } = draw(store);
    const field = article(root, 'a').querySelector('textarea')!;
    field.focus();

    const next = state([['c1', ''], ['x', 'c1'], ['y', 'c1'], ...entries.slice(1)], {
      activeComment: { id: 'a', state: CommentMode.Reply },
    });
    next.comments.childComments.c1 = ['x', 'y', 'a'];
    store.set(next);
    thread.update();

    expect(order(root)).toEqual(['c1', 'x', 'y', 'a']);
    expect(document.activeElement).toBe(field);
  });

  // a reload putting a reader's own reply back in server order moved the reply with the open form
  it('keeps the focus and caret in a reply form when a reload swaps the reply with the one before it', () => {
    const mode = { activeComment: { id: 'a', state: CommentMode.Reply } };
    const first = state(
      [
        ['c1', ''],
        ['a', 'c1'],
        ['new', 'c1'],
      ],
      mode
    );
    first.comments.childComments.c1 = ['new', 'a'];
    const store = testStore(first);
    const { root, thread } = draw(store);
    const field = article(root, 'a').querySelector('textarea')!;
    field.focus();
    field.value = 'a reply in progress';
    field.setSelectionRange(2, 7);
    fireEvent.input(field);

    store.set(
      state(
        [
          ['c1', ''],
          ['a', 'c1'],
          ['new', 'c1'],
        ],
        mode
      )
    );
    thread.update();

    expect(order(root)).toEqual(['c1', 'a', 'new']);
    expect(article(root, 'a').querySelector('textarea')).toBe(field);
    expect(field.value).toBe('a reply in progress');
    expect(document.activeElement).toBe(field);
    expect([field.selectionStart, field.selectionEnd]).toEqual([2, 7]);
  });

  it('stops watching every comment it drew once it is destroyed', () => {
    const store = testStore(
      state([
        ['c1', ''],
        ['a', 'c1'],
      ])
    );
    const { root, thread } = draw(store);
    const articles = [article(root, 'c1'), article(root, 'a')];

    thread.destroy();
    drawn = [];

    expect(unobserved).toEqual(expect.arrayContaining(articles));
    expect(unobserved).toHaveLength(2);
  });

  it('takes a reply that leaves off the watch', () => {
    const store = testStore(
      state([
        ['c1', ''],
        ['a', 'c1'],
      ])
    );
    const { root, thread } = draw(store);
    const gone = article(root, 'a');

    store.set(state([['c1', '']]));
    thread.update();

    expect(unobserved).toEqual([gone]);
  });
  // jsdom lays nothing out: an element measures as a 100 px box while it is on the page, and as
  // nothing off it, which is what a browser measures for the placeholder of a comment
  function measureOnThePage() {
    const size = function (this: HTMLElement) {
      return this.isConnected ? 100 : 0;
    };
    jest.spyOn(HTMLElement.prototype, 'scrollHeight', 'get').mockImplementation(size);
    jest.spyOn(HTMLElement.prototype, 'scrollWidth', 'get').mockImplementation(size);
  }

  it('draws a reply out of view on the page, so its placeholder keeps its size', () => {
    measureOnThePage();
    visible = false;
    const store = testStore(state([['c1', '']]));
    const { thread } = draw(store);

    store.set(
      state([
        ['c1', ''],
        ['a', 'c1'],
      ])
    );
    thread.update();

    const reply = article(drawn[0].root, 'a');
    expect([reply.style.width, reply.style.height]).toEqual(['100px', '100px']);
  });

  it('draws a reply the store holds twice once', () => {
    const store = testStore(state([['c1', '']]));
    const { root, thread } = draw(store);
    const twice = state([
      ['c1', ''],
      ['r', 'c1'],
    ]);
    twice.comments.childComments.c1 = ['r', 'r'];

    store.set(twice);
    thread.update();

    expect(order(root)).toEqual(['c1', 'r']);
  });
});
