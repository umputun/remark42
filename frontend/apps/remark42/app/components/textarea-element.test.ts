import { textareaElement } from './textarea-element.js';

describe('the plain textarea', () => {
  // nothing else resizes a field that is given no text by its caller, as the sign-in token field is
  it('grows on input when the caller listens to it as well', () => {
    const onInput = jest.fn();
    const { textarea } = textareaElement({ id: 't' }, { onInput });

    // jsdom lays nothing out, so the height the text needs is given here
    Object.defineProperty(textarea, 'scrollHeight', { configurable: true, value: 120 });
    textarea.value = 'a pasted token';
    textarea.dispatchEvent(new Event('input'));

    expect(textarea.style.height).toBe('120px');
    expect(onInput).toHaveBeenCalledTimes(1);
  });

  // the comment form cuts its text at the size limit, so the text it passes back can be shorter
  // than what the field held when the event fired
  it('leaves the height to the text when the caller controls it', () => {
    const field = textareaElement({ id: 't' }, { onInput: jest.fn(), controlled: true });
    field.setValue('kept');
    const height = field.textarea.style.height;

    Object.defineProperty(field.textarea, 'scrollHeight', { configurable: true, value: 420 });
    field.textarea.value = 'kept and a lot more';
    field.textarea.dispatchEvent(new Event('input'));

    expect(field.textarea.style.height).toBe(height);
  });

  it('holds the text it is given', () => {
    const field = textareaElement({ id: 't' }, { controlled: true });
    field.setValue('hi');

    expect(field.textarea.value).toBe('hi');
  });
});
