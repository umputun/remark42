import { fireEvent } from '@testing-library/dom';

import { user } from '__stubs__/user';
import { act, render } from 'tests/utils';
import { drawForm, type FormProps } from 'tests/comment-form';
import { sleep } from 'utils/sleep';

import * as emojiData from './emoji-data';
import { resetTextareaIds } from './form-deps';

/** a page's form for the main comment, with these props changed */
function props(change: Partial<FormProps> = {}): FormProps {
  return {
    id: '1',
    mode: 'main',
    theme: 'light',
    user,
    onSubmit: () => Promise.resolve(),
    getPreview: () => Promise.resolve(''),
    ...change,
  };
}

afterEach(() => {
  resetTextareaIds();
  localStorage.clear();
  jest.restoreAllMocks();
});

describe('the comment form as a page draws it', () => {
  it('keeps the field, its focus and its caret when the parent renders again', () => {
    const view = render(drawForm(props()), { user, theme: 'light' });
    const field = view.container.querySelector('textarea')!;
    field.focus();
    field.value = 'hello world';
    field.setSelectionRange(3, 8);
    fireEvent.input(field);
    view.part.update(props({ theme: 'dark', mix: 'other' }));
    expect(view.container.querySelector('textarea')).toBe(field);
    expect(document.activeElement).toBe(field);
    expect([field.selectionStart, field.selectionEnd]).toEqual([3, 8]);
    expect(view.container.querySelector('form')!.className).toBe('root themeDark other');
  });

  it('gives each form a field id of its own, kept across renders', () => {
    const first = render(drawForm(props()), { user, theme: 'light' });
    const second = render(drawForm(props({ id: '2' })), { user, theme: 'light' });
    first.part.update(props({ mode: 'reply' }));
    expect(first.container.querySelector('textarea')!.id).toBe('textarea_1');
    expect(second.container.querySelector('textarea')!.id).toBe('textarea_2');
    expect(first.container.querySelector('markdown-toolbar')!.getAttribute('for')).toBe('textarea_1');
  });

  it('sends the emoji the completion just put in', async () => {
    jest.spyOn(emojiData, 'loadEmoji').mockImplementation(() => Promise.resolve({ smile: '😄' }));
    jest.spyOn(HTMLElement.prototype, 'offsetWidth', 'get').mockReturnValue(100);
    Element.prototype.scrollIntoView = () => {};
    Range.prototype.getBoundingClientRect = () => new DOMRect();
    const onSubmit = jest.fn(() => Promise.resolve());
    const view = render(drawForm(props({ onSubmit })), { user, theme: 'light' });
    const field = view.container.querySelector('textarea')!;
    act(() => field.focus());
    field.value = 'hi :sm';
    field.setSelectionRange(6, 6);
    fireEvent.input(field);
    await act(() => sleep(0));
    fireEvent.keyDown(field, { key: 'Enter' });
    fireEvent.click(view.getByText('Send'));
    await act(() => sleep(0));
    expect(onSubmit).toHaveBeenCalledWith('hi :smile: ', '');
    // @ts-expect-error jsdom has none of its own
    delete Element.prototype.scrollIntoView;
    // @ts-expect-error jsdom has none of its own
    delete Range.prototype.getBoundingClientRect;
  });

  it('takes its listeners away when it goes', () => {
    const removed = jest.spyOn(document, 'removeEventListener');
    const view = render(drawForm(props({ user: null })), { user: null, theme: 'light' });
    fireEvent.click(view.getByText('Sign in'));
    view.unmount();
    expect(removed.mock.calls.map(([type]) => type)).toContain('click');
  });
});
