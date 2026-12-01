// The markdown toolbar above the comment field, in plain JavaScript. It does what the toolbar
// package it replaced did for the buttons the form has: a button applies its markdown to the
// field's selection on a click, Space or Enter, and the arrow keys, Home and End move between the
// buttons, which take turns in the tab order. The buttons are buttons, so the browser turns Space
// and Enter into a click.

import { element } from '../../common/dom.js';
import { intl } from '../../common/intl.ts';
import { defineMessages } from '../../common/intl-message.ts';
import { insertText } from './insert-text.js';
import { formatSelection, STYLES } from './markdown-format.js';
import { toolbarIcons } from './markdown-toolbar-icons.js';
import styles from './markdown-toolbar.module.css';

export const messages = defineMessages({
  bold: { id: 'toolbar.bold', defaultMessage: 'Bold' },
  header: { id: 'toolbar.header', defaultMessage: 'Heading' },
  italic: { id: 'toolbar.italic', defaultMessage: 'Italic' },
  quote: { id: 'toolbar.quote', defaultMessage: 'Quote' },
  code: { id: 'toolbar.code', defaultMessage: 'Code' },
  link: { id: 'toolbar.link', defaultMessage: 'Link' },
  unorderedList: { id: 'toolbar.unordered-list', defaultMessage: 'Bulleted list' },
  orderedList: { id: 'toolbar.ordered-list', defaultMessage: 'Numbered list' },
  attachImage: {
    id: 'toolbar.attach-image',
    defaultMessage: 'Attach an image, drag and drop one, or paste one from the clipboard',
  },
});

/**
 * The buttons in their groups, each with its style, label and icon.
 *
 * @type {Array<Array<{ style: string, label: keyof typeof messages, icon: keyof typeof toolbarIcons }>>}
 */
const GROUPS = [
  [
    { style: 'header', label: 'header', icon: 'header' },
    { style: 'bold', label: 'bold', icon: 'bold' },
    { style: 'italic', label: 'italic', icon: 'italic' },
  ],
  [
    { style: 'quote', label: 'quote', icon: 'quote' },
    { style: 'code', label: 'code', icon: 'code' },
    { style: 'link', label: 'link', icon: 'link' },
  ],
  [
    { style: 'unordered-list', label: 'unorderedList', icon: 'unorderedList' },
    { style: 'ordered-list', label: 'orderedList', icon: 'orderedList' },
  ],
];

/**
 * @typedef {object} ToolbarProps
 * @property {boolean} allowUpload  whether the toolbar offers to attach an image
 */

/**
 * The buttons a key can move between: those on the page, in order. One that takes no space is
 * skipped, as the package skipped it.
 *
 * @param {HTMLElement} toolbar
 * @returns {HTMLButtonElement[]}
 */
function visibleButtons(toolbar) {
  /** @type {HTMLButtonElement[]} */
  const buttons = Array.from(toolbar.querySelectorAll('button'));
  return buttons.filter((button) => !button.hidden && (button.offsetWidth > 0 || button.offsetHeight > 0));
}

/**
 * @param {HTMLTextAreaElement} field  the field the buttons edit
 * @param {(files: File[]) => Promise<void>} uploadImages  attaches the images picked
 * @param {ToolbarProps} initial
 */
export function markdownToolbar(field, uploadImages, initial) {
  let props = initial;

  const root = element('div', { class: styles.toolbar, role: 'toolbar', tabindex: '0' });

  /** @param {keyof typeof messages} label */
  const itemAttributes = (label) => {
    const text = intl.formatMessage(messages[label]);
    return { class: styles.item, title: text, 'aria-label': text };
  };

  /**
   * @param {string} style
   * @param {Event} [evt]
   */
  function apply(style, evt) {
    evt?.preventDefault();
    field.focus();
    const edit = formatSelection(field.value, field.selectionStart, field.selectionEnd, STYLES[style]);
    field.setSelectionRange(edit.start, edit.end);
    insertText(field, edit.text, edit.selectionStart, edit.selectionEnd);
  }

  const groups = GROUPS.map((buttons) => {
    const group = element('div', { class: styles.group });
    for (const { style, label, icon } of buttons) {
      // out of the tab order until the toolbar first takes the focus and gives one button the turn
      const button = element('button', { ...itemAttributes(label), type: 'button', tabindex: '-1' }, [
        toolbarIcons[icon](),
      ]);
      button.addEventListener('click', (evt) => apply(style, evt));
      group.append(button);
    }
    root.append(group);
    return group;
  });

  const fileInput = element('input', { multiple: true, class: styles.fileInput, type: 'file' });
  const upload = element('label', itemAttributes('attachImage'), [fileInput, toolbarIcons.image()]);
  fileInput.addEventListener('change', async () => {
    const files = fileInput.files;
    if (!(props.allowUpload && files && files.length !== 0)) {
      return;
    }
    await uploadImages(Array.from(files));
    fileInput.value = '';
  });

  /** @param {KeyboardEvent} evt */
  function onKeydown(evt) {
    const { key } = evt;
    if (key !== 'ArrowRight' && key !== 'ArrowLeft' && key !== 'Home' && key !== 'End') {
      return;
    }
    const buttons = visibleButtons(root);
    const index = buttons.indexOf(/** @type {HTMLButtonElement} */ (evt.target));
    const { length } = buttons;
    if (index === -1) {
      return;
    }
    let next = 0;
    if (key === 'ArrowLeft') next = index - 1;
    if (key === 'ArrowRight') next = index + 1;
    if (key === 'End') next = length - 1;
    if (next < 0) next = length - 1;
    if (next > length - 1) next = 0;
    buttons.forEach((button, i) => button.setAttribute('tabindex', i === next ? '0' : '-1'));
    evt.preventDefault();
    buttons[next].focus();
  }

  // the first time the focus comes to the toolbar or to one of its buttons, as it does when most
  // browsers focus a pressed button, the toolbar leaves the tab order and hands the focus to its
  // first button, and the buttons take turns in the tab order from then on
  /** @param {FocusEvent} evt */
  function onFirstFocus(evt) {
    const buttons = visibleButtons(root);
    if (evt.target !== root && !buttons.some((button) => button === evt.target)) {
      return;
    }
    root.removeEventListener('focusin', onFirstFocus);
    root.removeAttribute('tabindex');
    buttons.forEach((button, i) => button.setAttribute('tabindex', i === 0 ? '0' : '-1'));
    buttons[0]?.focus();
  }

  root.addEventListener('keydown', onKeydown);
  root.addEventListener('focusin', onFirstFocus);

  function render() {
    if (props.allowUpload && upload.parentNode !== groups[1]) {
      groups[1].append(upload);
    } else if (!props.allowUpload) {
      upload.remove();
    }
  }

  render();

  return {
    root,
    /** @param {ToolbarProps} next */
    update(next) {
      props = next;
      render();
    },
    destroy() {
      root.removeEventListener('keydown', onKeydown);
      root.removeEventListener('focusin', onFirstFocus);
      root.removeAttribute('tabindex');
    },
  };
}
