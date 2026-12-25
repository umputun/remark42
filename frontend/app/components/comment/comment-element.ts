// A comment in plain TypeScript: its author, time, votes, text and actions, and the reply or edit
// form under it. mountComment fills an article the caller owns and keeps it current: update()
// changes the nodes in place, so an open form keeps its text, focus and caret while the comment
// redraws, and destroy() stops the comment's timers and its parts.

import { classes, element, placeChildren, setAttributes } from '../../common/dom.ts';
import { defineMessages, intl } from '../../common/intl.ts';
import { optionalPart } from '../../common/optional-part.ts';
import { COMMENT_NODE_CLASSNAME_PREFIX } from '../../common/constants.config.ts';
import { StaticStore } from '../../common/static-store.ts';
import { inlineConfirm } from '../../common/settings.ts';
import { copy } from '../../common/copy.ts';
import { sizeImages } from '../../common/sized-images.ts';
import {
  type BlockTTL,
  type Comment as CommentData,
  CommentMode,
  type PostInfo,
  type User,
} from '../../common/types.ts';
import * as comments from '../../state/comments.ts';
import { setCollapse } from '../../state/thread.ts';
import * as users from '../../state/user.ts';
import { isUserAnonymous } from '../../utils/isUserAnonymous.ts';
import { type CommentFormProps, mountCommentForm } from '../comment-form/comment-form-element.ts';
import { getBlockingDurations } from './getBlockingDurations.ts';
import { commentAddress, commentHeader, localDatetime } from './comment-header.ts';
import { deadlineTimer, editDeadlineFor } from './edit-deadline.ts';
import { returnFocus } from './return-focus.ts';
import { isSchemaItem, SCHEMA_COMMENT } from './schema-item.ts';
import { type ActionsProps, mountActions } from './actions.ts';
import { mountConfirmDialog } from '../confirm-dialog/confirm-dialog.ts';
import { mountSubscriptionOffer } from '../subscription-offer/subscription-offer.ts';
import { closeSubscriptionOffer, declineSubscriptionOffer } from '../../state/subscription-offer.ts';

// how long Copy shows that the text was copied, and how long a pick of a blocking period waits
// for the select to settle before it asks
const COPIED_MS = 3000;
const BLOCK_WAIT_MS = 100;

export interface CommentProps {
  data: CommentData;
  /** the reader */
  user: User | null;
  repliesCount?: number;
  post_info?: PostInfo;
  /** the author is blocked */
  isUserBanned?: boolean;
  /** whether the reply or the edit form is open */
  editMode?: CommentMode;
  /** the thread, the pinned block, or a profile */
  view: 'main' | 'pinned' | 'user';
  /** a copy shown outside the thread, with no id of its own */
  disabled?: boolean;
  collapsed?: boolean;
  /** the replies the folded thread hides, at every depth */
  collapsedReplies?: number;
  /** posted since the reader last read the thread on this device */
  isNew?: boolean;
  /** the comment holds the offer of a subscription to replies, made after the reader posted it */
  subscriptionOffer?: boolean;
  level?: number;
  mix?: string;
  /** the ids of the direct replies drawn on the page, separated by spaces, which its schema.org item lists as its comments */
  replyIds?: string;
}

/** @param root  an empty article; its attributes and children are this component's */
export function mountComment(root: HTMLElement, initial: CommentProps) {
  let props = initial;
  let destroyed = false;
  let rendering = false;
  let again = false;

  // the comment's own state, kept across redraws
  let isCopied = false;
  // the reader is taken from the props the deadline is computed for: a comment stays mounted while
  // the reader signs in or out, and that is exactly when the two differ
  let editDeadline = editDeadlineFor(props.data, props.user);
  // clears the deadline when it passes, whether or not the countdown next to Edit is shown
  const deadline = deadlineTimer(() => {
    editDeadline = undefined;
    render();
  });
  /** the class last written on the article, which a redraw writes again only when it changes */
  let drawnClass: string | undefined;

  let copiedTimer: ReturnType<typeof setTimeout> | undefined;
  let blockTimer: ReturnType<typeof setTimeout> | undefined;

  const say = (name: keyof typeof messages, values: Record<string, string> = {}) =>
    intl.formatMessage(messages[name], values) as string;

  const titleLink = element('a', { class: 'comment-title-link' });
  const title = element('div', { class: 'comment-title' }, [titleLink]);

  const header = commentHeader(props, toggleVerify);

  const hiddenNote = element('div', { class: 'comment-hidden-note', 'data-nosnippet': 'true' }, [say('hiddenComment')]);

  // what a folded comment shows in place of its text, so that it does not read as an empty comment.
  // It opens the thread for the pointer, as the line beside the thread does; the keyboard and a
  // screen reader have the thread's own button, which says whether it is folded
  const collapsedNote = element('div', {
    class: 'comment-collapsed-note',
    'aria-hidden': 'true',
    'data-nosnippet': 'true',
  });
  collapsedNote.addEventListener('click', () => setCollapse(props.data.id, false));

  const body = element('div', { class: 'comment-body' });
  const text = element('div', { class: 'comment-text raw-content', dir: 'auto' });
  let textHtml: string | undefined;

  const actions = optionalPart(
    (node) => mountActions(node, actionsProps()),
    (part) => part.update(actionsProps()),
  );
  /** the question asked inline, with the action it guards and the control the reader asked it from */
  let confirmation: { message: string; action: () => unknown; opener: HTMLElement | null } | undefined;
  const dialog = optionalPart(
    (node) => mountConfirmDialog(node, dialogProps()),
    (part) => part.update(dialogProps()),
  );
  const offer = optionalPart(
    (node) => mountSubscriptionOffer(node, offerProps(), { onClose: closeOffer, onDecline: declineOffer }),
    (part) => part.update(offerProps()),
  );
  /** the form that is open under the comment, and how the reader opened it */
  let opened:
    | {
      mode: CommentMode;
      /** the control the form was opened with */
      opener: HTMLElement | null;
      /** whether the form takes the focus as it mounts: opened by the reader, not drawn again with the comment */
      focusField: boolean;
    }
    | undefined;
  const form = optionalPart(
    (node) => mountCommentForm(node, formProps(), formHandlers()),
    (part) => part.update(formProps()),
  );
  /**
   * whether the reader opened the form with Reply or Edit on this comment, so its field takes the focus. A comment
   * drawn again with its form open, after a change of sort or a fold above it, leaves the focus where it is
   */
  let formRequested = false;
  /** the opener of a form that closed with the focus in it, until the focus is given back */
  let formClosedFrom: HTMLElement | null | undefined;

  const isAdmin = () => Boolean(props.user?.admin);
  const isCurrentUser = () => props.user !== null && props.data.user.id === props.user.id;

  function setReplyEditState(state: CommentMode) {
    comments.setCommentMode({ id: props.data.id, state });
  }

  function toggleReplying() {
    formRequested = props.editMode !== CommentMode.Reply;
    setReplyEditState(props.editMode === CommentMode.Reply ? CommentMode.None : CommentMode.Reply);
  }

  function toggleEditing() {
    const focused = actions.root()?.contains(root.ownerDocument.activeElement);
    formRequested = props.editMode !== CommentMode.Edit;
    setReplyEditState(props.editMode === CommentMode.Edit ? CommentMode.None : CommentMode.Edit);
    // Cancel goes with the form when the comment can't be edited any more
    if (focused) {
      restoreFocus(null);
    }
  }

  /**
   * runs the action once the reader agrees to the question: in a dialog under the actions when the site sets
   * inline_confirm, since iOS Safari blocks window.confirm inside an iframe, and with window.confirm otherwise
   */
  function confirmThen(message: string, action: () => unknown) {
    if (!inlineConfirm) {
      if (window.confirm(message)) {
        action();
      }
      return;
    }
    // Safari does not focus a button on a click, so a control outside this comment is no opener
    const active = root.ownerDocument.activeElement;
    const opener = active instanceof HTMLElement && root.contains(active) && !dialog.root()?.contains(active)
      ? active
      : confirmation?.opener ?? null;
    confirmation = { message, action, opener };
    render();
    // a question that replaces a pending one takes the keyboard again
    dialog.part()?.focus();
  }

  function answerConfirmation(agreed: boolean) {
    const asked = confirmation;
    if (!asked) {
      return;
    }
    // the dialog goes before the action runs, as hiding a user takes this comment off the page
    confirmation = undefined;
    render();
    restoreFocus(asked.opener);
    if (agreed) {
      // the action can take the opener away when it lands, as a delete or a hide does
      void Promise.resolve(asked.action()).finally(() => restoreFocus(asked.opener));
    }
  }

  function restoreFocus(opener: HTMLElement | null) {
    if (!destroyed) {
      returnFocus(root, opener, actions.root());
    }
  }

  function togglePin() {
    const value = !props.data.pin;
    confirmThen(say(value ? 'pinComment' : 'unpinComment'), () => comments.setPinState(props.data.id, value));
  }

  function toggleVerify() {
    const value = !props.data.user.verified;
    const { id, name } = props.data.user;
    confirmThen(
      say(value ? 'verifyUser' : 'unverifyUser', { userName: name }),
      () => users.setVerifiedStatus(id, value),
    );
  }

  function blockUser(ttl: BlockTTL) {
    // the select reports a pick at once, and the question waits for it to settle
    clearTimeout(blockTimer);
    blockTimer = setTimeout(() => {
      const { user: author } = props.data;
      const blockDuration = getBlockingDurations().find((el) => el.value === ttl);
      // the placeholder option has no duration
      if (!blockDuration) {
        return;
      }
      // only the first letter is lowered, so the label reads mid-sentence while languages that
      // capitalise nouns, such as German, keep them capitalised
      const duration = blockDuration.label;
      // a permanent block deletes the author's comments on the site too, which the question says
      const question = ttl === 'permanently'
        ? say('blockUserPermanently', { userName: author.name })
        : say('blockUser', {
          userName: author.name,
          duration: duration.charAt(0).toLowerCase() + duration.slice(1),
        });
      confirmThen(question, () => users.blockUser(author.id, author.name, ttl));
    }, BLOCK_WAIT_MS);
  }

  function unblockUser() {
    const { user: author } = props.data;
    confirmThen(say('unblockUser', { userName: author.name }), () => users.unblockUser(author.id));
  }

  function deleteComment() {
    confirmThen(say('deleteMessage'), () => {
      setReplyEditState(CommentMode.None);
      return comments.removeComment(props.data.id);
    });
  }

  function toggleApprove() {
    const { data } = props;
    comments.approveComment(data.id, data.text, Boolean(data.pendingApproval));
  }

  function hideUser() {
    const author = props.data.user;
    confirmThen(say('hideUserComments', { userName: author.name }), () => users.hideUser(author));
  }

  async function copyComment() {
    const { name } = props.data.user;
    const when = localDatetime(new Date(props.data.time));
    // the text as shown, which a collapsed comment does not show
    const content = text.isConnected ? (text.textContent ?? '') : '';
    try {
      await copy(`${name} ${when}\n${content}`);
    } catch (e) {
      console.log(e);
    }
    if (destroyed) {
      return;
    }
    isCopied = true;
    render();
    clearTimeout(copiedTimer);
    copiedTimer = setTimeout(() => {
      isCopied = false;
      render();
    }, COPIED_MS);
  }

  function formProps(): CommentFormProps {
    const o = props.data;
    return opened?.mode === CommentMode.Reply
      ? {
        id: o.id,
        user: props.user,
        mode: 'reply',
        mix: 'comment-input',
        autofocus: Boolean(opened?.focusField),
      }
      : {
        id: o.id,
        user: props.user,
        value: o.orig,
        mode: 'edit',
        isReply: Boolean(o.pid),
        mix: 'comment-input',
        errorMessage: editDeadline === undefined ? say('expiredTime') : undefined,
        autofocus: Boolean(opened?.focusField),
      };
  }

  /** What the form does with its text: a reply is added under the comment, an edit replaces its text. */
  function formHandlers() {
    return opened?.mode === CommentMode.Reply
      ? {
        onSubmit: async (value: string, pageTitle: string) => {
          const added = await comments.addComment(value, pageTitle, props.data.id);
          setReplyEditState(CommentMode.None);
          return added;
        },
        onCancel: toggleReplying,
      }
      : {
        onSubmit: async (value: string) => {
          const saved = await comments.updateComment(props.data.id, value);
          setReplyEditState(CommentMode.None);
          return saved;
        },
        onCancel: toggleEditing,
      };
  }

  /** the element of the form under the comment, or null, as the mode and view ask */
  function formElement() {
    const mode = props.view === 'main' ? props.editMode ?? CommentMode.None : CommentMode.None;
    const active = root.ownerDocument.activeElement;
    if (opened && opened.mode !== mode) {
      // a form that goes while it holds the focus, sent, cancelled or closed with Escape, gives it back
      // to the control it was opened with once it is off the page
      if (form.root()?.contains(active)) {
        formClosedFrom = opened.opener;
      }
      form.destroy();
      opened = undefined;
    }
    if (mode !== CommentMode.None && !opened) {
      // Reply or Edit has the focus as the form opens, save in Safari, which focuses no button on a click
      const opener = active instanceof HTMLElement && actions.root()?.contains(active) ? active : null;
      opened = { mode, opener, focusField: formRequested };
      formRequested = false;
    }
    return form.element(opened !== undefined);
  }

  const offerProps = () => ({ id: props.data.id, user: props.user });

  // the box leaves with the control the keyboard was on, which then goes to the comment's actions
  function closeOffer(keyboard: boolean) {
    closeSubscriptionOffer();
    if (keyboard) {
      restoreFocus(null);
    }
  }

  function declineOffer(keyboard: boolean) {
    declineSubscriptionOffer();
    if (keyboard) {
      restoreFocus(null);
    }
  }

  function actionsProps(): ActionsProps {
    const admin = isAdmin();
    const editing = props.editMode === CommentMode.Edit;
    return {
      admin,
      pinned: props.data.pin,
      copied: isCopied,
      pendingApproval: props.data.pendingApproval,
      premoderation: StaticStore.config.premoderation,
      deleted: props.data.delete,
      editing,
      replying: props.editMode === CommentMode.Reply,
      // the server takes no edit of a deleted comment, and a commenter's neither on a read-only post nor
      // under a reply. An editor already open keeps its Cancel
      editable: editDeadline !== undefined && (editing || (!props.data.delete &&
        (props.repliesCount === 0 || (admin && Boolean(StaticStore.config.admin_edit))) &&
        (!props.post_info?.read_only || admin))),
      // a read-only post still lets commenters delete what they may no longer edit. The button outlives the
      // comment, so the keyboard focus stays on it
      deletable: editDeadline !== undefined && props.repliesCount === 0,
      editDeadline,
      readOnly: props.post_info?.read_only,
      onToggleReplying: toggleReplying,
      onDisableEditing: () => {
        editDeadline = undefined;
        render();
      },
      currentUser: isCurrentUser(),
      bannedUser: props.isUserBanned,
      onCopy: () => copyComment(),
      onTogglePin: togglePin,
      onToggleEditing: toggleEditing,
      onDelete: deleteComment,
      onHideUser: hideUser,
      onBlockUser: blockUser,
      onUnblockUser: unblockUser,
      onToggleApprove: toggleApprove,
    };
  }

  const dialogProps = () => ({
    message: confirmation?.message ?? '',
    onConfirm: () => answerConfirmation(true),
    onCancel: () => answerConfirmation(false),
  });

  function render() {
    if (destroyed) {
      return;
    }
    // a part may call back while it is being drawn, as the countdown does when it runs out: the
    // comment then draws once more after this pass instead of inside it
    if (rendering) {
      again = true;
      return;
    }
    rendering = true;
    try {
      do {
        again = false;
        draw();
      } while (again && !destroyed);
    } finally {
      rendering = false;
    }
  }

  function rootClass() {
    const o = props.data;
    if (o.hidden) {
      return classes('comment', props.collapsed && 'comment_collapsed');
    }
    const inThread = props.view === 'main';
    // TODO: we also have critical_score, so we need to collapse comments with it in future
    const isUseless = Boolean(props.isUserBanned) ||
      Boolean(o.delete) ||
      (o.score < StaticStore.config.low_score && !o.pin && !props.disabled);
    return classes(
      'comment',
      props.view === 'user' ? 'comment_view-user' : o.user.admin && 'comment_view-admin',
      isUserAnonymous(o.user) && 'comment_anonymous',
      isUseless && 'comment_useless',
      inThread && props.isNew && 'comment_new',
      inThread && props.editMode === CommentMode.Reply && 'comment_replying',
      inThread && props.editMode === CommentMode.Edit && 'comment_editing',
      props.collapsed && 'comment_collapsed',
      props.mix,
    );
  }

  function draw() {
    const o = props.data;

    deadline.watch(editDeadline);
    // only when it differs: the thread adds a class of its own to highlight the
    // comment a link points at, and a redraw must leave it on
    const nextClass = rootClass();
    if (nextClass !== drawnClass) {
      root.className = nextClass;
      drawnClass = nextClass;
    }
    setAttributes(root, { id: props.disabled ? null : `${COMMENT_NODE_CLASSNAME_PREFIX}${o.id}` });

    // the comment of an author the reader hid is one line that keeps its place and its id, so
    // the replies under it still have a parent to point at. Nothing of the comment itself is on
    // the page: no name, no picture, no text and no actions
    if (o.hidden) {
      destroyParts();
      placeChildren(root, [hiddenNote]);
      describe(false);
      return;
    }

    // a comment held before premoderation was turned off stays held, so this does not depend on the config
    const held = Boolean(o.pendingApproval) && !o.delete;
    // the author and the admins read a held comment. A profile does not know its reader, and the server leaves
    // the held comments out of it for everyone else
    const readable = isAdmin() || isCurrentUser() || props.view === 'user';
    // the copies in the pinned block and in a profile are not described: the thread holds the
    // comment itself
    const described = props.view === 'main' && !props.disabled && isSchemaItem(o);

    const top: Node[] = [];
    if (props.view === 'user' && o.title) {
      titleLink.href = commentAddress(o, o.id);
      titleLink.textContent = o.title;
      top.push(title);
    }
    header.update(props, { held: held && readable, described });
    drawBody(held && !readable);
    top.push(header.root, body);
    const formRoot = formElement();
    if (formRoot) {
      top.push(formRoot);
    }

    placeChildren(root, top);
    // drawn once its element is on the page: the form sizes its field to the text when it mounts, and a detached
    // field has no height to measure
    form.draw();
    describe(described);
    if (formClosedFrom !== undefined) {
      const opener = formClosedFrom;
      formClosedFrom = undefined;
      restoreFocus(opener);
    }
  }

  /**
   * the text, or what stands in for it, with the actions, a question and the offer under it
   *
   * @param masked  the comment waits for approval, and the reader may not see it yet
   */
  function drawBody(masked: boolean) {
    const o = props.data;
    const parts: Node[] = [];
    if (!props.collapsed || props.view === 'pinned') {
      const html = o.delete ? say('deletedComment') : masked ? say('pendingApprovalText') : o.text;
      // only when it differs: setting it again would replace the nodes, and reload the images
      if (html !== textHtml) {
        text.innerHTML = html;
        sizeImages(text);
        textHtml = html;
      }
      // a deleted comment, and one a reader may not see yet, shows the widget's own sentence in place of its text
      setAttributes(text, { 'data-nosnippet': o.delete || masked ? 'true' : null });
      parts.push(text);
    } else if (props.view === 'main') {
      const replies = props.collapsedReplies ?? 0;
      collapsedNote.textContent = replies > 0
        ? say('collapsedThread', { count: String(replies) })
        : say('collapsedComment');
      parts.push(collapsedNote);
    }
    const inThread = props.view === 'main';
    const under = [
      // only a comment in the thread can be replied to, edited or moderated: a pinned copy and a
      // comment in a reader's profile draw no actions row
      actions.place(inThread && !(props.collapsed && o.delete)),
      // a question is asked under the actions, or in place of them where the comment shows none, as a pinned copy
      // does, whose verification badge still asks
      dialog.place(confirmation !== undefined),
      // the offer of a subscription stands under the comment the reader has just posted
      offer.place(inThread && Boolean(props.subscriptionOffer) && !props.collapsed && !o.delete),
    ];
    placeChildren(body, [...parts, ...under.filter((node) => node !== null)]);
  }

  /**
   * Describes the comment with schema.org microdata, or takes the description off: a Comment with
   * its author, the time it was written, its address and its text, the first three in its header. It
   * is a comment of the item that names it by id: a reply stands beside the comment it answers, not
   * inside it, so the comment answered names its replies, and the page's item names the rest, as
   * pageComments tells
   */
  function describe(item: boolean) {
    const replies = item && props.replyIds
      ? props.replyIds.split(' ').map((reply) => `${COMMENT_NODE_CLASSNAME_PREFIX}${reply}`).join(' ')
      : null;
    setAttributes(root, {
      itemscope: item,
      itemtype: item && SCHEMA_COMMENT,
      itemprop: item && 'comment',
      itemref: replies,
    });
    setAttributes(text, { itemprop: item && 'text' });
  }

  function destroyParts() {
    header.destroy();
    actions.destroy();
    // a question pending on a comment that goes away, as one of a hidden author does, is dropped with it
    confirmation = undefined;
    dialog.destroy();
    form.destroy();
    opened = undefined;
    offer.destroy();
  }

  render();

  return {
    update(next: CommentProps) {
      props = next;
      editDeadline = editDeadlineFor(props.data, props.user);
      render();
    },
    destroy() {
      destroyed = true;
      deadline.stop();
      clearTimeout(copiedTimer);
      clearTimeout(blockTimer);
      destroyParts();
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
  verifyUser: { id: 'comment.verify-user', defaultMessage: 'Do you want to verify {userName}?' },
  unverifyUser: { id: 'comment.unverify-user', defaultMessage: 'Do you want to unverify {userName}?' },
  blockUser: { id: 'comment.block-user', defaultMessage: 'Do you want to block {userName} {duration}?' },
  // the settings list asks the same, in the same words
  blockUserPermanently: {
    id: 'settings.block-user-permanently',
    defaultMessage:
      'Do you want to block {userName} permanently? A permanent block deletes all of their comments on this site.',
  },
  unblockUser: { id: 'comment.unblock-user', defaultMessage: 'Do you want to unblock {userName}?' },
  deletedComment: { id: 'comment.deleted-comment', defaultMessage: 'This comment was deleted' },
  hiddenComment: { id: 'comment.hidden-comment', defaultMessage: 'Comment by a user you have hidden' },
  collapsedComment: { id: 'comment.collapsed', defaultMessage: 'Collapsed. Show the comment' },
  collapsedThread: {
    id: 'comment.collapsed-thread',
    defaultMessage: 'Collapsed. Show the comment and its replies ({count})',
  },
  expiredTime: { id: 'comment.expired-time', defaultMessage: 'Editing time has expired.' },
  pendingApprovalText: { id: 'comment.pending-approval-text', defaultMessage: 'This comment is pending approval' },
});
