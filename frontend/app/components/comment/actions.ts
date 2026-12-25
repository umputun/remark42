// The actions under a comment (reply, edit with its countdown, hide, copy, pin, block, delete), in
// plain TypeScript. mountActions fills an element the caller owns; update() redraws it in place
// and destroy() stops the countdown. Each button calls the handler of the latest props, so a
// caller may pass new functions on every update.

import { element, isUnavailable, placeChildren, setUnavailable } from '../../common/dom.ts';
import { defineMessages, intl } from '../../common/intl.ts';
import { buttonElement } from '../auth/components/button-element.ts';
import { countdown } from '../countdown.ts';
import { selectElement } from '../select/select-element.ts';
import { getBlockingDurations } from './getBlockingDurations.ts';
import type { BlockTTL } from '../../common/types.ts';

export interface ActionsProps {
  admin: boolean | undefined;
  /** the comment is the reader's own */
  currentUser: boolean | undefined;
  pinned: boolean | undefined;
  copied: boolean | undefined;
  /** the comment waits for an admin to approve it */
  pendingApproval: boolean | undefined;
  /**
   * comments may be held for approval, so the approval action is offered on every comment; without it
   * only a comment held before premoderation was turned off offers it
   */
  premoderation?: boolean;
  /** the comment is deleted, so it can't be approved */
  deleted: boolean | undefined;
  /** its author is blocked */
  bannedUser: boolean | undefined;
  readOnly: boolean | undefined;
  editing: boolean | undefined;
  replying: boolean | undefined;
  editable: boolean;
  /** the server takes a delete of the comment from its author; an admin deletes any */
  deletable: boolean;
  /** when editing ends, in milliseconds; Infinity for never */
  editDeadline: number | undefined;
  onCopy: () => void;
  onToggleEditing: () => void;
  onDelete: () => void;
  onTogglePin: () => void;
  onToggleReplying: () => void;
  onHideUser: () => void;
  onBlockUser: (ttl: BlockTTL) => void;
  onUnblockUser: () => void;
  /** approves or rejects the comment */
  onToggleApprove: () => void;
  /** the edit deadline has passed */
  onDisableEditing: () => void;
}

/** @param root  an empty element; its attributes and children are this component's */
export function mountActions(root: HTMLElement, initial: ActionsProps) {
  let props = initial;

  root.className = 'comment-actions';
  root.setAttribute('data-nosnippet', 'true');

  /** @param label  the text, when it does not change */
  const link = (label?: keyof typeof messages) => {
    const button = buttonElement({ kind: 'link', size: 'sm' });
    if (label) {
      button.textContent = intl.formatMessage(messages[label]);
    }
    return button;
  };
  const reply = link();
  const edit = link();
  const timeLeft = countdown(() => props.onDisableEditing());
  const timer = element(
    'span',
    {
      role: 'timer',
      title: intl.formatMessage(messages.editCountdown),
      class: 'comment-actions-countdown',
    },
    [timeLeft.text],
  );

  const additional = element('div', {
    'data-testid': 'comment-actions-additional',
    class: 'comment-actions-additional',
  });
  const hide = link('hide');
  const copy = link();
  const pin = link();
  const approve = link();
  const unblock = link('unblock');
  const remove = link('delete');
  const blockItems = getBlockingDurations();
  const blockTitle = intl.formatMessage(messages.blockingPeriod);
  const blockProps = () => ({
    items: blockItems,
    size: 'sm' as const,
    title: blockTitle,
    onChange: (ttl: string) => props.onBlockUser(ttl as BlockTTL),
  });
  let block: ReturnType<typeof selectElement> | undefined;

  reply.addEventListener('click', () => props.onToggleReplying());
  edit.addEventListener('click', () => props.onToggleEditing());
  hide.addEventListener('click', () => props.onHideUser());
  copy.addEventListener('click', () => isUnavailable(copy) || props.onCopy());
  pin.addEventListener('click', () => props.onTogglePin());
  approve.addEventListener('click', () => props.onToggleApprove());
  unblock.addEventListener('click', () => props.onUnblockUser());
  remove.addEventListener('click', () => props.onDelete());

  render();

  function render() {
    const {
      admin,
      currentUser,
      pinned,
      copied,
      pendingApproval,
      premoderation,
      deleted,
      bannedUser,
      readOnly,
      editing,
      replying,
      editable,
      deletable,
      editDeadline,
    } = props;
    const say = (name: keyof typeof messages) => intl.formatMessage(messages[name]);

    reply.textContent = say(replying ? 'cancel' : 'reply');
    edit.textContent = say(editing ? 'cancel' : 'edit');
    copy.textContent = say(copied ? 'copied' : 'copy');
    // Copied keeps the focus the reader pressed Copy with
    setUnavailable(copy, Boolean(copied));
    pin.textContent = say(pinned ? 'unpin' : 'pin');
    approve.textContent = say(pendingApproval ? 'approve' : 'disapprove');
    // a new select each time it comes back, so after a block and an unblock it offers the periods
    // afresh and picking the same one again blocks again
    if (admin && !bannedUser) {
      if (block?.root.parentNode === additional) {
        block.update(blockProps());
      } else {
        block = selectElement(blockProps());
      }
    }

    const top: Node[] = [];
    if (!readOnly) {
      top.push(reply);
    }
    const counting = Boolean(editable && editDeadline && Number.isFinite(editDeadline));
    if (editable && editDeadline) {
      top.push(edit);
      if (counting) {
        top.push(timer);
      }
    }

    const more: Node[] = [];
    if (!currentUser) {
      more.push(hide);
    }
    if (admin) {
      more.push(copy, pin);
      if (!deleted && (premoderation || pendingApproval)) {
        more.push(approve);
      }
      more.push(bannedUser || !block ? unblock : block.root);
    }
    if ((currentUser && deletable) || admin) {
      more.push(remove);
    }

    placeChildren(additional, more);
    // an empty block would still draw its bullet after Reply
    if (more.length > 0) {
      top.push(additional);
    }
    placeChildren(root, top);

    // last, since reaching the deadline calls back into the caller
    if (counting) {
      timeLeft.countTo(editDeadline as number);
    } else {
      timeLeft.stop();
    }
  }

  return {
    update(next: ActionsProps) {
      props = next;
      render();
    },
    destroy() {
      timeLeft.stop();
    },
  };
}

const messages = defineMessages({
  unblock: { id: 'comment.unblock', defaultMessage: 'Unblock' },
  pin: { id: 'comment.pin', defaultMessage: 'Pin' },
  unpin: { id: 'comment.unpin', defaultMessage: 'Unpin' },
  hide: { id: 'comment.hide', defaultMessage: 'Hide user' },
  cancel: { id: 'comment.cancel', defaultMessage: 'Cancel' },
  edit: { id: 'comment.edit', defaultMessage: 'Edit' },
  reply: { id: 'comment.reply', defaultMessage: 'Reply' },
  delete: { id: 'comment.delete', defaultMessage: 'Delete' },
  editCountdown: { id: 'comment.edit-countdown', defaultMessage: 'Time left to edit' },
  copied: { id: 'comment.copied', defaultMessage: 'Copied!' },
  copy: { id: 'comment.copy', defaultMessage: 'Copy' },
  approve: { id: 'comment.approve', defaultMessage: 'Approve' },
  disapprove: { id: 'comment.disapprove', defaultMessage: 'Disapprove' },
  blockingPeriod: { id: 'comment.blocking-period', defaultMessage: 'Blocked for' },
});
