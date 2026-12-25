// The comment form in plain TypeScript: the markdown toolbar, the field with its emoji completion,
// the errors, the buttons, the sign-in form for a guest, the subscriptions and the preview. It
// updates its nodes in place, so the field keeps
// its focus, caret and undo history while the form redraws.

import { getPreview as fetchPreview, uploadImage as sendImage } from '../../common/api.ts';
import {
  classes,
  element,
  focusLost,
  isUnavailable,
  placeChildren,
  setUnavailable,
  SVG_NS,
  svgElement,
} from '../../common/dom.ts';
import { intl } from '../../common/intl.ts';
import { sizeImages } from '../../common/sized-images.ts';
import { replyChannels } from '../../common/reply-channels.ts';
import { isRssSubscription, pageTitle } from '../../common/settings.ts';
import { StaticStore } from '../../common/static-store.ts';
import { errorMessages, extractErrorMessageFromResponse } from '../../utils/errorUtils.ts';
import { isUserAnonymous } from '../../utils/isUserAnonymous.ts';
import { mountSignIn } from '../auth/sign-in.ts';
import { buttonElement } from '../button/button-element.ts';
import { textareaElement } from '../textarea-element.ts';
import { announce } from '../../utils/announce.ts';
import { signInsCompletedHere } from '../../state/user.ts';
import { mountSubscribeByEmail } from './__subscribe-by-email/subscribe-by-email-element.ts';
import { mountSubscribeByRss } from './__subscribe-by-rss/subscribe-by-rss-element.ts';
import { mountSubscribeByTelegram } from './__subscribe-by-telegram/subscribe-by-telegram-element.ts';
import { messages } from './comment-form.messages.ts';
import { getPersistedComment, removePersistedComment, updatePersistedComments } from './comment-form.persist.ts';
import { emojiCompletion } from './emoji-completion.ts';
import { isSubscribedMessage, messages as lineMessages, repliesMessage } from './subscription-line.ts';
import { markdownToolbar } from './markdown-toolbar-element.ts';
import type { Image, User } from '../../common/types.ts';

const IMAGE_MIME = /image\//i;
/** between the uploads of several images, so the server's rate limiter lets them all through */
const UPLOAD_DELAY = 5000;
/** a wait for the field to show new text before its caret is placed in it */
const SETTLE_DELAY = 100;

/** numbers the fields, so each label names its own; the reply form and the main one can be on the page at once */
let fieldCount = 0;

export interface CommentFormProps {
  /** the comment, reply or page the text is kept under while it is a draft */
  id: string;
  user: User | null;
  errorMessage?: string;
  /** the text to start from, as when editing */
  value?: string;
  mix?: string | string[];
  mode?: 'main' | 'edit' | 'reply';
  /** in an edit, whether the comment is a reply, which sets the placeholder */
  isReply?: boolean;
  autofocus?: boolean;
}

interface FormState {
  preview: string | null;
  isErrorShown: boolean;
  /** several errors are separate lines */
  errorMessage: string | null;
  /** typing leaves the error in place */
  errorLock: boolean;
  isDisabled: boolean;
  text: string;
  /** in place of the submit button's label */
  buttonText: string | null;
}

/** A part mounted while it is shown and destroyed once it is not. */
function mounted<T extends { update: (...args: never[]) => void; destroy: () => void }>(
  mount: (root: HTMLDivElement) => T,
) {
  let current: { root: HTMLDivElement; part: T } | null = null;
  return {
    /** The part's root when it is shown, after it is mounted or brought up to date. */
    place(shown: boolean, update: (part: T) => void) {
      if (!shown) {
        current?.part.destroy();
        current = null;
        return null;
      }
      if (current) {
        update(current.part);
      } else {
        const root = element('div');
        current = { root, part: mount(root) };
      }
      return current.root;
    },
    /** the part while it is shown */
    part: () => current?.part ?? null,
    destroy() {
      current?.part.destroy();
      current = null;
    },
  };
}

/**
 * the form whose sign-in the reader pressed last, and the sign-ins this frame had completed then: the focus moves to
 * that form's field once a sign-in completes here. A sign-in another frame reports does not count, as Firefox keeps
 * an unfocused frame's active element where it was, and neither does a form the reader did not sign in from
 */
let signInStart: { form: HTMLFormElement; signIns: number } | null = null;

interface CommentFormHandlers {
  /** sends the text; a new comment comes back as the server took it */
  onSubmit: (text: string, pageTitle: string) => Promise<{ pendingApproval?: boolean } | void>;
  /** closes a reply or an edit */
  onCancel?: () => void;
}

/** @param root  an empty div; its attributes and children are this component's */
export function mountCommentForm(
  root: HTMLElement,
  initial: CommentFormProps,
  { onSubmit, onCancel }: CommentFormHandlers,
) {
  let props = initial;
  let destroyed = false;
  /** the waits of an upload in progress, cleared when the form goes */
  const timers: Set<ReturnType<typeof setTimeout>> = new Set();

  /** Resolves after ms, or never once the form is destroyed, which ends the upload waiting on it. */
  function wait(ms: number): Promise<void> {
    return new Promise((resolve) => {
      const timer = setTimeout(() => {
        timers.delete(timer);
        resolve();
      }, ms);
      timers.add(timer);
    });
  }

  const state: FormState = {
    preview: null,
    isErrorShown: false,
    errorMessage: null,
    errorLock: false,
    isDisabled: false,
    text: props.value ?? getPersistedComment(props.id) ?? '',
    buttonText: null,
  };

  function setState(patch: Partial<FormState>) {
    if (destroyed) {
      return;
    }
    Object.assign(state, patch);
    render();
  }

  root.setAttribute('data-nosnippet', 'true');
  const form = element('form', { class: formClass(), 'aria-label': intl.formatMessage(messages.newComment) });
  // the sign-in and subscription forms sit inside this one, and their submits bubble up to it
  form.addEventListener('submit', (evt) => evt.target === form && send(evt));
  form.addEventListener('dragover', onDragOver);
  form.addEventListener('drop', onDrop);

  const controlPanel = element('div', { class: 'comment-form-control-panel', 'data-testid': 'markdown-toolbar' });
  let toolbar: ReturnType<typeof markdownToolbar> | null = null;

  const fieldWrapper = element('div', { class: 'comment-form-field-wrapper' });
  const area = textareaElement(
    {
      class: 'comment-form-field',
      placeholder: '',
      autofocus: Boolean(props.autofocus),
      spellcheck: 'true',
      dir: 'auto',
    },
    { onInput, controlled: true },
  );
  const field = area.textarea;
  field.id = `remark42-comment-field-${++fieldCount}`;
  // the field's name, read out where the placeholder would be all a screen reader has, and kept
  // once the reader has typed
  const fieldLabel = element('label', { class: 'comment-form-label', for: field.id });
  field.addEventListener('keydown', onKeyDown);
  field.addEventListener('paste', onPaste);
  // the text the field was last sized for
  let sizedFor = null as string | null;
  // set while text cut at the limit waits to go back into the field
  let cutPending = false;

  let completion: ReturnType<typeof emojiCompletion> | null = null;
  const counter = element('span', { class: 'comment-form-counter' });

  let errorNodes: HTMLParagraphElement[] = [];
  let errorText = '';

  const actions = element('div', { class: 'comment-form-actions' });
  const previewButton = buttonElement({ kind: 'secondary', size: 'large', className: 'comment-form-button' });
  previewButton.textContent = intl.formatMessage(messages.preview);
  previewButton.addEventListener('click', () => isUnavailable(previewButton) || getPreview());
  const submitButton = buttonElement({
    kind: 'primary',
    size: 'large',
    className: 'comment-form-button',
    type: 'submit',
  });
  const buttons = element('div', {}, [submitButton]);
  const rss = element('div', { class: 'comment-form-rss' });

  const tip = intl.formatMessage(messages.markdownTip, {
    a: (title) =>
      element('a', { class: 'comment-form-markdown-link', target: '_blank', href: 'markdown-help.html' }, [
        String(title),
      ]),
  });
  const markdownTip = element(
    'div',
    { class: 'comment-form-markdown' },
    (Array.isArray(tip) ? tip : [tip]).map((part) => (part instanceof Node ? part : String(part))),
  );

  const replies = element('div', { class: 'comment-form-replies' });
  const tick = svgElement(
    'svg',
    {
      class: 'comment-form-replies-icon',
      width: '11',
      height: '9',
      viewBox: '0 0 11 9',
      xmlns: SVG_NS,
      'aria-hidden': 'true',
    },
    [
      svgElement('path', {
        d: 'M1 4.5l3 3 6-6.5',
        fill: 'none',
        stroke: 'currentColor',
        'stroke-width': '1.8',
        'stroke-linecap': 'round',
        'stroke-linejoin': 'round',
      }),
    ],
  );
  const feed = element('div', { class: 'comment-form-feed' });
  /** what each sentence was last drawn from, so a redraw that changes nothing keeps its nodes */
  let drawnReplies: unknown[] = [];
  let drawnFeed: unknown[] = [];

  const signIn = mounted((node) => mountSignIn(node));
  /** the sign-in form as the last render placed it */
  let signInShown: HTMLDivElement | null = null;
  // the focus entering a form's sign-in counts as a press: a token pasted from the keyboard makes no click
  for (const type of ['click', 'submit', 'focusin']) {
    form.addEventListener(type, (evt) => {
      if (signInShown?.contains(evt.target as Node)) {
        signInStart = { form, signIns: signInsCompletedHere() };
      }
    });
  }
  const rssSubscription = mounted((node) => mountSubscribeByRss(node, props.user));
  const emailSubscription = mounted((node) => mountSubscribeByEmail(node, props.user));
  const telegramSubscription = mounted((node) => mountSubscribeByTelegram(node, props.user));

  const previewNode = element('div', { class: 'comment-form-preview raw-content', dir: 'auto' });
  const previewWrapper = element('div', { class: 'comment-form-preview-wrapper' }, [previewNode]);
  let previewHtml = null as string | null;

  // the server refuses images and strips them from comments, so no reader may attach one
  const imagesDisabled = () => StaticStore.config.image_disabled;
  // only a registered reader may attach an image
  const canUpload = () => !isUserAnonymous(props.user) && !imagesDisabled();

  function onKeyDown(evt: KeyboardEvent) {
    // send on cmd+enter or ctrl+enter
    if (evt.keyCode === 13 && (evt.metaKey || evt.ctrlKey)) {
      send(evt);
    }
  }

  function onInput() {
    const { value } = field;
    const text = value.substring(0, StaticStore.config.max_comment_size);
    updatePersistedComments(props.id, value);
    if (text !== value) {
      // text cut at the limit goes back into the field once the event is over: an insert that fired
      // the event checks the field's text when the
      // event returns, and the cut text would make it give up the browser's own insert for good
      cutPending = true;
      queueMicrotask(() => {
        cutPending = false;
        sizedFor = null;
        if (!destroyed) {
          // writing the value moves the selection to the end; it stays where it was, inside the text
          const { selectionStart, selectionEnd } = field;
          render();
          field.setSelectionRange(
            Math.min(selectionStart, field.value.length),
            Math.min(selectionEnd, field.value.length),
          );
        }
      });
    }
    if (state.errorLock) {
      setState({ preview: null, text });
      return;
    }
    setState({ isErrorShown: false, errorMessage: null, preview: null, text });
  }

  async function onPaste(evt: ClipboardEvent) {
    // the field is read-only while a comment is sent or an image uploads, and keeps the focus
    if (state.isDisabled) {
      evt.preventDefault();
      return;
    }
    if (imagesDisabled()) {
      return;
    }
    if (!(evt.clipboardData && evt.clipboardData.files.length > 0)) {
      return;
    }
    evt.preventDefault();
    await uploadImages(Array.from(evt.clipboardData.files));
  }

  async function send(evt?: Event) {
    const { text } = state;
    evt?.preventDefault();
    if (state.isDisabled || !text || !text.trim()) {
      return;
    }
    // the Send button is drawn for a signed-in reader only, while the keyboard shortcut works in a
    // guest's form too. The widget can show a guest while the browser still holds a session, and
    // the server would then accept the comment
    if (!props.user) {
      setState({ isErrorShown: true, errorMessage: intl.formatMessage(errorMessages[401]) });
      return;
    }
    // nothing changed: the edit closes and nothing is sent. The draft goes as it does after a
    // save, since a reply under the same comment starts from it
    if (text === props.value) {
      removePersistedComment(props.id);
      onCancel?.();
      setState({ preview: null });
      return;
    }
    // the field keeps the focus while the comment is sent, so no blur closes the emoji list
    completion?.close();
    setState({ isDisabled: true, isErrorShown: false, text });
    // a string only: until iframe.html sets the global, the name resolves to an element of the
    // document with that id, which a comment's markup can carry
    const hostPageTitle = typeof window.remark42HostPageTitle === 'string' ? window.remark42HostPageTitle : '';
    let sent: { pendingApproval?: boolean } | void;
    try {
      sent = await onSubmit(text, pageTitle || hostPageTitle);
    } catch (err) {
      setState({
        isDisabled: false,
        isErrorShown: true,
        errorMessage: extractErrorMessageFromResponse(err, intl),
      });
      return;
    }
    removePersistedComment(props.id);
    setState({ isDisabled: false, preview: null, text: '' });
    // the comment appears where the reader is not looking, and a reply's form goes with the reply
    const held = Boolean(sent && sent.pendingApproval);
    if (props.mode === 'edit') {
      announce(intl.formatMessage(held ? messages.savedHeld : messages.saved));
    } else {
      announce(intl.formatMessage(held ? messages.postedHeld : messages.posted));
    }
  }

  function getPreview() {
    const text = field.value;
    if (!text || !text.trim()) {
      return;
    }
    setState({ isErrorShown: false, errorMessage: null, text });
    fetchPreview(text)
      .then((preview) => setState({ preview }))
      .catch((err) => {
        setState({ isErrorShown: true, errorMessage: extractErrorMessageFromResponse(err, intl) });
      });
  }

  function appendError(...errors: string[]) {
    setState({
      errorMessage: state.errorMessage ? `${state.errorMessage}\n${errors.join('\n')}` : errors.join('\n'),
      isErrorShown: true,
    });
  }

  function onDragOver(evt: DragEvent) {
    if (!props.user) {
      evt.preventDefault();
    }
    const disabled = imagesDisabled();
    if ((!disabled && (!canUpload() || StaticStore.config.max_image_size === 0)) || !evt.dataTransfer) {
      return;
    }
    const items = Array.from(evt.dataTransfer.items);
    if (items.filter((item) => item.kind === 'file' && IMAGE_MIME.test(item.type)).length === 0) {
      return;
    }
    evt.preventDefault();
    // with images off the drag is cancelled with no drop effect: the cursor shows "not allowed" and no drop
    // follows, so the browser does not open the dragged file in the frame
    evt.dataTransfer.dropEffect = disabled ? 'none' : 'copy';
  }

  function onDrop(evt: DragEvent) {
    if (imagesDisabled()) {
      // nothing to attach and nothing to explain, but a dropped image must not reach the browser's default, nor
      // any file a reader who may not upload drops, as without the option
      const unsigned = !props.user || isUserAnonymous(props.user);
      if (unsigned || Array.from(evt.dataTransfer?.files ?? []).some((file) => IMAGE_MIME.test(file.type))) {
        evt.preventDefault();
      }
      return;
    }
    const anonymous = props.user && isUserAnonymous(props.user);
    if (!props.user || anonymous) {
      const message = anonymous ? messages.anonymousUploadingDisabled : messages.unauthorizedUploadingDisabled;
      setState({ isErrorShown: true, errorMessage: intl.formatMessage(message) });
      evt.preventDefault();
      return;
    }
    if (!canUpload() || StaticStore.config.max_image_size === 0 || !evt.dataTransfer) {
      return;
    }
    const files = Array.from(evt.dataTransfer.files).filter((file) => IMAGE_MIME.test(file.type));
    if (files.length === 0) {
      return;
    }
    evt.preventDefault();
    uploadImages(files);
  }

  function uploadImage(file: File): Promise<Image | Error> {
    return sendImage(file).catch(
      (err) =>
        new Error(
          intl.formatMessage(messages.uploadFileFail, {
            fileName: file.name,
            errorMessage: extractErrorMessageFromResponse(err, intl),
          }),
        ),
    );
  }

  function setSelection(selection: [number, number]) {
    field.selectionStart = selection[0];
    field.selectionEnd = selection[1];
  }

  async function uploadImages(files: File[]) {
    if (!canUpload() || state.isDisabled) {
      return;
    }
    // a human-readable size limit, such as 5.00MB
    const maxImageSize = `${(StaticStore.config.max_image_size / 1024 / 1024).toFixed(2)}MB`;

    // the field keeps the focus while the images upload, so no blur closes the emoji list: a key that picks
    // from it would move the text the placeholders are put into
    completion?.close();
    setState({
      errorLock: true,
      errorMessage: null,
      isErrorShown: false,
      isDisabled: true,
      buttonText: intl.formatMessage(messages.uploading),
    });

    for (let i = 0; i < files.length; i++) {
      const file = files[i];
      const placeholderStart = state.text.length === 0 ? '' : '\n';
      const placeholder = `${placeholderStart}![${
        intl.formatMessage(messages.uploadingFile, { fileName: file.name })
      }]()`;
      const selection: [number, number] = [field.selectionStart, field.selectionEnd];
      const originalText = state.text;

      if (file.size > StaticStore.config.max_image_size) {
        appendError(intl.formatMessage(messages.exceededSize, { fileName: file.name, maxImageSize }));
        continue;
      }

      // not saved as a draft: a placeholder found there after a reload would stand for no upload
      setState({ text: state.text.substring(0, selection[0]) + placeholder + state.text.substring(selection[1]) });

      if (i !== 0) {
        await wait(UPLOAD_DELAY);
      }

      const result = await uploadImage(file);
      if (destroyed) {
        return;
      }

      if (result instanceof Error) {
        appendError(result.message);
        setState({ text: originalText });
        await wait(SETTLE_DELAY);
        setSelection(selection);
        continue;
      }

      const markdown = `${placeholderStart}![${result.name}](${result.url})`;
      setState({
        text: state.text.substring(0, selection[0]) + markdown +
          state.text.substring(selection[0] + placeholder.length),
      });
      updatePersistedComments(props.id, state.text);
      await wait(SETTLE_DELAY);
      const caret = selection[0] + markdown.length;
      setSelection([caret, caret]);
    }

    setState({ errorLock: false, isDisabled: false, buttonText: null });
  }

  /**
   * Fills a sentence with its text and its controls, the tag of each control in the message
   * becoming the control with the tagged text on it. Kept as it is while nothing it is drawn from
   * changed, so an open panel stays where it is.
   */
  function fillSentence(
    node: HTMLDivElement,
    drawn: unknown[],
    key: keyof typeof lineMessages,
    controls: Record<string, { root: HTMLDivElement | null; retitle: (title: string) => void }>,
    lead: Node[] = [],
  ): unknown[] {
    const from = [key, props.user, ...Object.values(controls).map((control) => control.root)];
    if (from.length === drawn.length && from.every((value, i) => value === drawn[i])) {
      return drawn;
    }
    const handlers: Record<string, (chunk: string) => Node> = {};
    for (const [tag, control] of Object.entries(controls)) {
      handlers[tag] = (chunk) => {
        control.retitle(chunk);
        return control.root as HTMLDivElement;
      };
    }
    const text = intl.formatMessage(lineMessages[key], handlers);
    const parts = (Array.isArray(text) ? text : [text]).map((part) =>
      part instanceof Node ? part : document.createTextNode(String(part))
    );
    placeChildren(node, [...lead, ...parts]);
    return from;
  }

  /**
   * The sentences after the markdown tip: replies to the reader by email or Telegram, in the form
   * of a new comment and of a reply, and the page's feed, in the form of a new comment only. None
   * when the page turned them all off, and null when they are not wanted, which takes down any
   * controls that were shown.
   */
  function renderSubscriptions(mode: CommentFormProps['mode'] | 'none') {
    const { user } = props;
    const main = mode === 'main';
    const wanted = main || mode === 'reply';
    const { email: byEmail, telegram: byTelegram } = replyChannels();
    const byRss = main && isRssSubscription;

    const rssRoot = rssSubscription.place(wanted && byRss, (part) => part.update(user));
    const emailRoot = emailSubscription.place(wanted && byEmail, () => undefined);
    const telegramRoot = telegramSubscription.place(wanted && byTelegram, () => undefined);
    if (!wanted) {
      drawnReplies = [];
      drawnFeed = [];
      return null;
    }

    const sentences: Node[] = [];
    const key = repliesMessage({
      email: byEmail,
      telegram: byTelegram,
      emailOn: Boolean(user?.email_subscription),
      telegramOn: Boolean(user?.telegram_subscription),
    });
    if (key) {
      const subscribed = isSubscribedMessage(key);
      drawnReplies = fillSentence(replies, drawnReplies, key, {
        email: { root: emailRoot, retitle: (title) => emailSubscription.part()?.update(user, title) },
        telegram: { root: telegramRoot, retitle: (title) => telegramSubscription.part()?.update(user, title) },
      }, subscribed ? [tick] : []);
      sentences.push(replies);
    } else {
      drawnReplies = [];
    }
    if (byRss) {
      drawnFeed = fillSentence(feed, drawnFeed, 'feed', { rss: { root: rssRoot, retitle: () => undefined } });
      sentences.push(feed);
    } else {
      drawnFeed = [];
    }
    return sentences;
  }

  function renderErrors() {
    const message = props.errorMessage || state.errorMessage;
    const shown = state.isErrorShown || Boolean(message);
    const text = shown ? message || intl.formatMessage(messages.unexpectedError) : '';
    if (text !== errorText) {
      errorText = text;
      errorNodes = text
        ? text.split('\n').map((line) => element('p', { class: 'comment-form-error', role: 'alert' }, [line]))
        : [];
    }
    return errorNodes;
  }

  function formClass() {
    const { mode, mix } = props;
    return classes(
      'comment-form',
      (!mode || mode === 'reply') && 'comment-form_reply',
      StaticStore.config.simple_view && 'comment-form_simple',
      ...(Array.isArray(mix) ? mix : [mix]),
    );
  }

  function render() {
    const { config } = StaticStore;
    const { mode, user } = props;
    const simple = config.simple_view;

    form.className = formClass();
    form.dataset.testid = `commentform_${props.id}`;

    // the toolbar
    if (!simple) {
      const toolbarProps = { allowUpload: canUpload() };
      if (toolbar) {
        toolbar.update(toolbarProps);
      } else {
        toolbar = markdownToolbar(field, uploadImages, toolbarProps);
        controlPanel.append(toolbar.root);
      }
    } else if (toolbar) {
      toolbar.destroy();
      toolbar.root.remove();
      toolbar = null;
    }

    // the field
    // in edit mode there is no separate placeholder: the comment being edited is itself either a
    // top-level comment or a reply, so its placeholder matches whichever one it already is
    const replyPlaceholder = mode === 'reply' || (mode === 'edit' && props.isReply);
    field.placeholder = intl.formatMessage(replyPlaceholder ? messages.replyPlaceholder : messages.placeholder);
    fieldLabel.textContent = intl.formatMessage(replyPlaceholder ? messages.replyFieldLabel : messages.fieldLabel);
    // each form on the page has a name of its own
    form.setAttribute(
      'aria-label',
      intl.formatMessage(mode === 'reply' ? messages.reply : mode === 'edit' ? messages.editForm : messages.newComment),
    );
    if (!cutPending && field.value !== state.text) {
      field.value = state.text;
    }
    // while a comment is sent or an image uploads, the field takes no typing and the buttons no press, and
    // whichever of them has the focus keeps it
    field.readOnly = state.isDisabled;
    setUnavailable(field, state.isDisabled);
    if (config.emoji_enabled) {
      completion ??= emojiCompletion(field);
    } else if (completion) {
      completion.destroy();
      completion = null;
    }
    const charactersLeft = config.max_comment_size - state.text.length;
    counter.textContent = String(charactersLeft);
    const emojiList = completion?.openList();
    placeChildren(fieldWrapper, [
      fieldLabel,
      field,
      ...(emojiList ? [emojiList] : []),
      ...(charactersLeft < 100 ? [counter] : []),
    ]);

    // the buttons, or the sign-in form for a guest. A reader who signs in from the keyboard goes on to
    // the field, as the sign-in form they were in goes
    const doc = form.ownerDocument;
    const signedInHere = Boolean(user && signInStart?.form === form && signInsCompletedHere() > signInStart.signIns);
    const signInHadFocus = signedInHere && Boolean(signInShown?.contains(doc.activeElement) || focusLost(doc));
    // the reader this form shows has signed in: the press is spent, whether or not the focus moved
    if (user && signInStart?.form === form) {
      signInStart = null;
    }
    const signInRoot = signIn.place(!user, (part) => part.update());
    signInShown = signInRoot;
    if (user) {
      setUnavailable(previewButton, state.isDisabled);
      const labels = { main: messages.send, edit: messages.save, reply: messages.reply };
      submitButton.textContent = state.buttonText || intl.formatMessage(labels[mode || 'main']);
      setUnavailable(submitButton, state.isDisabled);
      placeChildren(buttons, simple ? [submitButton] : [previewButton, submitButton]);
      const subscriptions = renderSubscriptions(mode ?? 'none');
      // the form of a new comment keeps its markdown tip; a reply form only gains the line about replies
      const footer = subscriptions === null ? null : mode === 'reply' ? subscriptions : [markdownTip, ...subscriptions];
      if (footer) {
        placeChildren(rss, footer);
      }
      placeChildren(actions, footer && footer.length > 0 ? [buttons, rss] : [buttons]);
    } else {
      renderSubscriptions('none');
      placeChildren(actions, [signInRoot as HTMLDivElement, markdownTip]);
    }

    // the preview
    if (state.preview && state.preview !== previewHtml) {
      previewNode.innerHTML = state.preview;
      sizeImages(previewNode);
    }
    previewHtml = state.preview || null;

    placeChildren(form, [
      ...(simple ? [] : [controlPanel]),
      fieldWrapper,
      ...renderErrors(),
      actions,
      ...(state.preview ? [previewWrapper] : []),
    ]);

    if (sizedFor !== state.text && field.isConnected) {
      sizedFor = state.text;
      area.resize();
    }
    if (signInHadFocus && field.isConnected) {
      field.focus();
    }
  }

  render();
  root.append(form);
  sizedFor = state.text;
  area.resize();
  // a browser honours autofocus as a document loads, and on a field added later only while nothing
  // else has the focus: Reply pressed from the keyboard keeps it, and the reader would have to find
  // the field. Only a field on the page can take it
  if (props.autofocus && field.isConnected) {
    field.focus();
  }

  return {
    /**
     * The props of a new render of the form's parent: a new starting text replaces what is typed,
     * and a signed-in reader's error goes unless the form edits a comment.
     */
    update(next: CommentFormProps) {
      const previous = props;
      props = next;
      if (next.value !== previous.value) {
        state.text = next.value || '';
      }
      if (next.user && !previous.value) {
        state.isErrorShown = false;
        state.errorMessage = null;
      }
      render();
    },
    destroy() {
      if (destroyed) {
        return;
      }
      destroyed = true;
      timers.forEach((timer) => clearTimeout(timer));
      timers.clear();
      toolbar?.destroy();
      completion?.destroy();
      signIn.destroy();
      rssSubscription.destroy();
      emailSubscription.destroy();
      telegramSubscription.destroy();
    },
  };
}
