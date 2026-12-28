// The actions under a comment (reply, edit with its countdown, hide, copy, pin, block, delete), in
// plain TypeScript. mountActions fills an element the caller owns, decides which actions the reader
// has and runs them; update() redraws it in place and destroy() stops its timers. The forms and the
// question asked before an action are the comment's own.

import { copy as copyText } from '../../common/copy.ts';
import { element, isUnavailable, placeChildren, setUnavailable } from '../../common/dom.ts';
import { defineMessages, intl } from '../../common/intl.ts';
import { StaticStore } from '../../common/static-store.ts';
import { type BlockTTL, CommentMode } from '../../common/types.ts';
import * as comments from '../../state/comments.ts';
import * as users from '../../state/user.ts';
import { buttonElement } from '../auth/components/button-element.ts';
import { getPersistedComment } from '../comment-form/comment-form.persist.ts';
import { countdown } from '../countdown.ts';
import { selectElement } from '../select/select-element.ts';
import type { CommentProps } from './comment-element.ts';
import { localDatetime } from './comment-header.ts';
import { getBlockingDurations } from './getBlockingDurations.ts';

// how long Copy shows that the text was copied, and how long a pick of a blocking period waits
// for the select to settle before it asks
const COPIED_MS = 3000;
const BLOCK_WAIT_MS = 100;

interface ActionsProps extends CommentProps {
  /** when the reader's edits stop being taken, in milliseconds: Infinity for never, undefined when they are not taken now */
  editDeadline: number | undefined;
  /** the comment waits for approval, and the reader may not see it yet: the server takes no reply to it from them */
  masked: boolean;
}

interface ActionsHandlers {
  /** opens the reply or the edit form, or closes the one that is open */
  onReply: () => void;
  onEdit: () => void;
  /** runs the action once the reader agrees to the question */
  ask: (question: string, action: () => unknown) => void;
  /** the comment's text as it is on the page */
  shownText: () => string;
}

/** @param root  an empty element; its attributes and children are this component's */
export function mountActions(root: HTMLElement, initial: ActionsProps, handlers: ActionsHandlers) {
  let props = initial;
  let destroyed = false;
  let copied = false;
  let copiedTimer: ReturnType<typeof setTimeout> | undefined;
  let blockTimer: ReturnType<typeof setTimeout> | undefined;

  const say = (name: keyof typeof messages, values: Record<string, string> = {}) =>
    intl.formatMessage(messages[name], values) as string;

  root.className = 'comment-actions';
  root.setAttribute('data-nosnippet', 'true');

  /** @param label  the text, when it does not change */
  const link = (label?: keyof typeof messages) => {
    const button = buttonElement({ kind: 'link', size: 'sm' });
    if (label) {
      button.textContent = say(label);
    }
    return button;
  };
  const reply = link();
  const edit = link();
  const timeLeft = countdown();
  const timer = element(
    'span',
    {
      role: 'timer',
      title: say('editCountdown'),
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
  const blockProps = () => ({
    items: blockItems,
    size: 'sm' as const,
    title: say('blockingPeriod'),
    onChange: (ttl: string) => blockUser(ttl as BlockTTL),
  });
  let block: ReturnType<typeof selectElement> | undefined;

  reply.addEventListener('click', handlers.onReply);
  edit.addEventListener('click', handlers.onEdit);
  hide.addEventListener('click', hideUser);
  copy.addEventListener('click', () => isUnavailable(copy) || copyComment());
  pin.addEventListener('click', togglePin);
  approve.addEventListener('click', toggleApprove);
  unblock.addEventListener('click', unblockUser);
  remove.addEventListener('click', deleteComment);

  render();

  function togglePin() {
    const { id, pin: pinned } = props.data;
    handlers.ask(say(pinned ? 'unpinComment' : 'pinComment'), () => comments.setPinState(id, !pinned));
  }

  function blockUser(ttl: BlockTTL) {
    // the select reports a pick at once, and the question waits for it to settle
    clearTimeout(blockTimer);
    blockTimer = setTimeout(() => {
      const { user: author } = props.data;
      const period = blockItems.find((el) => el.value === ttl);
      // the placeholder option has no duration
      if (!period) {
        return;
      }
      // only the first letter is lowered, so the label reads mid-sentence while languages that
      // capitalise nouns, such as German, keep them capitalised
      const duration = period.label.charAt(0).toLowerCase() + period.label.slice(1);
      // a permanent block deletes the author's comments on the site too, which the question says
      const question = ttl === 'permanently'
        ? say('blockUserPermanently', { userName: author.name })
        : say('blockUser', { userName: author.name, duration });
      handlers.ask(question, () => users.blockUser(author.id, ttl));
    }, BLOCK_WAIT_MS);
  }

  function unblockUser() {
    const { user: author } = props.data;
    handlers.ask(say('unblockUser', { userName: author.name }), () => users.unblockUser(author.id));
  }

  function deleteComment() {
    const { id } = props.data;
    handlers.ask(say('deleteMessage'), () => comments.removeComment(id));
  }

  function toggleApprove() {
    const { data } = props;
    comments.approveComment(data.id, data.text, Boolean(data.pendingApproval));
  }

  function hideUser() {
    const author = props.data.user;
    handlers.ask(say('hideUserComments', { userName: author.name }), () => users.hideUser(author));
  }

  async function copyComment() {
    const { user: author, time } = props.data;
    try {
      await copyText(`${author.name} ${localDatetime(new Date(time))}\n${handlers.shownText()}`);
    } catch (e) {
      console.error('Remark42: failed to copy the comment', e);
      return;
    }
    if (destroyed) {
      return;
    }
    copied = true;
    render();
    clearTimeout(copiedTimer);
    copiedTimer = setTimeout(() => {
      copied = false;
      render();
    }, COPIED_MS);
  }

  function render() {
    const { data, user, editMode, isUserBanned, editDeadline } = props;
    const admin = Boolean(user?.admin);
    const own = user !== null && data.user.id === user.id;
    const readOnly = Boolean(props.post_info?.read_only);
    const editing = editMode === CommentMode.Edit;
    // the server takes no edit of a deleted comment nor from a blocked commenter, and a commenter's neither
    // on a read-only post nor under a reply; an admin edits an answered comment where the site lets admins
    // edit. An editor already open keeps its Cancel
    const editable = editDeadline !== undefined && (editing || (!data.delete && !isUserBanned &&
      (props.repliesCount === 0 || (admin && StaticStore.config.admin_edit)) &&
      (!readOnly || admin)));
    // a read-only post still lets commenters delete what they may no longer edit. The button outlives
    // the comment, so the keyboard focus stays on it
    const deletable = admin || (own && editDeadline !== undefined && props.repliesCount === 0);
    const counting = editable && Number.isFinite(editDeadline);

    reply.textContent = say(editMode === CommentMode.Reply ? 'cancel' : 'reply');
    edit.textContent = say(editing ? 'cancel' : 'edit');
    copy.textContent = say(copied ? 'copied' : 'copy');
    // Copied keeps the focus the reader pressed Copy with
    setUnavailable(copy, copied);
    pin.textContent = say(data.pin ? 'unpin' : 'pin');
    approve.textContent = say(data.pendingApproval ? 'approve' : 'disapprove');
    // a new select each time it comes back, so after a block and an unblock it offers the periods
    // afresh and picking the same one again blocks again
    if (admin && !isUserBanned) {
      if (block?.root.parentNode === additional) {
        block.update(blockProps());
      } else {
        block = selectElement(blockProps());
      }
    }

    const top: Node[] = [];
    // the server refuses a reply to a masked comment, but the form is the only way to a reply left unsent
    if (!readOnly && (!props.masked || editMode === CommentMode.Reply || getPersistedComment(data.id))) {
      top.push(reply);
    }
    if (editable) {
      top.push(edit);
      if (counting) {
        top.push(timer);
      }
    }

    const more: Node[] = [];
    if (!own) {
      more.push(hide);
    }
    if (admin) {
      more.push(copy, pin);
      // with premoderation every comment can be approved or held again; without it only one that was
      // held before premoderation was turned off
      if (!data.delete && (StaticStore.config.premoderation || data.pendingApproval)) {
        more.push(approve);
      }
      more.push(isUserBanned || !block ? unblock : block.root);
    }
    if (deletable) {
      more.push(remove);
    }

    placeChildren(additional, more);
    // an empty block would still draw its bullet after Reply
    if (more.length > 0) {
      top.push(additional);
    }
    placeChildren(root, top);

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
      destroyed = true;
      timeLeft.stop();
      clearTimeout(copiedTimer);
      clearTimeout(blockTimer);
    },
  };
}

const messages = defineMessages({
  deleteMessage: { id: 'comment.delete-message', defaultMessage: 'Do you really want to delete this comment?' },
  hideUserComments: {
    id: 'comment.hide-user-comment',
    defaultMessage: 'Do you want to hide all comments by {userName}?',
  },
  pinComment: { id: 'comment.pin-comment', defaultMessage: 'Do you want to pin this comment?' },
  unpinComment: { id: 'comment.unpin-comment', defaultMessage: 'Do you want to unpin this comment?' },
  blockUser: { id: 'comment.block-user', defaultMessage: 'Do you want to block {userName} {duration}?' },
  // the settings list asks the same, in the same words
  blockUserPermanently: {
    id: 'settings.block-user-permanently',
    defaultMessage:
      'Do you want to block {userName} permanently? A permanent block deletes all of their comments on this site.',
  },
  unblockUser: { id: 'comment.unblock-user', defaultMessage: 'Do you want to unblock {userName}?' },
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
