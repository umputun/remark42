// The sign-in button and its dropdown in plain TypeScript: the OAuth buttons, the anonymous and
// email forms with their tabs, the token step and the Telegram step. mountSignIn fills an element
// the caller owns; update() redraws it in place and destroy() stops every timer and listener.
//
// The dropdown and the form inside it are built when the dropdown opens and dropped when it
// closes, and the token and Telegram steps each time they are entered; within one of them every
// node stays, so a field keeps its focus and caret.

import { getSignedInUser, getUser } from '../../common/api.ts';
import { element, placeChildren, setUnavailable, SVG_NS, svgElement } from '../../common/dom.ts';
import { readXsrfToken, XSRF_COOKIE } from '../../common/fetcher.ts';
import { intl } from '../../common/intl.ts';
import { signin } from '../../state/user.ts';
import { takeSigninFirst } from '../../state/waiting-signins.ts';
import { RequestError } from '../../utils/errorUtils.ts';
import { parseMessage, updateIframeHeight } from '../../utils/post-message.ts';
import { arrowIcon, crossIcon } from '../icons.ts';
import { inputElement } from '../input/input-element.ts';
import { spinnerElement } from '../spinner/spinner-element.ts';
import { telegramLink } from '../telegram/telegram-link-element.ts';
import { textareaElement } from '../textarea-element.ts';
import { buttonClassName, buttonElement, suffixElement } from './components/button-element.ts';
import { oauthList } from './components/oauth-list.ts';
import {
  anonymousSignin,
  emailSignin,
  getTelegramSigninParams,
  verifyEmailSignin,
  verifyTelegramSignin,
} from './auth.api.ts';
import { messages } from './auth.messages.ts';
import { signInErrorText } from './sign-in-error.ts';
import { prepareHandoff } from './auth.handoff.ts';
import {
  getProviders,
  getTokenInvalidReason,
  isCompleteToken,
  persistEmail,
  tokenStaysSignedIn,
} from './auth.utils.ts';
import { oauthSignin } from './oauth-signin.ts';
import { sha1Hex } from '../../common/sha1.ts';
import type { User } from '../../common/types.ts';

const USERNAME_PATTERN = String.raw`\s*[\p{L}\d_.\-][\p{L}\d _.\-]{1,62}[\p{L}\d_.\-]\s*`;
const EMAIL_USERNAME_PATTERN = String.raw`\s*[\p{L}\d_\-][\p{L}\d _\-]{1,62}[\p{L}\d_\-]\s*`;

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
  let telegramParams: { bot: string; token: string } | null = null;
  let sentTo = '';
  // whether the reader ticked "Stay signed in" on the form. It starts clear on every tab and every
  // opening, and nothing stores it. The token step reads the choice from the token instead
  let stay = false;
  let verifying = false;
  let signedIn = false;
  let destroyed = false;

  root.className = 'auth';
  const toggle = buttonElement({ className: 'auth-button' });
  toggle.append(intl.formatMessage(messages.signin), suffixElement(arrowIcon()));
  toggle.addEventListener('click', (evt) => {
    evt.preventDefault();
    setShown(!shown, evt);
  });
  root.append(toggle);

  let dropdown: ReturnType<typeof openDropdown> | null = null;
  /** stops watching the cookie on the token step */
  let stopWatching: (() => void) | null = null;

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

  /** the text of the error to show, if any, in the language of the widget as it is now */
  function errorText() {
    return reason === null ? null : signInErrorText(reason, intl);
  }

  /** The dropdown with the parts that stay while it is open; the steps come and go inside it. */
  function openDropdown(cause?: Event) {
    const box = element('div', { class: 'auth-dropdown' });
    const noProviders = element('div', { class: 'auth-error' }, [intl.formatMessage(messages.noProviders)]);
    const form = element('form', { class: 'auth-form' });
    form.addEventListener('submit', handleSubmit);

    const oauthTitle = element('h5', { class: 'auth-form-title' }, [intl.formatMessage(messages.oauthSource)]);
    const oauth = oauthList(oauthProviders, handleOauthClick);
    if (oauthProviders.length > 0) {
      // ready before the click, which has to open the sign-in window at once
      prepareHandoff();
    }
    const divider = element('div', {
      class: 'auth-divider',
      title: intl.formatMessage(messages.or),
    });
    const formTitle = element('h5', { class: 'auth-form-title' }, [formProviders[0] ?? '']);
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

    const error = element('div', { class: 'auth-error' });
    const submit = buttonElement({ className: 'auth-submit' });
    submit.type = 'submit';
    const submitLabel = document.createTextNode(intl.formatMessage(messages.submit));
    const spinner = spinnerElement();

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

    let token: { row: HTMLElement; field: ReturnType<typeof textareaElement>; measured: boolean } | null = null;
    let telegram: ReturnType<typeof telegramLink> | null = null;
    let measured = false;

    function makeBackRow() {
      const back = buttonElement({ className: 'auth-back-button', size: 'xs', kind: 'transparent' });
      back.append(
        svgElement(
          'svg',
          {
            class: 'auth-back-arrow',
            width: '14',
            height: '14',
            viewBox: '0 0 14 14',
            fill: 'none',
            xmlns: SVG_NS,
          },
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
        if (view === 'token') {
          // the email step, whichever tab the reader came from
          formView = 'email';
          view = 'email';
          reason = null;
        } else {
          resetView();
        }
        render();
      });
      const close = element('button', { class: 'auth-close-button', title: intl.formatMessage(messages.close) }, [
        crossIcon(),
      ]);
      close.addEventListener('click', (evt) => {
        evt.preventDefault();
        resetView();
        setShown(false);
      });
      const row = element('div', { class: 'auth-row' }, [element('div', { class: 'auth-back' }, [back]), close]);
      return { row };
    }

    /** the back and close row of the token or Telegram step */
    let backParts: ReturnType<typeof makeBackRow> | null = null;

    function draw() {
      const message = errorText();
      const hasOAuth = oauthProviders.length > 0;
      const hasForm = formProviders.length > 0;

      placeChildren(box, !hasOAuth && !hasForm ? [noProviders, form] : [form]);

      const stepWithBack = (view === 'telegram' && telegramParams !== null) || view === 'token';
      if (stepWithBack && !backParts) {
        backParts = makeBackRow();
      } else if (!stepWithBack) {
        backParts = null;
      }

      if (view === 'token' && !token) {
        const field = textareaElement(
          {
            name: 'token',
            class: 'auth-token-textarea input',
            placeholder: intl.formatMessage(messages.token),
            disabled: false,
          },
          { onInput: handleTokenInput },
        );
        token = {
          row: element('div', { class: 'auth-row' }, [field.textarea]),
          field,
          measured: false,
        };
      } else if (view !== 'token') {
        token = null;
      }

      if (view === 'telegram' && telegramParams !== null) {
        const props = { ...telegramParams, errorMessage: message, onSubmit: handleTelegramSubmit };
        if (telegram) {
          telegram.update(props);
        } else {
          telegram = telegramLink(props);
        }
      } else {
        telegram = null;
      }

      error.textContent = message ?? '';
      // the button keeps the focus while the form is sent, and handleSubmit ignores a second press
      setUnavailable(submit, loading);
      placeChildren(submit, [loading ? spinner : submitLabel]);
      const footer = message ? [error, submit] : [submit];

      let children: Node[];
      if (telegram && backParts) {
        children = [backParts.row, ...telegram.nodes()];
      } else if (token && backParts) {
        token.field.textarea.readOnly = loading;
        children = [backParts.row, token.row, ...footer];
      } else {
        children = [];
        if (hasOAuth) {
          oauth.update();
          children.push(oauthTitle, oauth.root);
          // with a form below, its footer shows the error
          if (message && !hasForm) {
            children.push(error);
          }
        }
        if (hasOAuth && hasForm) {
          children.push(divider);
        }
        if (hasForm) {
          if (formProviders.length === 1) {
            children.push(formTitle);
          } else {
            for (const { provider, radio } of radios) {
              radio.checked = provider === view;
            }
            children.push(tabs);
          }
          const emailStep = view === 'email';
          nameField.pattern = emailStep ? EMAIL_USERNAME_PATTERN : USERNAME_PATTERN;
          nameField.title = intl.formatMessage(
            emailStep ? messages.emailUsernameRestriction : messages.usernameRestriction,
          );
          nameField.disabled = loading;
          if (nameField.value !== username) {
            nameField.value = username;
          }
          children.push(nameRow);
          if (emailStep) {
            emailField.disabled = loading;
            if (emailField.value !== email) {
              emailField.value = email;
            }
            children.push(emailRow);
          }
          stayBox.checked = stay;
          stayBox.disabled = loading;
          children.push(stayRow, ...footer);
        }
      }
      placeChildren(form, children);

      // once, when the field is new: its input listener measures it after that, and a redraw for
      // anything else leaves the height the reader dragged it to
      if (token && !token.measured) {
        token.measured = true;
        token.field.resize();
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

    watchToken(view === 'token');
  }

  /**
   * The link in the email signs the browser in on a page of its own, and this frame shares that
   * page's cookies wherever the browser lets it. A new XSRF cookie is the sign it happened:
   * reading the cookie costs no request, so the user is loaded only once it has changed. A browser
   * keeps a hidden tab's timers slow, so the check also runs when the reader comes back to it. That
   * page also tells the open tabs, and then the user is loaded whatever the cookie reads: a browser
   * may show it to this frame a little later.
   */
  function watchToken(on: boolean) {
    if (!on) {
      stopWatching?.();
      stopWatching = null;
      return;
    }
    if (stopWatching) {
      return;
    }

    let seen = readXsrfToken(XSRF_COOKIE);

    /** says whether it signed the reader in, which a check that finds that done already did not */
    async function check(told: boolean): Promise<boolean> {
      const current = readXsrfToken(XSRF_COOKIE);

      if (verifying || signedIn || (!told && (!current || current === seen))) {
        return false;
      }

      const previous = seen;
      // a cookie that does not lead to a user is not looked at again
      seen = current;
      verifying = true;

      try {
        const user = await getSignedInUser();
        signedIn = true;
        // the link in the email signed in the account of the address typed here; a session from
        // another tab is another account, and the address is not kept for it
        if (sentTo && user.id === `email_${sha1Hex(sentTo)}`) {
          persistEmail(sentTo);
        }
        signin(user);
        return true;
      } catch (e) {
        // a refusal is the answer for this cookie, and the token from the email still works. A
        // request that did not get through, on the network or at the rate limit, is made again on
        // the next check
        if (!(e instanceof RequestError && (e.code === 401 || e.code === 403))) {
          seen = previous;
        }
        return false;
      } finally {
        verifying = false;
      }
    }

    /** the check under way, which a notice waits for instead of making a second one beside it */
    let checking: Promise<boolean> | null = null;
    const run = (told: boolean) => {
      checking ??= check(told).finally(() => {
        checking = null;
      });
      return checking;
    };
    const look = () => {
      run(false);
    };

    const timer = setInterval(look, 1000);
    document.addEventListener('visibilitychange', look);
    window.addEventListener('focus', look);
    const stopTaking = takeSigninFirst(() => run(true));
    stopWatching = () => {
      clearInterval(timer);
      document.removeEventListener('visibilitychange', look);
      window.removeEventListener('focus', look);
      stopTaking();
    };
  }

  async function handleOauthClick(evt: MouseEvent) {
    evt.preventDefault();
    const { href, dataset } = evt.currentTarget as HTMLAnchorElement;

    if (dataset.providerName?.toLowerCase() === 'telegram') {
      try {
        telegramParams = await getTelegramSigninParams();
      } catch (e) {
        reason = e;
        render();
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
   * A confirmation token signs in once, so a second request with the same one is refused, and
   * the events that can ask twice come before the form is disabled.
   */
  async function verifyToken(value: string) {
    if (verifying || signedIn) {
      return;
    }
    verifying = true;

    try {
      let user: User | null;
      try {
        user = await verifyEmailSignin(value, tokenStaysSignedIn(value));
        persistEmail(sentTo);
      } catch (e) {
        // a token refused as used may be the one that signed this browser in: its first request
        // went through and the user was not loaded after it. The session is what tells. It can
        // also belong to another account signed in from another tab, so the address typed here
        // is not kept for it
        user = await getUser();
        if (user === null) {
          throw e;
        }
      }
      signedIn = true;
      signin(user);
    } finally {
      verifying = false;
    }
  }

  /**
   * Signs in as soon as the field holds a whole token, the way the subscription form does. Text
   * that is not one yet is left alone, since it may still be typed, and the submit button
   * reports it.
   */
  async function handleTokenInput(evt: Event) {
    const value = (evt.currentTarget as HTMLTextAreaElement).value.trim();

    if (verifying) {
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
      await verifyToken(value);
    } catch (e) {
      reason = e;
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

    try {
      switch (view) {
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
          sentTo = address;
          await emailSignin(address, name, stay);
          view = 'token';
          break;
        }
        case 'token': {
          const value = (data.get('token') as string).trim();
          const invalid = getTokenInvalidReason(value);
          if (invalid) {
            reason = invalid;
            break;
          }
          await verifyToken(value);
          break;
        }
        default:
          // the Telegram step submits through its own button, which keeps the form from sending
          break;
      }
    } catch (e) {
      reason = e;
    }

    loading = false;
    render();
  }

  async function handleTelegramSubmit(evt: Event) {
    evt.preventDefault();
    loading = true;
    reason = null;
    render();

    if (telegramParams === null) {
      try {
        telegramParams = await getTelegramSigninParams();
      } catch (e) {
        reason = e;
        render();
        return;
      }
    }

    try {
      const user = await verifyTelegramSignin(telegramParams.token);
      signin(user);
    } catch (e) {
      reason = e;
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
      watchToken(false);
      dropdown?.close();
      dropdown = null;
      destroyed = true;
    },
  };
}
