import { fireEvent } from '@testing-library/dom';

import * as api from 'common/api';
import { CommentMode, type User } from 'common/types';
import type { StoreState } from 'store';
import { COMMENT_PATCH } from 'store/comments/types';
import { act, render } from 'tests/utils';
import { drawForm } from 'tests/comment-form';
import * as emojiData from 'components/comment-form/emoji-data';
import * as formDeps from 'components/comment-form/form-deps';
import { resetTextareaIds } from 'components/comment-form/form-deps';

import { mountConnectedComment, type OwnProps } from './connect';

const reader: User = { id: 'reader', name: 'reader', picture: '', ip: '', admin: false, block: false, verified: false };

const data: OwnProps['data'] = {
  id: 'c1',
  pid: '',
  text: '<p>text</p>',
  orig: 'text',
  vote: 0,
  score: 2,
  voted_ips: [],
  time: new Date().toISOString(),
  locator: { url: 'http://localhost/post/1', site: 'remark' },
  user: { ...reader, id: 'author', name: 'author' },
};

/** a store with the comment's reply form open, for this reader and theme */
function state(change: Partial<StoreState> = {}, mode = CommentMode.Reply): Partial<StoreState> {
  return {
    user: reader,
    theme: 'light',
    bannedUsers: [],
    collapsedThreads: {},
    info: { url: 'http://localhost/post/1', count: 1, read_only: false },
    comments: { activeComment: { id: 'c1', state: mode } } as StoreState['comments'],
    ...change,
  };
}

const own = (change: Partial<OwnProps> = {}): OwnProps => ({ view: 'main', level: 0, data, inView: true, ...change });

/** the connected comment in an article of its own */
function drawConnected(props: OwnProps = own(), forms = true) {
  return (root: HTMLElement, { store, intl }: Parameters<Parameters<typeof render>[0]>[1]) =>
    mountConnectedComment(root.appendChild(document.createElement('article')), props, {
      store: store as never,
      intl,
      forms,
    });
}

beforeEach(() => {
  jest.spyOn(emojiData, 'loadEmoji').mockImplementation(() => Promise.resolve({}));
});
afterEach(() => {
  resetTextareaIds();
  localStorage.clear();
  jest.restoreAllMocks();
});

describe('the connected comment', () => {
  it('subscribes nothing of its own to the store, even with its reply form open', () => {
    let subscribe: jest.SpyInstance | undefined;
    const { container } = render((root, drawing) => {
      subscribe = jest.spyOn(drawing.store, 'subscribe');
      return drawConnected()(root, drawing);
    }, state());

    expect(container.querySelector('form')).not.toBeNull();
    // the owner draws the comment again on a change of the store
    expect(subscribe).not.toHaveBeenCalled();
  });

  it('gives the reply form the reader and the theme of the store as it draws', () => {
    let current = state({ user: reader, theme: 'dark' });
    const view = render((root, drawing) => {
      drawing.store.getState = () => current;
      return drawConnected()(root, drawing);
    }, current);
    const form = () => view.container.querySelector('form')!;
    expect(form().className).toContain('themeDark');
    expect(view.queryByText('Sign in')).toBeNull();

    current = state({ user: null, theme: 'light' });
    view.part.update(own());

    expect(form().className).toContain('themeLight');
    expect(view.getByText('Sign in')).toBeTruthy();
  });

  it('numbers its forms’ fields apart from the other forms of the page', () => {
    const { container } = render((root, drawing) => {
      const comment = drawConnected()(root, drawing);
      const page = drawForm({
        id: 'page',
        user: reader,
        theme: 'light',
        onSubmit: () => Promise.resolve(),
        getPreview: () => Promise.resolve(''),
      })(root, drawing);
      return {
        destroy() {
          comment.destroy();
          page.destroy();
        },
      };
    }, state());

    // what the label and the toolbar need is that no two fields have the same id
    const ids = Array.from(container.querySelectorAll('textarea')).map((t) => t.id);
    expect(ids.sort()).toEqual(['textarea_1', 'textarea_2']);
  });

  it('stores the score a vote comes back with', async () => {
    jest.spyOn(api, 'putCommentVote').mockImplementation(() => Promise.resolve({ id: 'c1', score: 3 }));
    const { container, store } = render(drawConnected(own(), false), state({}, CommentMode.None));

    fireEvent.click(container.querySelector('[title="Vote up"]')!);
    await act(async () => {});

    expect(store.getActions()).toContainEqual({ type: COMMENT_PATCH, patch: { id: 'c1', score: 3, vote: 1 } });
  });

  it('keeps the plain nodes when the thread draws again', () => {
    const view = render(drawConnected(own(), false), state({}, CommentMode.None));
    const before = Array.from(view.container.querySelectorAll('*'));

    view.part.update(own({ repliesCount: 2 }));

    const after = Array.from(view.container.querySelectorAll('*'));
    expect(after).toHaveLength(before.length);
    after.forEach((node, i) => expect(node).toBe(before[i]));
  });

  it('leaves the comment as it is when nothing it draws changed', () => {
    const base = jest.spyOn(formDeps, 'formBase');
    const view = render(drawConnected(), state());
    expect(base).toHaveBeenCalledTimes(1);

    view.part.update(own());
    // an update with the same props and the same store draws nothing and builds no new deps
    expect(base).toHaveBeenCalledTimes(1);

    view.part.update(own({ repliesCount: 2 }));
    expect(base).toHaveBeenCalledTimes(2);
  });
});
