// A comment in plain TypeScript: its author, time, votes, text and actions, and the reply or edit
// form under it. mountComment fills an article the caller owns and keeps it current: update()
// changes the nodes in place, so an open form keeps its text, focus and caret while the comment
// redraws, and destroy() stops the comment's timers and its parts.

import { classes, element, placeChildren, SVG_NS, svgElement } from '../../common/dom.ts';
import { defineMessages, intl } from '../../common/intl.ts';
import { COMMENT_NODE_CLASSNAME_PREFIX } from '../../common/constants.config.ts';
import { webAssetUrl } from '../../common/web-asset.ts';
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
import { postMessageToParent } from '../../utils/post-message.ts';
import { rememberProfileOpener } from '../../utils/profile-opener.ts';
import { issueReaderToken } from '../../utils/reader.ts';
import { avatarElement } from '../avatar/avatar-element.ts';
import { verificationIcon } from '../icons.ts';
import { type CommentFormProps, mountCommentForm } from '../comment-form/comment-form-element.ts';
import { getBlockingDurations } from './getBlockingDurations.ts';
import { mountVotes } from './votes.ts';
import { isSchemaItem, SCHEMA_COMMENT, SCHEMA_PERSON } from './schema-item.ts';
import { type ActionsProps, mountActions } from './actions.ts';
import { mountConfirmDialog } from '../confirm-dialog/confirm-dialog.ts';
import { mountSubscriptionOffer } from '../subscription-offer/subscription-offer.ts';
import { closeSubscriptionOffer, declineSubscriptionOffer } from '../../state/subscription-offer.ts';

// the controls the keyboard can be returned to after an inline question
const FOCUSABLE =
  'button:not(:disabled), select:not(:disabled), a[href], textarea:not(:disabled), input:not(:disabled)';

// how long Copy shows that the text was copied, and how long a pick of a blocking period waits
// for the select to settle before it asks
const COPIED_MS = 3000;
const BLOCK_WAIT_MS = 100;
// a delay past 2^31-1 ms fires at once, so a longer edit window is waited out in steps
const LONGEST_TIMEOUT = 2 ** 31 - 1;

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
  /** the comment it replies to is a schema.org item, which lists this one among its comments */
  parentItem?: boolean;
}

/** sets an attribute, or removes it for null, touching the node only when it changes */
function setAttr(node: Element, name: string, value: string | null) {
  if (value === null) {
    node.removeAttribute(name);
  } else if (node.getAttribute(name) !== value) {
    node.setAttribute(name, value);
  }
}

/** @param root  an empty article; its attributes and children are this component's */
export function mountComment(root: HTMLElement, initial: CommentProps) {
  let props = initial;
  let destroyed = false;
  let rendering = false;
  let again = false;

  // the comment's own state, kept across redraws
  let isCopied = false;
  let editDeadline: number | undefined = deadlineFor(props);
  let watchedDeadline: number | undefined;
  /** the class last written on the article, which a redraw writes again only when it changes */
  let drawnClass: string | undefined;

  let deadlineTimer: ReturnType<typeof setTimeout> | undefined;
  let copiedTimer: ReturnType<typeof setTimeout> | undefined;
  let blockTimer: ReturnType<typeof setTimeout> | undefined;

  const say = (name: keyof typeof messages, values: Record<string, string> = {}) =>
    intl.formatMessage(messages[name], values) as string;

  const titleLink = element('a', { class: 'comment-title-link' });
  const title = element('div', { class: 'comment-title' }, [titleLink]);

  // the author, the time and the score, in the comment's header. data-nosnippet keeps them out of
  // search snippets, and search engines read it on a div, a span or a section only
  const info = element('div', { class: 'comment-info', 'data-nosnippet': 'true' });
  const header = element('header', {}, [info]);

  const avatarBox = element('div', { class: 'comment-avatar' });
  // made when it is first shown: a collapsed comment or one in a profile shows none
  let avatar: ReturnType<typeof avatarElement> | undefined;

  const user = element('div', { class: 'comment-user' });
  const username = element('button', { class: 'comment-username' });
  username.addEventListener('click', () => toggleUserInfoVisibility());

  const adminBadge = verificationIcon(12, { class: '', title: '' });
  const verificationButton = element(
    'button',
    { class: 'comment-verification-button', title: say('toggleVerification') },
    [adminBadge],
  );
  verificationButton.addEventListener('click', () => toggleVerify());
  const readerBadge = verificationIcon(12, {
    class: 'comment-verification-icon',
    title: say('verifiedUser'),
  });

  // its source is set when it is first shown: an image loads its source even while it is off the page
  const patreon = element('img', { width: 12, height: 12 });

  const timeText = element('time');
  const time = element('a', { href: '', class: 'comment-time' }, [timeText]);

  const parentLink = element('a', { class: 'comment-thread-starter', href: '', title: say('goToParent') }, [
    svgElement('svg', { width: '7', height: '11', xmlns: SVG_NS, viewBox: '0 0 7 11', 'aria-hidden': 'true' }, [
      svgElement('path', {
        fill: 'currentColor',
        d: 'M.815 5.905L2.915 4v7H4.08V4l2.105 1.905.815-.74-3.5-3.17L0 5.165l.815.74zM0 1.045h7V0H0v1.045z',
      }),
    ]),
  ]);
  parentLink.addEventListener('click', (evt) => scrollToParent(evt));

  const blocked = element('span', { class: 'comment-status' }, [say('blockedUser')]);
  const deleted = element('span', { class: 'comment-status' }, [say('deletedBadge')]);
  // a line of its own between the header's info and the text, so it stands in one place whatever the name's length
  const pending = element('span', { class: 'comment-warning', 'data-nosnippet': 'true' }, [say('pendingApproval')]);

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

  let votes: { root: HTMLDivElement; votes: ReturnType<typeof mountVotes> } | undefined;
  let actions: { root: HTMLDivElement; actions: ReturnType<typeof mountActions> } | undefined;
  /** the question asked inline, with the action it guards and the control the reader asked it from */
  let confirmation: { message: string; action: () => unknown; opener: HTMLElement | null } | undefined;
  let dialog: { root: HTMLDivElement; dialog: ReturnType<typeof mountConfirmDialog> } | undefined;
  let offer: { root: HTMLDivElement; offer: ReturnType<typeof mountSubscriptionOffer> } | undefined;
  let form:
    | {
      mode: CommentMode;
      root: HTMLDivElement;
      form?: ReturnType<typeof mountCommentForm>;
      /** the control the form was opened with */
      opener: HTMLElement | null;
      /** whether the form takes the focus as it mounts: opened by the reader, not drawn again with the comment */
      focusField: boolean;
    }
    | undefined;
  /**
   * whether the reader opened the form with Reply or Edit on this comment, so its field takes the focus. A comment
   * drawn again with its form open, after a change of sort or a fold above it, leaves the focus where it is
   */
  let formRequested = false;
  /** the opener of a form that closed with the focus in it, until the focus is given back */
  let formClosedFrom: HTMLElement | null | undefined;

  function deadlineFor(p: CommentProps) {
    // the reader is taken from the props the deadline is computed for: a comment stays mounted
    // while the reader signs in or out, and that is exactly when the two differ. Whoever does not
    // own the comment has no deadline
    const isOwn = p.user !== null && p.data.user.id === p.user?.id;
    if (!isOwn) {
      return undefined;
    }
    if (p.user?.admin && StaticStore.config.admin_edit) {
      return Infinity;
    }
    const editDuration = StaticStore.config.edit_duration;
    // the server allows no edit with a zero window, however the clock correction moves the deadline
    if (!(editDuration > 0)) {
      return undefined;
    }
    const timeDiff = StaticStore.serverClientTimeDiffMs || 0;
    const deadline = new Date(p.data.time).getTime() + timeDiff + editDuration * 1000;
    return deadline > Date.now() ? deadline : undefined;
  }

  const isAdmin = () => Boolean(props.user?.admin);
  const isGuest = () => props.user === null;
  const isAnonymous = () => isUserAnonymous(props.user);
  const isCurrentUser = () => !isGuest() && props.data.user.id === props.user?.id;

  function avatarProps() {
    const { user: author } = props.data;
    return { url: author.picture, size: 24, identicon: isUserAnonymous(author) };
  }

  function isVotesDisabled() {
    return Boolean(
      props.view !== 'main' ||
        props.post_info?.read_only ||
        props.data.delete ||
        isCurrentUser() ||
        isGuest() ||
        (!StaticStore.config.anon_vote && isAnonymous()),
    );
  }

  function setReplyEditState(state: CommentMode) {
    comments.setCommentMode({ id: props.data.id, state });
  }

  function toggleReplying() {
    formRequested = props.editMode !== CommentMode.Reply;
    setReplyEditState(props.editMode === CommentMode.Reply ? CommentMode.None : CommentMode.Reply);
  }

  function toggleEditing() {
    formRequested = props.editMode !== CommentMode.Edit;
    setReplyEditState(props.editMode === CommentMode.Edit ? CommentMode.None : CommentMode.Edit);
  }

  function toggleUserInfoVisibility() {
    // the page embedding the widget receives this message, so it carries the fields the profile
    // shows and nothing else of the record, which for an admin holds the commenter's IP hash. Nor
    // does it say whether the author is the reader: the profile frame asks this frame that itself
    const { id, name, picture, website } = props.data.user;
    rememberProfileOpener(username);
    postMessageToParent({ profile: { id, name, picture, ...(website ? { website } : {}), token: issueReaderToken() } });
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
    const opener = active instanceof HTMLElement && root.contains(active) && !dialog?.root.contains(active)
      ? active
      : confirmation?.opener ?? null;
    confirmation = { message, action, opener };
    render();
    // a question that replaces a pending one takes the keyboard again
    dialog?.dialog.focus();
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

  /**
   * returns the keyboard, when it has been lost, to the control the question was asked from, or, when that is
   * gone, to the first control left in the actions, or to the nearest control beside the comment. Focus the reader
   * has put anywhere meanwhile stays where it is
   */
  function restoreFocus(opener: HTMLElement | null) {
    if (destroyed) {
      return;
    }
    const doc = root.ownerDocument;
    const active = doc.activeElement;
    // the frame's document reports its body as active while the reader types on the host page too
    if (!doc.hasFocus() || (active && active !== doc.body)) {
      return;
    }
    const target = opener?.isConnected && root.contains(opener) ? opener : nearbyControl();
    target?.focus();
  }

  /**
   * the first control in the actions, or else the control just before or just after the comment, whichever is nearer
   * on the page. Comments hidden around it have no controls, so either side can be far away
   */
  function nearbyControl(): HTMLElement | null {
    const inActions = actions?.root.querySelector<HTMLElement>(FOCUSABLE);
    if (inActions) {
      return inActions;
    }
    const outside = Array.from(root.ownerDocument.querySelectorAll<HTMLElement>(FOCUSABLE))
      .filter((el) => !root.contains(el));
    const before = outside.filter((el) => root.compareDocumentPosition(el) & Node.DOCUMENT_POSITION_PRECEDING).pop();
    const after = outside.find((el) => root.compareDocumentPosition(el) & Node.DOCUMENT_POSITION_FOLLOWING);
    if (!before || !after) {
      return before ?? after ?? null;
    }
    const at = root.getBoundingClientRect();
    return at.top - before.getBoundingClientRect().bottom <= after.getBoundingClientRect().top - at.bottom
      ? before
      : after;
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

  function scrollToParent(evt: Event) {
    const parentNode = document.getElementById(`${COMMENT_NODE_CLASSNAME_PREFIX}${props.data.pid}`);
    evt.preventDefault();
    if (!parentNode) {
      return;
    }
    const top = parentNode.getBoundingClientRect().top;
    if (postMessageToParent({ scrollTo: top })) {
      return;
    }
    parentNode.scrollIntoView();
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

  /** clears the deadline when it passes, whether or not the countdown next to Edit is shown */
  function watchEditDeadline() {
    clearTimeout(deadlineTimer);
    deadlineTimer = undefined;
    const deadline = editDeadline;
    if (deadline === undefined || !Number.isFinite(deadline)) {
      return;
    }
    deadlineTimer = setTimeout(
      () => {
        deadlineTimer = undefined;
        if (Date.now() < deadline) {
          watchEditDeadline();
          return;
        }
        editDeadline = undefined;
        render();
      },
      Math.min(deadline - Date.now(), LONGEST_TIMEOUT),
    );
  }

  function formProps(mode: CommentMode) {
    const o = props.data;
    const p: CommentFormProps = mode === CommentMode.Reply
      ? {
        id: o.id,
        user: props.user,
        mode: 'reply',
        mix: 'comment-input',
        autofocus: Boolean(form?.focusField),
      }
      : {
        id: o.id,
        user: props.user,
        value: o.orig,
        mode: 'edit',
        isReply: Boolean(o.pid),
        mix: 'comment-input',
        errorMessage: editDeadline === undefined ? say('expiredTime') : undefined,
        autofocus: Boolean(form?.focusField),
      };
    return p;
  }

  /** What the form does with its text: a reply is added under the comment, an edit replaces its text. */
  function formHandlers(mode: CommentMode) {
    return mode === CommentMode.Reply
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

  /** the form under the comment, or none, as the mode and view ask */
  function placeForm() {
    const mode = props.editMode ?? CommentMode.None;
    const wanted = props.view === 'main' && mode !== CommentMode.None ? mode : CommentMode.None;
    if (form && form.mode !== wanted) {
      // a form that goes while it holds the focus, sent, cancelled or closed with Escape, gives it back
      // to the control it was opened with once it is off the page
      if (form.root.contains(root.ownerDocument.activeElement)) {
        formClosedFrom = form.opener;
      }
      form.form?.destroy();
      form = undefined;
    }
    if (wanted === CommentMode.None) {
      return;
    }
    if (form) {
      form.form?.update(formProps(wanted));
      return;
    }
    // mounted by mountPlacedForm once its element is on the page: the form sizes its field to the
    // text when it mounts, and a detached field has no height to measure. Reply or Edit has the
    // focus as the form opens, save in Safari, which focuses no button on a click
    const active = root.ownerDocument.activeElement;
    const opener = active instanceof HTMLElement && actions?.root.contains(active) ? active : null;
    form = { mode: wanted, root: element('div'), opener, focusField: formRequested };
    formRequested = false;
  }

  /** mounts a form placeForm made, now that its element is on the page */
  function mountPlacedForm() {
    if (!form || form.form) {
      return;
    }
    form.form = mountCommentForm(form.root, formProps(form.mode), formHandlers(form.mode));
  }

  /** the offer of a subscription under the comment the reader has just posted, in the thread only */
  function placeOffer() {
    if (!(props.subscriptionOffer && props.view === 'main' && !props.collapsed && !props.data.delete)) {
      offer?.offer.destroy();
      offer = undefined;
      return;
    }
    const offerProps = { id: props.data.id, user: props.user };
    if (offer) {
      offer.offer.update(offerProps);
      return;
    }
    const offerRoot = element('div');
    offer = {
      root: offerRoot,
      // the box leaves with the control the keyboard was on, which then goes to the comment's actions
      offer: mountSubscriptionOffer(offerRoot, offerProps, {
        onClose: (keyboard) => {
          closeSubscriptionOffer();
          if (keyboard) {
            restoreFocus(null);
          }
        },
        onDecline: (keyboard) => {
          declineSubscriptionOffer();
          if (keyboard) {
            restoreFocus(null);
          }
        },
      }),
    };
  }

  function placeVotes() {
    if (props.view === 'pinned') {
      votes?.votes.destroy();
      votes = undefined;
      return;
    }
    const votesProps = {
      id: props.data.id,
      vote: props.data.vote,
      votes: props.data.score,
      controversy: props.data.controversy,
      disabled: isVotesDisabled(),
    };
    if (votes) {
      votes.votes.update(votesProps);
      return;
    }
    // the buttons and the score are blocks, which a span may not hold
    const votesRoot = element('div');
    votes = { root: votesRoot, votes: mountVotes(votesRoot, votesProps) };
  }

  function placeActions() {
    // only a comment in the thread can be replied to, edited or moderated: a pinned copy and a
    // comment in a reader's profile draw no actions row
    if (!((!props.collapsed || !props.data.delete) && props.view === 'main')) {
      actions?.actions.destroy();
      actions = undefined;
      return;
    }
    const admin = isAdmin();
    const editing = props.editMode === CommentMode.Edit;
    const actionsProps: ActionsProps = {
      admin,
      pinned: props.data.pin,
      copied: isCopied,
      pendingApproval: props.data.pendingApproval,
      premoderation: StaticStore.config.premoderation,
      deleted: props.data.delete,
      editing,
      replying: props.editMode === CommentMode.Reply,
      editable: editDeadline !== undefined &&
        (props.repliesCount === 0 || (admin && Boolean(StaticStore.config.admin_edit))) &&
        // the server refuses a commenter's edit on a read-only post; an admin's still goes through.
        // An editor already open keeps its Cancel
        (!props.post_info?.read_only || admin || editing),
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
    if (actions) {
      actions.actions.update(actionsProps);
      return;
    }
    const actionsRoot = element('div');
    actions = { root: actionsRoot, actions: mountActions(actionsRoot, actionsProps) };
  }

  function placeDialog() {
    // a question is asked under the actions, or in place of them where the comment shows none, as a pinned copy
    // does, whose verification badge still asks
    if (!confirmation) {
      confirmation = undefined;
      dialog?.dialog.destroy();
      dialog = undefined;
      return;
    }
    const dialogProps = {
      message: confirmation.message,
      onConfirm: () => answerConfirmation(true),
      onCancel: () => answerConfirmation(false),
    };
    if (dialog) {
      dialog.dialog.update(dialogProps);
      return;
    }
    const dialogRoot = element('div');
    dialog = { root: dialogRoot, dialog: mountConfirmDialog(dialogRoot, dialogProps) };
  }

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

  function draw() {
    const o = props.data;
    const id = props.disabled ? undefined : `${COMMENT_NODE_CLASSNAME_PREFIX}${o.id}`;

    if (watchedDeadline !== editDeadline) {
      watchedDeadline = editDeadline;
      watchEditDeadline();
    }

    // the comment of an author the reader hid is one line that keeps its place and its id, so
    // the replies under it still have a parent to point at. Nothing of the comment itself is on
    // the page: no name, no picture, no text and no actions
    if (o.hidden) {
      const hiddenClass = classes('comment', props.collapsed && 'comment_collapsed');
      if (hiddenClass !== drawnClass) {
        root.className = hiddenClass;
        drawnClass = hiddenClass;
      }
      setId(id);
      destroyParts();
      placeChildren(root, [hiddenNote]);
      describe(false, false);
      return;
    }

    const admin = isAdmin();
    const isReplying = props.editMode === CommentMode.Reply;
    const isEditing = props.editMode === CommentMode.Edit;
    // TODO: we also have critical_score, so we need to collapse comments with it in future
    const isUseless = Boolean(props.isUserBanned) ||
      Boolean(o.delete) ||
      (o.score < StaticStore.config.low_score && !o.pin && !props.disabled);

    let viewClass;
    if (props.view === 'main' || props.view === 'pinned') {
      viewClass = o.user.admin ? 'comment_view-admin' : undefined;
    } else if (props.view === 'user') {
      viewClass = 'comment_view-user';
    }

    const rootClass = classes(
      'comment',
      viewClass,
      isUserAnonymous(o.user) && 'comment_anonymous',
      isUseless && 'comment_useless',
      props.view === 'main' && props.isNew && 'comment_new',
      props.view === 'main' && isReplying && 'comment_replying',
      props.view === 'main' && isEditing && 'comment_editing',
      props.collapsed && 'comment_collapsed',
      props.mix,
    );
    // only when it differs: the thread adds a class of its own to highlight the
    // comment a link points at, and a redraw must leave it on
    if (rootClass !== drawnClass) {
      root.className = rootClass;
      drawnClass = rootClass;
    }
    setId(id);

    const link = `${o.locator.url}#${COMMENT_NODE_CLASSNAME_PREFIX}${o.id}`;
    const top: Node[] = [];

    if (props.view === 'user' && o.title) {
      titleLink.href = link;
      titleLink.textContent = o.title;
      top.push(title);
    }

    const infoParts: Node[] = [];
    if (props.view !== 'user' && !props.collapsed) {
      if (avatar) {
        avatar.update(avatarProps());
      } else {
        avatar = avatarElement(avatarProps());
        avatarBox.append(avatar.img);
      }
      infoParts.push(avatarBox);
    }

    const userParts: Node[] = [];
    if (props.view !== 'user') {
      username.textContent = o.user.name;
      userParts.push(username);
    }
    if (admin && props.view !== 'user') {
      adminBadge.setAttribute('title', say(o.user.verified ? 'verifiedUser' : 'unverifiedUser'));
      adminBadge.setAttribute(
        'class',
        classes('comment-verification-icon', !o.user.verified && 'comment-verification-icon_inactive'),
      );
      userParts.push(verificationButton);
    }
    if (!admin && o.user.verified && props.view !== 'user') {
      userParts.push(readerBadge);
    }
    if (o.user.paid_sub) {
      const patreonSrc = webAssetUrl('patreon.svg');
      if (patreon.getAttribute('src') !== patreonSrc) {
        patreon.src = patreonSrc;
        patreon.alt = say('paidPatreon');
      }
      userParts.push(patreon);
    }
    placeChildren(user, userParts);
    infoParts.push(user);

    const when = new Date(o.time);
    time.href = link;
    if (Number.isNaN(when.getTime())) {
      timeText.removeAttribute('datetime');
    } else {
      timeText.dateTime = when.toISOString();
    }
    timeText.textContent = localDatetime(when);
    infoParts.push(time);

    if (Boolean(props.level) && (props.level as number) > 0 && props.view === 'main') {
      parentLink.href = `${o.locator.url}#${COMMENT_NODE_CLASSNAME_PREFIX}${o.pid}`;
      infoParts.push(parentLink);
    }
    if (props.isUserBanned && props.view !== 'user') {
      infoParts.push(blocked);
    }
    if (admin && !props.isUserBanned && o.delete) {
      infoParts.push(deleted);
    }
    placeVotes();
    if (votes) {
      infoParts.push(votes.root);
    }
    placeChildren(info, infoParts);
    // a comment held before premoderation was turned off stays held, so this does not depend on the config
    const held = Boolean(o.pendingApproval) && !o.delete;
    // the author and the admins read a held comment. A profile does not know its reader, and the server leaves
    // the held comments out of it for everyone else
    const readable = admin || isCurrentUser() || props.view === 'user';
    placeChildren(header, held && readable ? [info, pending] : [info]);
    top.push(header);

    const bodyParts: Node[] = [];
    if (!props.collapsed || props.view === 'pinned') {
      const masked = held && !readable;
      const html = o.delete ? say('deletedComment') : masked ? say('pendingApprovalText') : o.text;
      // only when it differs: setting it again would replace the nodes, and reload the images
      if (html !== textHtml) {
        text.innerHTML = html;
        sizeImages(text);
        textHtml = html;
      }
      // a deleted comment, and one a reader may not see yet, shows the widget's own sentence in place of its text
      if (o.delete || masked) {
        text.setAttribute('data-nosnippet', 'true');
      } else {
        text.removeAttribute('data-nosnippet');
      }
      bodyParts.push(text);
    } else if (props.view === 'main') {
      const replies = props.collapsedReplies ?? 0;
      collapsedNote.textContent = replies > 0
        ? say('collapsedThread', { count: String(replies) })
        : say('collapsedComment');
      bodyParts.push(collapsedNote);
    }
    placeActions();
    if (actions) {
      bodyParts.push(actions.root);
    }
    placeDialog();
    if (dialog) {
      bodyParts.push(dialog.root);
    }
    placeOffer();
    if (offer) {
      bodyParts.push(offer.root);
    }
    placeChildren(body, bodyParts);
    top.push(body);

    placeForm();
    if (form) {
      top.push(form.root);
    }

    placeChildren(root, top);
    mountPlacedForm();
    // the copies in the pinned block and in a profile are not described: the thread holds the
    // comment itself
    describe(props.view === 'main' && !props.disabled && isSchemaItem(o), bodyParts.includes(text));
    if (formClosedFrom !== undefined) {
      const opener = formClosedFrom;
      formClosedFrom = undefined;
      restoreFocus(opener);
    }
  }

  /**
   * Describes the comment with schema.org microdata, or takes the description off: a Comment with
   * its author, the time it was written, its address and its text. A reply stands beside the
   * comment it answers, not inside it, so the comment answered names its replies by id
   *
   * @param withText  the text is on the page; a folded comment's is not
   */
  function describe(item: boolean, withText: boolean) {
    const replies = item && props.replyIds
      ? props.replyIds.split(' ').map((reply) => `${COMMENT_NODE_CLASSNAME_PREFIX}${reply}`)
      : [];
    setAttr(root, 'itemscope', item ? '' : null);
    setAttr(root, 'itemtype', item ? SCHEMA_COMMENT : null);
    setAttr(root, 'itemprop', item && props.parentItem ? 'comment' : null);
    setAttr(root, 'itemref', replies.length > 0 ? replies.join(' ') : null);
    setAttr(user, 'itemprop', item ? 'author' : null);
    setAttr(user, 'itemscope', item ? '' : null);
    setAttr(user, 'itemtype', item ? SCHEMA_PERSON : null);
    setAttr(username, 'itemprop', item ? 'name' : null);
    setAttr(time, 'itemprop', item ? 'url' : null);
    setAttr(timeText, 'itemprop', item && timeText.hasAttribute('datetime') ? 'dateCreated' : null);
    setAttr(text, 'itemprop', item && withText ? 'text' : null);
  }

  function setId(id: string | undefined) {
    if (id === undefined) {
      root.removeAttribute('id');
    } else {
      root.id = id;
    }
  }

  function destroyParts() {
    votes?.votes.destroy();
    votes = undefined;
    actions?.actions.destroy();
    actions = undefined;
    // a question pending on a comment that goes away, as one of a hidden author does, is dropped with it
    confirmation = undefined;
    dialog?.dialog.destroy();
    dialog = undefined;
    form?.form?.destroy();
    form = undefined;
    offer?.offer.destroy();
    offer = undefined;
  }

  render();

  return {
    update(next: CommentProps) {
      props = next;
      editDeadline = deadlineFor(props);
      render();
    },
    destroy() {
      destroyed = true;
      clearTimeout(deadlineTimer);
      clearTimeout(copiedTimer);
      clearTimeout(blockTimer);
      destroyParts();
    },
  };
}

function localDatetime(date: Date) {
  return intl.formatMessage(messages.commentTime, {
    day: intl.formatDate(date),
    time: intl.formatTime(date),
  }) as string;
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
  toggleVerification: { id: 'comment.toggle-verification', defaultMessage: 'Toggle verification' },
  verifiedUser: { id: 'comment.verified-user', defaultMessage: 'Verified user' },
  unverifiedUser: { id: 'comment.unverified-user', defaultMessage: 'Unverified user' },
  goToParent: { id: 'comment.go-to-parent', defaultMessage: 'Go to parent comment' },
  expiredTime: { id: 'comment.expired-time', defaultMessage: 'Editing time has expired.' },
  commentTime: { id: 'comment.time', defaultMessage: '{day} at {time}' },
  paidPatreon: { id: 'comment.paid-patreon', defaultMessage: 'Patreon Paid Subscriber' },
  blockedUser: { id: 'comment.blocked-user', defaultMessage: 'Blocked' },
  deletedBadge: { id: 'comment.deleted-badge', defaultMessage: 'Deleted' },
  pendingApproval: { id: 'comment.pending-approval', defaultMessage: 'Comment pending approval' },
  pendingApprovalText: { id: 'comment.pending-approval-text', defaultMessage: 'This comment is pending approval' },
});
