// A comment in plain TypeScript: its author, time, votes, text and actions, and the reply or edit
// form under it. mountComment fills an article the caller owns and keeps it current: update()
// changes the nodes in place, so an open form keeps its text, focus and caret while the comment
// redraws, and destroy() stops the comment's timers and its parts.

import { classes, element, placeChildren, setAttributes } from '../../common/dom.ts';
import { defineMessages, intl } from '../../common/intl.ts';
import { optionalPart } from '../../common/optional-part.ts';
import { COMMENT_NODE_CLASSNAME_PREFIX } from '../../common/constants.config.ts';
import { StaticStore } from '../../common/static-store.ts';
import { deadlineTimer } from '../../common/deadline-timer.ts';
import { sizeImages } from '../../common/sized-images.ts';
import { type Comment as CommentData, CommentMode, type PostInfo, type User } from '../../common/types.ts';
import * as comments from '../../state/comments.ts';
import { state } from '../../state/state.ts';
import { setCollapse } from '../../state/thread.ts';
import { editOpened } from '../../state/open-edit.ts';
import * as users from '../../state/user.ts';
import { isUserAnonymous } from '../../utils/isUserAnonymous.ts';
import { type CommentFormProps, mountCommentForm } from '../comment-form/comment-form-element.ts';
import { commentAddress, commentHeader } from './comment-header.ts';
import { editDeadlineFor } from './edit-deadline.ts';
import { returnFocus } from './return-focus.ts';
import { isSchemaItem, SCHEMA_COMMENT } from './schema-item.ts';
import { mountActions } from './actions.ts';
import { questions } from '../confirm-dialog/questions.ts';
import { mountSubscriptionOffer } from '../subscription-offer/subscription-offer.ts';
import { closeSubscriptionOffer, declineSubscriptionOffer } from '../../state/subscription-offer.ts';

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
  /** the comment waits for approval, and the reader may not see it yet */
  let masked = false;

  // the reader is taken from the props the deadline is computed for: a comment stays mounted while
  // the reader signs in or out, and that is exactly when the two differ
  let editDeadline = editDeadlineFor(props.data, props.user);
  const deadline = deadlineTimer(() => {
    editDeadline = undefined;
    render();
  });
  /** the class last written on the article, which a redraw writes again only when it changes */
  let drawnClass: string | undefined;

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

  const question = questions(root, render, restoreFocus);
  const actions = optionalPart(
    (node) =>
      mountActions(node, actionsProps(), {
        onReply: toggleReplying,
        onEdit: toggleEditing,
        ask: question.ask,
        // a collapsed comment does not show its text
        shownText: () => text.isConnected ? (text.textContent ?? '') : '',
      }),
    (part) => part.update(actionsProps()),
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
    (node) => {
      const part = mountCommentForm(node, formProps(), formHandlers());
      const editGone = opened?.mode === CommentMode.Edit ? editOpened(props.data.id) : undefined;
      return {
        update: part.update,
        destroy() {
          part.destroy();
          editGone?.();
        },
      };
    },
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

  function setReplyEditState(mode: CommentMode) {
    comments.setCommentMode({ id: props.data.id, state: mode });
  }

  function toggleForm(mode: CommentMode) {
    const focused = actions.root()?.contains(root.ownerDocument.activeElement);
    formRequested = props.editMode !== mode;
    setReplyEditState(props.editMode === mode ? CommentMode.None : mode);
    // Cancel goes with the form when the comment can't be edited or answered any more
    if (focused) {
      restoreFocus(null);
    }
  }

  function toggleReplying() {
    toggleForm(CommentMode.Reply);
  }

  function toggleEditing() {
    toggleForm(CommentMode.Edit);
  }

  function restoreFocus(opener: HTMLElement | null) {
    if (!destroyed) {
      returnFocus(root, opener, actions.root());
    }
  }

  function toggleVerify() {
    const value = !props.data.user.verified;
    const { id, name } = props.data.user;
    question.ask(
      say(value ? 'verifyUser' : 'unverifyUser', { userName: name }),
      () => users.setVerifiedStatus(id, value),
    );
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
        errorMessage: props.user && editDeadline === undefined ? say('expiredTime') : undefined,
        autofocus: Boolean(opened?.focusField),
      };
  }

  /** What the form does with its text: a reply is added under the comment, an edit replaces its text. */
  function formHandlers() {
    return opened?.mode === CommentMode.Reply
      ? {
        onSubmit: async (value: string, pageTitle: string) => {
          const form = state.comments.activeComment;
          const added = await comments.addComment(value, pageTitle, props.data.id);
          comments.closeSentForm(form);
          return added;
        },
        onCancel: toggleReplying,
      }
      : {
        onSubmit: async (value: string) => {
          const form = opened;
          const saved = await comments.updateComment(props.data.id, value);
          // an editor opened again meanwhile, or drawn again after a fold or a change of sort, can hold another text
          if (opened === form) {
            setReplyEditState(CommentMode.None);
          }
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

  const actionsProps = () => ({ ...props, editDeadline, masked });

  function render() {
    if (!destroyed) {
      draw();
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
    // the author and the admins read a held comment, which stays held once it is deleted. A profile does not know
    // its reader, and the server leaves the held comments out of it for everyone else
    masked = Boolean(o.pendingApproval) && !isAdmin() && !isCurrentUser() && props.view !== 'user';
    // the copies in the pinned block and in a profile are not described: the thread holds the
    // comment itself
    const described = props.view === 'main' && !props.disabled && isSchemaItem(o);

    const top: Node[] = [];
    if (props.view === 'user' && o.title) {
      titleLink.href = commentAddress(o, o.id);
      titleLink.textContent = o.title;
      top.push(title);
    }
    header.update(props, { held: held && !masked, masked, described });
    drawBody();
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
   */
  function drawBody() {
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
      question.place(),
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
    question.drop();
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
      destroyParts();
    },
  };
}

const messages = defineMessages({
  verifyUser: { id: 'comment.verify-user', defaultMessage: 'Do you want to verify {userName}?' },
  unverifyUser: { id: 'comment.unverify-user', defaultMessage: 'Do you want to unverify {userName}?' },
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
