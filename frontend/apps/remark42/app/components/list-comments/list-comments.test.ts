import type { Comment } from 'common/types';

import { renderList } from './list-comments.js';

function makeComment(overrides: Partial<Record<string, unknown>> = {}): Comment {
  return {
    id: 'c1',
    text: '<p>first paragraph</p><p>second &amp; <b>bold</b></p>',
    user: { name: 'Alice' },
    locator: { url: 'https://example.com/post/', site: 'remark' },
    title: 'A post',
    delete: false,
    ...overrides,
  } as unknown as Comment;
}

describe('renderList', () => {
  it('shows the start of the comment as text', () => {
    const list = renderList([makeComment()], 'en');
    const snippet = list.querySelector('.raw-content');

    expect(snippet?.textContent).toBe('first paragraph second & bold');
    expect(snippet?.children).toHaveLength(0);
  });

  it('cuts a long comment to its first hundred characters', () => {
    const text = 'a'.repeat(150);
    const list = renderList([makeComment({ text: `<p>${text}</p>` })], 'en');

    expect(list.querySelector('.raw-content')?.textContent).toBe(`${'a'.repeat(100)}...`);
  });

  it('follows the direction of the locale', () => {
    expect(renderList([makeComment()], 'he').dir).toBe('rtl');
    expect(renderList([makeComment()], 'en').dir).toBe('ltr');
  });

  // the wrapping rule is checked in a browser by TestWidgets_LastCommentsRendersIntoTheHostPage:
  // jest maps every stylesheet to one stub, so here two modules' classes are indistinguishable
  it('keeps raw-content on the snippet as the class host pages style it by', () => {
    const snippet = renderList([makeComment()], 'en').querySelector('div[dir="auto"]');

    expect(snippet?.classList.contains('raw-content')).toBe(true);
  });

  it('links the comment to its place in the thread', () => {
    const link = renderList([makeComment()], 'en').querySelector('a');

    expect(link?.getAttribute('href')).toBe('https://example.com/post/#remark42__comment-c1');
  });
});
