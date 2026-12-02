import { type AttributeValue, element } from '../common/dom.ts';

function autoResize(textarea: HTMLTextAreaElement) {
  textarea.style.height = '';
  textarea.style.height = `${textarea.scrollHeight}px`;
}

interface TextareaOptions {
  onInput?: (evt: Event) => void;
  /**
   * the caller passes the text back through setValue after each
   *   input, and the height follows what it passes
   */
  controlled?: boolean;
}

/**
 * A textarea that grows with its text, written in the direction of the text. resize() measures it
 * again; call it once the textarea is on the page, since a detached one has no height to measure.
 */
export function textareaElement(
  attributes: Record<string, AttributeValue>,
  { onInput, controlled = false }: TextareaOptions = {},
) {
  const textarea = element('textarea', { ...attributes, dir: 'auto' });
  textarea.addEventListener('input', (evt) => {
    if (!onInput || !controlled) {
      autoResize(textarea);
    }
    onInput?.(evt);
  });

  return {
    textarea,
    resize() {
      autoResize(textarea);
    },
    /** The text, set when it differs from what the field holds, and the height measured again. */
    setValue(value: string) {
      if (textarea.value !== value) {
        textarea.value = value;
      }
      autoResize(textarea);
    },
  };
}
