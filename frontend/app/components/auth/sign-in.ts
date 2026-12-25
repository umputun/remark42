// The sign-in button and its dropdown in plain TypeScript: the OAuth buttons, the anonymous and
// email forms with their tabs, the token step and the Telegram step. mountSignIn fills an element
// the caller owns; update() redraws it in place and destroy() stops every timer and listener.
//
// The dropdown and the form inside it are built when the dropdown opens and dropped when it
// closes, and the token and Telegram steps each time they are entered; within one of them every
// node stays, so a field keeps its focus and caret.

import { element, placeChildren, setUnavailable, SVG_NS, svgElement } from '../../common/dom.ts';
import { intl } from '../../common/intl.ts';
import { signin } from '../../state/user.ts';
import { parseMessage, updateIframeHeight } from '../../utils/post-message.ts';
import { arrowIcon, crossIcon } from '../icons.ts';
import { inputElement } from '../input/input-element.ts';
import { spinnerElement } from '../spinner/spinner-element.ts';
import { telegramLink } from '../telegram/telegram-link-element.ts';
import { textareaElement } from '../textarea-element.ts';
import { buttonClassName, buttonElement, suffixElement } from './components/button-element.ts';
import { oauthList } from './components/oauth-list.ts';
import { anonymousSignin, getTelegramSigninParams, verifyTelegramSignin } from './auth.api.ts';
import { messages } from './auth.messages.ts';
import { signInErrorText } from './sign-in-error.ts';
import { prepareHandoff } from './auth.handoff.ts';
import { getProviders, getTokenInvalidReason, isCompleteToken } from './auth.utils.ts';
import { createEmailSignin } from './email-signin.ts';
import { oauthSignin } from './oauth-signin.ts';

const USERNAME_PATTERN = String.raw`\s*[\p{L}\d_.\-][\p{L}\d _.\-]{1,62}[\p{L}\d_.\-]\s*`;
const EMAIL_USERNAME_PATTERN = String.raw`\s*[\p{L}\d_\-][\p{L}\d _\-]{1,62}[\p{L}\d_\-]\s*`;

/** What the dropdown's form holds. The token and Telegram steps are made each time they are entered. */
interface Step {
  /** the form's children as things are now; the footer is the error, if any, and the submit button */
  nodes: (message: string | null, footer: HTMLElement[]) => Node[];
  /** called once the nodes are on the page for the first time */
  entered?: () => void;
}

/** @param root  an empty element; its class and children are this component's */
export function mountSignIn(root: HTMLElement) {
  const [oauthProviders, formProviders] = getProviders();

  let loading = false;
  /** the step shown: a form provider, 'token' or 'telegram' */
  let view: string | undefined = formProviders[0];
  // what the reader has typed and the tab it is on stay while the dropdown is closed and opened
  // again, and the address while the email field is away on another tab or step
  let formView: string | undefined = formProviders[0];
  let username = '';
  let email = '';
  /** why the last attempt failed: a token message's name or what it threw, null for none */
  let reason: unknown = null;
  let shown = false;
  /** what the Telegram step shows, set before it is entered */
  let telegramParams = { bot: '', token: '' };
  // whether the reader ticked "Stay signed in" on the form. It starts clear on every tab and every
  // opening, and nothing stores it. The token step reads the choice from the token instead
  let stay = false;
  let destroyed = false;
  const byEmail = createEmailSignin(signin);

  root.className = 'auth';
  const toggle = buttonElement({ className: 'auth-button' });
  toggle.append(intl.formatMessage(messages.signin), suffixElement(arrowIcon()));
  toggle.addEventListener('click', (evt) => {
    evt.preventDefault();
    setShown(!shown, evt);
  });
  root.append(toggle);

  let dropdown: ReturnType<typeof openDropdown> | null = null;

  render();

  /** @param cause  the click that opened it, which must not also count as a click outside */
  function setShown(next: boolean, cause?: Event) {
    if (!next) {
      stay = false;
    }
    shown = next;
    render(cause);
  }

  function resetView() {
    view = formView;
    reason = null;
  }

  /**
   * Keeps why an attempt failed, for the step it was made on. The reader can leave that step while the
   * request is on its way, and the step they are on then has nothing to do with the refusal
   */
  function refuse(from: string | undefined, e: unknown) {
    if (view === from) {
      reason = e;
    }
  }

  /** the text of the error to show, if any, in the language of the widget as it is now */
  function errorText() {
    return reason === null ? null : signInErrorText(reason, intl);
  }

  /** The OAuth buttons and the forms, which stay while the dropdown is open: the first step. */
  function providersStep(): Step {
    const oauthTitle = element('h5', { class: 'auth-form-title' }, [intl.formatMessage(messages.oauthSource)]);
    const oauth = oauthList(oauthProviders, handleOauthClick);
    if (oauthProviders.length > 0) {
      // ready before the click, which has to open the sign-in window at once
      prepareHandoff();
    }
    const divider = element('div', { class: 'auth-divider', title: intl.formatMessage(messages.or) });
    const form = formFields();

    return {
      nodes(message, footer) {
        const nodes: Node[] = [];
        if (oauthProviders.length > 0) {
          oauth.update();
          nodes.push(oauthTitle, oauth.root);
        }
        if (formProviders.length === 0) {
          // with a form, its footer shows the error
          return message && nodes.length > 0 ? [...nodes, footer[0]] : nodes;
        }
        if (nodes.length > 0) {
          nodes.push(divider);
        }
        return [...nodes, ...form.nodes(), ...footer];
      },
    };
  }

  /** The anonymous and email forms: one set of fields under the tabs, with the address on the email tab. */
  function formFields() {
    const title = element('h5', { class: 'auth-form-title' }, [formProviders[0] ?? '']);
    const tabs = element('div', { class: 'auth-tabs' });
    const radios = formProviders.map((provider) => {
      const radio = element('input', {
        class: 'auth-tabs-radio',
        type: 'radio',
        id: `form-provider-${provider}`,
        name: 'form-provider',
        value: provider,
      });
      radio.addEventListener('change', handleProviderChange);
      const label = element('label', {
        class: 'auth-tabs-item',
        for: `form-provider-${provider}`,
      });
      label.textContent = provider.slice(0, 6);
      tabs.append(radio, label);
      return { provider, radio };
    });

    const nameField = inputElement(
      { className: 'auth-input-username' },
      {
        required: true,
        name: 'username',
        pattern: '',
        title: '',
        placeholder: intl.formatMessage(messages.username),
        dir: 'auto',
      },
    );
    nameField.addEventListener('input', () => {
      username = nameField.value;
    });
    nameField.addEventListener('blur', () => {
      nameField.value = nameField.value.trim();
      username = nameField.value;
    });
    const nameRow = element('div', { class: 'auth-row' }, [nameField]);

    const emailField = inputElement(
      { className: 'auth-input-email', type: 'email' },
      { required: true, name: 'email', placeholder: intl.formatMessage(messages.emailAddress), dir: 'auto' },
    );
    emailField.addEventListener('input', () => {
      email = emailField.value;
    });
    const emailRow = element('div', { class: 'auth-row' }, [emailField]);

    const stayBox = element('input', { class: 'auth-stay-checkbox', type: 'checkbox', name: 'stay' });
    stayBox.addEventListener('change', () => {
      stay = stayBox.checked;
    });
    const stayRow = element('label', { class: 'auth-stay' }, [stayBox, intl.formatMessage(messages.staySignedIn)]);

    return {
      nodes(): Node[] {
        const withEmail = view === 'email';
        for (const { provider, radio } of radios) {
          radio.checked = provider === view;
        }
        nameField.pattern = withEmail ? EMAIL_USERNAME_PATTERN : USERNAME_PATTERN;
        nameField.title = intl.formatMessage(
          withEmail ? messages.emailUsernameRestriction : messages.usernameRestriction,
        );
        nameField.disabled = loading;
        if (nameField.value !== username) {
          nameField.value = username;
        }
        emailField.disabled = loading;
        if (emailField.value !== email) {
          emailField.value = email;
        }
        stayBox.checked = stay;
        stayBox.disabled = loading;
        return [radios.length === 1 ? title : tabs, nameRow, ...(withEmail ? [emailRow] : []), stayRow];
      },
    };
  }

  /** The step after the email is sent: the field for its token. */
  function tokenStep(): Step {
    const field = textareaElement(
      {
        name: 'token',
        class: 'auth-token-textarea input',
        placeholder: intl.formatMessage(messages.token),
        disabled: false,
      },
      { onInput: handleTokenInput },
    );
    const back = backRow(() => {
      // the email step, whichever tab the reader came from
      formView = 'email';
      resetView();
      render();
    }, leave);
    const row = element('div', { class: 'auth-row' }, [field.textarea]);

    return {
      nodes(_message, footer) {
        field.textarea.readOnly = loading;
        return [back, row, ...footer];
      },
      // its input listener measures it after that, and a redraw for anything else leaves the height
      // the reader dragged it to
      entered: () => field.resize(),
    };
  }

  /** The step that sends the reader to the Telegram bot, with an error and a button of its own. */
  function telegramStep(): Step {
    const back = backRow(() => {
      resetView();
      render();
    }, leave);
    const props = (message: string | null) => ({
      ...telegramParams,
      errorMessage: message,
      onSubmit: handleTelegramSubmit,
    });
    const telegram = telegramLink(props(errorText()));

    return {
      nodes(message) {
        telegram.update(props(message));
        return [back, ...telegram.nodes()];
      },
    };
  }

  /** closes the dropdown from the cross, to open on the form again */
  function leave() {
    resetView();
    setShown(false);
  }

  /** The dropdown with the parts that stay while it is open; the steps come and go inside it. */
  function openDropdown(cause?: Event) {
    const box = element('div', { class: 'auth-dropdown' });
    if (oauthProviders.length === 0 && formProviders.length === 0) {
      box.append(element('div', { class: 'auth-error' }, [intl.formatMessage(messages.noProviders)]));
    }
    const form = element('form', { class: 'auth-form' });
    form.addEventListener('submit', handleSubmit);
    box.append(form);

    const error = element('div', { class: 'auth-error' });
    const submit = buttonElement({ className: 'auth-submit' });
    submit.type = 'submit';
    const submitLabel = document.createTextNode(intl.formatMessage(messages.submit));
    const spinner = spinnerElement();

    const providers = providersStep();
    let step = providers;
    let drawnView: string | undefined;

    // only the embedding page may close the dropdown, and only by reporting a click outside the
    // widget. The parent also posts hash, title and theme messages, and extensions post their
    // own, none of which should interrupt an active sign-in
    function onMessage(evt: MessageEvent) {
      if (evt.source !== window.parent) {
        return;
      }
      if (!parseMessage(evt).clickOutside || closingDisabled()) {
        return;
      }
      setShown(false);
    }

    let clickInside = false;
    function onClickInside() {
      clickInside = true;
    }
    function onClickOutside(evt: Event) {
      const inside = clickInside;
      clickInside = false;
      if (evt === cause || closingDisabled() || inside) {
        return;
      }
      setShown(false);
    }

    box.addEventListener('click', onClickInside, { capture: true });
    document.addEventListener('click', onClickOutside);
    window.addEventListener('message', onMessage);
    const observer = new ResizeObserver(() => updateIframeHeight(box));
    let measured = false;

    function draw() {
      const entered = view !== drawnView;
      if (entered) {
        drawnView = view;
        step = view === 'token' ? tokenStep() : view === 'telegram' ? telegramStep() : providers;
      }

      const message = errorText();
      error.textContent = message ?? '';
      // the button keeps the focus while the form is sent, and handleSubmit ignores a second press
      setUnavailable(submit, loading);
      placeChildren(submit, [loading ? spinner : submitLabel]);
      placeChildren(form, step.nodes(message, message ? [error, submit] : [submit]));

      if (entered) {
        step.entered?.();
      }
      if (!measured) {
        measured = true;
        updateIframeHeight(box);
        observer.observe(box);
      }
    }

    return {
      box,
      draw,
      close() {
        box.removeEventListener('click', onClickInside, { capture: true });
        document.removeEventListener('click', onClickOutside);
        window.removeEventListener('message', onMessage);
        observer.disconnect();
        document.body.style.removeProperty('min-height');
        box.remove();
        // the panel is positioned absolutely, so closing it resizes no box an observer watches:
        // without a report of its own the parent keeps the open panel's height, a hole under the
        // widget for as long as the reader stays on the page
        updateIframeHeight();
      },
    };
  }

  /** the token and Telegram steps stay open whatever is clicked outside them */
  function closingDisabled() {
    return view === 'token' || view === 'telegram';
  }

  function render(cause?: Event) {
    if (destroyed) {
      return;
    }
    toggle.className = buttonClassName({ className: 'auth-button', selected: shown });

    if (shown && !dropdown) {
      dropdown = openDropdown(cause);
      root.append(dropdown.box);
    } else if (!shown && dropdown) {
      dropdown.close();
      dropdown = null;
    }
    dropdown?.draw();

    byEmail.watchLink(view === 'token');
  }

  async function handleOauthClick(evt: MouseEvent) {
    evt.preventDefault();
    const { href, dataset } = evt.currentTarget as HTMLAnchorElement;

    if (dataset.providerName?.toLowerCase() === 'telegram') {
      try {
        telegramParams = await getTelegramSigninParams();
      } catch (e) {
        refuseProvider(e);
        return;
      }
      view = 'telegram';
      reason = null;
      render();
      return;
    }

    try {
      const user = await oauthSignin(href);
      if (user === null) {
        return;
      }
      signin(user);
    } catch (e) {
      refuseProvider(e);
    }
  }

  /** shows why a provider's button failed: the buttons are on every tab of the form, but not on the token and Telegram steps */
  function refuseProvider(e: unknown) {
    if (!closingDisabled()) {
      reason = e;
      render();
    }
  }

  function handleProviderChange(evt: Event) {
    const value = (evt.currentTarget as HTMLInputElement).value;
    formView = value;
    view = value;
    stay = false;
    reason = null;
    render();
  }

  /**
   * Signs in as soon as the field holds a whole token, the way the subscription form does. Text
   * that is not one yet is left alone, since it may still be typed, and the submit button
   * reports it.
   */
  async function handleTokenInput(evt: Event) {
    const value = (evt.currentTarget as HTMLTextAreaElement).value.trim();

    if (byEmail.confirming()) {
      return;
    }
    reason = null;

    if (!isCompleteToken(value)) {
      render();
      return;
    }

    const invalid = getTokenInvalidReason(value);
    if (invalid) {
      reason = invalid;
      render();
      return;
    }

    loading = true;
    render();
    try {
      await byEmail.confirm(value);
    } catch (e) {
      refuse('token', e);
    }
    loading = false;
    render();
  }

  async function handleSubmit(evt: SubmitEvent) {
    const data = new FormData(evt.target as HTMLFormElement);

    evt.preventDefault();
    if (loading) {
      return;
    }
    // the fields are disabled while the form is sent, and a disabled field drops the focus: the
    // button takes it, so the reader is still in the form when it answers
    const sent = evt.target as HTMLFormElement;
    if (sent.contains(sent.ownerDocument.activeElement)) {
      sent.querySelector<HTMLElement>('.auth-submit')?.focus();
    }
    loading = true;
    reason = null;
    render();

    const from = view;
    try {
      switch (from) {
        case 'anonymous': {
          // the field is trimmed on blur, which pressing Enter skips, and the server refuses a
          // space at either end
          const name = (data.get('username') as string).trim();
          const user = await anonymousSignin(name, stay);
          signin(user);
          break;
        }
        case 'email': {
          const address = data.get('email') as string;
          const name = (data.get('username') as string).trim();
          await byEmail.send(address, name, stay);
          view = 'token';
          // of a provider's button pressed meanwhile
          reason = null;
          break;
        }
        case 'token': {
          const value = (data.get('token') as string).trim();
          const invalid = getTokenInvalidReason(value);
          if (invalid) {
            reason = invalid;
            break;
          }
          await byEmail.confirm(value);
          break;
        }
        default:
          // the Telegram step submits through its own button, which keeps the form from sending
          break;
      }
    } catch (e) {
      refuse(from, e);
    }

    loading = false;
    render();
  }

  async function handleTelegramSubmit(evt: Event) {
    evt.preventDefault();
    loading = true;
    reason = null;
    render();

    try {
      const user = await verifyTelegramSignin(telegramParams.token);
      signin(user);
    } catch (e) {
      refuse('telegram', e);
    }
    loading = false;
    render();
  }

  return {
    /** draws the form again, for the OAuth icons of the theme */
    update() {
      render();
    },
    destroy() {
      if (destroyed) {
        return;
      }
      byEmail.watchLink(false);
      dropdown?.close();
      dropdown = null;
      destroyed = true;
    },
  };
}

/** The row above the token and Telegram steps: back to the form, and the cross that closes the dropdown. */
function backRow(onBack: () => void, onClose: () => void): HTMLElement {
  const back = buttonElement({ className: 'auth-back-button', size: 'xs', kind: 'transparent' });
  back.append(
    svgElement(
      'svg',
      { class: 'auth-back-arrow', width: '14', height: '14', viewBox: '0 0 14 14', fill: 'none', xmlns: SVG_NS },
      [
        svgElement('path', {
          d: 'M8.75 3L5 7.25L9 11',
          stroke: 'currentColor',
          'stroke-width': '2',
          'stroke-linecap': 'round',
          'stroke-linejoin': 'round',
        }),
      ],
    ),
    intl.formatMessage(messages.back),
  );
  back.addEventListener('click', (evt) => {
    evt.preventDefault();
    onBack();
  });
  const close = element('button', { class: 'auth-close-button', title: intl.formatMessage(messages.close) }, [
    crossIcon(),
  ]);
  close.addEventListener('click', (evt) => {
    evt.preventDefault();
    onClose();
  });
  return element('div', { class: 'auth-row' }, [element('div', { class: 'auth-back' }, [back]), close]);
}
