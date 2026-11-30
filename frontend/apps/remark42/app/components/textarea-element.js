import { element } from '../common/dom.js';

/** @param {HTMLTextAreaElement} textarea */
function autoResize(textarea) {
  textarea.style.height = '';
  textarea.style.height = `${textarea.scrollHeight}px`;
}

/**
 * @typedef {object} TextareaOptions
 * @property {(evt: Event) => void} [onInput]
 * @property {boolean} [controlled]  the caller passes the text back through setValue after each
 *   input, and the height follows what it passes
 */

/**
 * A textarea that grows with its text, written in the direction of the text. resize() measures it
 * again; call it once the textarea is on the page, since a detached one has no height to measure.
 *
 * @param {Record<string, import('../common/dom.js').AttributeValue>} attributes
 * @param {TextareaOptions} [options]
 */
export function textareaElement(attributes, { onInput, controlled = false } = {}) {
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
    /**
     * The text, set when it differs from what the field holds, and the height measured again.
     *
     * @param {string} value
     */
    setValue(value) {
      if (textarea.value !== value) {
        textarea.value = value;
      }
      autoResize(textarea);
    },
  };
}
