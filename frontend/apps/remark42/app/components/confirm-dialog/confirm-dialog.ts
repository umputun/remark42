// An inline question under a comment's actions, asked in place of window.confirm, which iOS Safari
// blocks inside an iframe. mountConfirmDialog fills an element the caller owns; update() changes the
// question in place, focus() puts the keyboard on the dialog, and destroy() removes its handler.

import { element } from '../../common/dom.ts';
import { defineMessages, intl } from '../../common/intl.ts';
import { buttonElement } from '../button/button-element.ts';

export interface ConfirmDialogProps {
  message: string;
  onConfirm: () => void;
  onCancel: () => void;
}

// a document holds many comments, each of which may ask, so every question has an id of its own
let lastId = 0;

/** @param root  an empty element; its attributes and children are this component's */
export function mountConfirmDialog(root: HTMLElement, initial: ConfirmDialogProps) {
  let props = initial;
  const messageId = `confirm-dialog-message-${++lastId}`;

  root.className = 'confirm-dialog';
  root.setAttribute('role', 'alertdialog');
  root.setAttribute('aria-labelledby', messageId);

  const message = element('span', { class: 'confirm-dialog-message', id: messageId });
  const confirm = buttonElement({ kind: 'primary', mix: 'confirm-dialog-button' });
  confirm.textContent = intl.formatMessage(messages.confirm);
  confirm.addEventListener('click', () => props.onConfirm());
  const cancel = buttonElement({ kind: 'secondary', mix: 'confirm-dialog-button' });
  cancel.textContent = intl.formatMessage(messages.cancel);
  cancel.addEventListener('click', () => props.onCancel());
  root.append(message, element('div', { class: 'confirm-dialog-buttons' }, [confirm, cancel]));

  function onKeyDown(evt: KeyboardEvent) {
    if (evt.key === 'Escape') {
      evt.stopPropagation();
      props.onCancel();
    }
  }
  root.addEventListener('keydown', onKeyDown);

  function update(next: ConfirmDialogProps) {
    props = next;
    message.textContent = props.message;
  }
  update(props);

  return {
    update,
    /** moves the keyboard to Cancel, the answer that changes nothing */
    focus() {
      cancel.focus();
    },
    destroy() {
      root.removeEventListener('keydown', onKeyDown);
    },
  };
}

const messages = defineMessages({
  confirm: { id: 'confirmDialog.confirm', defaultMessage: 'Confirm' },
  cancel: { id: 'comment.cancel', defaultMessage: 'Cancel' },
});
