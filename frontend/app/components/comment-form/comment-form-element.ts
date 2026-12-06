// The comment form in plain TypeScript: the markdown toolbar, the field with its emoji completion,
// the errors, the buttons, the sign-in form for a guest, the subscriptions and the preview. It
// updates its nodes in place, so the field keeps
// its focus, caret and undo history while the form redraws.

import { getPreview as fetchPreview, uploadImage as sendImage } from '../../common/api.ts';
import { classes, element, placeChildren } from '../../common/dom.ts';
import { intl } from '../../common/intl.ts';
import { sizeImages } from '../../common/sized-images.ts';
import { isEmailSubscription, isRssSubscription, isTelegramSubscription, pageTitle } from '../../common/settings.ts';
import { StaticStore } from '../../common/static-store.ts';
import { errorMessages, extractErrorMessageFromResponse } from '../../utils/errorUtils.ts';
import { isUserAnonymous } from '../../utils/isUserAnonymous.ts';
import { mountSignIn } from '../auth/sign-in.ts';
import { buttonElement } from '../button/button-element.ts';
import { textareaElement } from '../textarea-element.ts';
import { mountSubscribeByEmail } from './__subscribe-by-email/subscribe-by-email-element.ts';
import { mountSubscribeByRss } from './__subscribe-by-rss/subscribe-by-rss-element.ts';
import { mountSubscribeByTelegram } from './__subscribe-by-telegram/subscribe-by-telegram-element.ts';
import { messages } from './comment-form.messages.ts';
import { getPersistedComment, removePersistedComment, updatePersistedComments } from './comment-form.persist.ts';
import { emojiCompletion } from './emoji-completion.ts';
import { markdownToolbar } from './markdown-toolbar-element.ts';
import type { Image, User } from '../../common/types.ts';

const IMAGE_MIME = /image\//i;
/** between the uploads of several images, so the server's rate limiter lets them all through */
const UPLOAD_DELAY = 5000;
/** a wait for the field to show new text before its caret is placed in it */
const SETTLE_DELAY = 100;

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
    destroy() {
      current?.part.destroy();
      current = null;
    },
  };
}

interface CommentFormHandlers {
  /** sends the text */
  onSubmit: (text: string, pageTitle: string) => Promise<void>;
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
  form.addEventListener('submit', (evt) => send(evt));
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
  previewButton.addEventListener('click', () => getPreview());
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

  const subscribeBy = document.createTextNode(`${intl.formatMessage(messages.subscribeBy)} `);
  const or = ` ${intl.formatMessage(messages.subscribeOr)} `;
  const orBeforeEmail = document.createTextNode(or);
  const orBeforeTelegram = document.createTextNode(or);

  const signIn = mounted((node) => mountSignIn(node));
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
    if (!text || !text.trim()) {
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
    setState({ isDisabled: true, isErrorShown: false, text });
    // a string only: until iframe.html sets the global, the name resolves to an element of the
    // document with that id, which a comment's markup can carry
    const hostPageTitle = typeof window.remark42HostPageTitle === 'string' ? window.remark42HostPageTitle : '';
    try {
      await onSubmit(text, pageTitle || hostPageTitle);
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
    if (!canUpload()) {
      return;
    }
    // a human-readable size limit, such as 5.00MB
    const maxImageSize = `${(StaticStore.config.max_image_size / 1024 / 1024).toFixed(2)}MB`;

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

      setState({ text: state.text.substring(0, selection[0]) + placeholder + state.text.substring(selection[1]) });
      updatePersistedComments(props.id, state.text);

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
   * The subscriptions after the markdown tip, as text and their dropdowns: none when the page
   * turned them all off, and null when they are not wanted, which takes down any that were shown.
   */
  function renderSubscriptions(wanted: boolean) {
    const { config } = StaticStore;
    const byEmail = Boolean(config.email_notifications && isEmailSubscription);
    const byTelegram = Boolean(config.telegram_notifications && isTelegramSubscription);
    const byRss = isRssSubscription;

    const rssRoot = rssSubscription.place(wanted && byRss, (part) => part.update(props.user));
    const emailRoot = emailSubscription.place(wanted && byEmail, (part) => part.update(props.user));
    const telegramRoot = telegramSubscription.place(wanted && byTelegram, (part) => part.update(props.user));
    if (!wanted) {
      return null;
    }
    if (!byRss && !byEmail && !byTelegram) {
      return [];
    }
    return [
      subscribeBy,
      rssRoot,
      byRss && byEmail ? orBeforeEmail : null,
      emailRoot,
      (byRss && byTelegram) || (byEmail && byTelegram) ? orBeforeTelegram : null,
      telegramRoot,
    ].filter((node) => node !== null);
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
    if (!cutPending && field.value !== state.text) {
      field.value = state.text;
    }
    field.disabled = state.isDisabled;
    if (config.emoji_enabled) {
      completion ??= emojiCompletion(field);
    } else if (completion) {
      completion.destroy();
      completion = null;
    }
    const charactersLeft = config.max_comment_size - state.text.length;
    counter.textContent = String(charactersLeft);
    const emojiList = completion?.openList();
    placeChildren(fieldWrapper, [field, ...(emojiList ? [emojiList] : []), ...(charactersLeft < 100 ? [counter] : [])]);

    // the buttons, or the sign-in form for a guest
    const signInRoot = signIn.place(!user, (part) => part.update());
    if (user) {
      previewButton.disabled = state.isDisabled;
      const labels = { main: messages.send, edit: messages.save, reply: messages.reply };
      submitButton.textContent = state.buttonText || intl.formatMessage(labels[mode || 'main']);
      submitButton.disabled = state.isDisabled;
      placeChildren(buttons, simple ? [submitButton] : [previewButton, submitButton]);
      const subscriptions = renderSubscriptions(mode === 'main');
      if (subscriptions) {
        placeChildren(rss, [markdownTip, ...subscriptions]);
      }
      placeChildren(actions, subscriptions ? [buttons, rss] : [buttons]);
    } else {
      renderSubscriptions(false);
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
  }

  render();
  root.append(form);
  sizedFor = state.text;
  area.resize();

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
