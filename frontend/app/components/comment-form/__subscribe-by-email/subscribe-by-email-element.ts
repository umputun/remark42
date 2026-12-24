// The email subscription in plain TypeScript: a dropdown whose form asks for an address, then for
// the token the email carries, and shows the subscription with a way to end it.
//
// The link in the email confirms the subscription from another tab or another device. While the form
// waits for the token, state/email-confirmation.ts asks whether that has happened and keeps asking
// after the panel goes, as a reply form does once the reply is sent; the form follows the reader's
// state. After an unsubscribe the form asks itself, as confirmation-watch.ts does.

import {
  emailConfirmationForSubscribe,
  emailVerificationForSubscribe,
  getEmailSubscription,
  unsubscribeFromEmailUpdates,
} from '../../../common/api.ts';
import { element, FOCUSABLE, focusLost, placeChildren, setUnavailable } from '../../../common/dom.ts';
import { isJwtExpired } from '../../../common/fetcher-core.ts';
import { defineMessages, intl } from '../../../common/intl.ts';
import { awaitConfirmation } from '../../../state/email-confirmation.ts';
import { setUserSubscribed } from '../../../state/user.ts';
import { extractErrorMessageFromResponse } from '../../../utils/errorUtils.ts';
import { getPersistedEmail, isCompleteToken } from '../../auth/auth.utils.ts';
import { buttonElement } from '../../button/button-element.ts';
import { inputElement } from '../../input/input-element.ts';
import { preloaderElement } from '../../preloader-element.ts';
import { textareaElement } from '../../textarea-element.ts';
import { subscriptionDropdown } from '../subscription-dropdown.ts';
import { watchConfirmation } from './confirmation-watch.ts';
import type { User } from '../../../common/types.ts';
import type { DropdownControl } from '../../dropdown/dropdown-element.ts';

export const EMAIL = /[^@]+@[^.]+\..+/;

type Step = 'email' | 'token' | 'subscribed' | 'unsubscribed';

/**
 * @param root  an empty div; its attributes and children are this component's
 * @param initial  the reader; only a registered one can subscribe
 */
export function mountSubscribeByEmail(root: HTMLElement, initial: User | null) {
  const labels = {
    title: intl.formatMessage(messages.email),
    buttonTitle: intl.formatMessage(messages.subscribeByEmail),
    onlyRegistered: intl.formatMessage(messages.onlyRegisteredUsers),
  };
  return subscriptionDropdown(root, initial, labels, emailForm);
}

/**
 * The form inside the open dropdown. It starts on the subscription when the reader has one.
 *
 * @param slot  the element whose children the form sets
 */
function emailForm(slot: HTMLElement, initial: User | null, control: DropdownControl) {
  let user = initial;
  let step: Step = user?.email_subscription ? 'subscribed' : 'email';
  let token = '';
  let address = getPersistedEmail();
  let loading = false;
  let error: string | null = null;
  let justSubscribed = false;
  let destroyed = false;
  let stopWatching: (() => void) | null = null;

  const form = element('form', { class: 'subscribe-by-email' });
  form.addEventListener('submit', (evt) => {
    evt.preventDefault();
    void send();
  });

  const say = (name: keyof typeof messages) => intl.formatMessage(messages[name]);

  const title = element('div', { class: 'subscribe-by-email-title' }, [say('subscribeToReplies')]);
  const description = element('div', { class: 'subscribe-by-email-description' }, [
    say('subscribeToRepliesDescription'),
  ]);
  const addressField = inputElement({}, { autofocus: true, placeholder: say('email') });
  addressField.addEventListener('input', (evt) => {
    evt.preventDefault();
    error = null;
    address = addressField.value;
    render();
  });

  const back = buttonElement({ kind: 'link' });
  back.textContent = say('back');
  back.setAttribute('role', 'button');
  back.tabIndex = 0;
  back.addEventListener('click', toEmailStep);
  back.addEventListener('keypress', (evt) => {
    if (evt.key === ' ' || evt.key === 'Enter') {
      evt.preventDefault();
      toEmailStep();
    }
  });
  const tokenField = textareaElement(
    { class: 'subscribe-by-email-token-input', placeholder: say('token'), autofocus: true },
    { onInput: onToken, controlled: true },
  );

  const errorBox = element('div', { class: 'subscribe-by-email-error', role: 'alert' });
  const submit = buttonElement({
    kind: 'primary',
    size: 'large',
    className: 'subscribe-by-email-button',
    type: 'submit',
  });
  const preloader = preloaderElement('subscribe-by-email-preloader');
  const submitLabel = document.createTextNode('');

  const subscribedText = document.createTextNode('');
  const unsubscribe = buttonElement({ kind: 'primary', size: 'middle', className: 'subscribe-by-email-button' });
  unsubscribe.textContent = say('unsubscribe');
  unsubscribe.addEventListener('click', () => void leave());
  const subscribedBox = element('div', { class: 'subscribe-by-email-subscribed' }, [subscribedText, unsubscribe]);

  const close = buttonElement({ kind: 'primary', size: 'middle', className: 'subscribe-by-email-button' });
  close.textContent = say('close');
  close.addEventListener('click', () => control.close());
  const unsubscribedBox = element('div', { class: 'subscribe-by-email-unsubscribed' }, [
    say('haveUnsubscribed'),
    close,
  ]);

  let watchedStep: Step | undefined;
  /** the text last passed to the token field, null while it is off the page */
  let drawnToken: string | null = null;
  render();

  /**
   * draws the step, and when the control that had the focus went with the step it left, a sent address
   * or a token checked, gives the focus to the field of the step that came, or to its first control
   */
  function render() {
    const doc = slot.ownerDocument;
    const held = slot.contains(doc.activeElement);
    draw();
    if (held && focusLost(doc)) {
      (slot.querySelector<HTMLElement>('input, textarea') ?? slot.querySelector<HTMLElement>(FOCUSABLE))?.focus();
    }
  }

  function draw() {
    if (destroyed) {
      return;
    }

    // a click elsewhere on the page while the reader is in the mailbox would otherwise drop the token step
    control.keepOpen(step === 'token');
    if (step !== watchedStep) {
      watchedStep = step;
      watch();
    }

    if (step === 'subscribed') {
      subscribedText.data = say(justSubscribed ? 'haveSubscribed' : 'subscribed');
      placeChildren(slot, [subscribedBox]);
      drawnToken = null;
      return;
    }
    if (step === 'unsubscribed') {
      placeChildren(slot, [unsubscribedBox]);
      drawnToken = null;
      return;
    }

    const children: Node[] = [];
    if (step === 'email') {
      if (addressField.value !== address) {
        addressField.value = address;
      }
      addressField.readOnly = loading;
      children.push(title, description, addressField);
    } else {
      tokenField.textarea.readOnly = loading;
      children.push(back, tokenField.textarea);
    }
    if (error !== null) {
      errorBox.textContent = error;
      children.push(errorBox);
    }
    submitLabel.data = say(step === 'email' ? 'submit' : 'subscribe');
    placeChildren(submit, [loading ? preloader : submitLabel]);
    // an address that is not one leaves nothing to press; while it is sent the button keeps the focus
    submit.disabled = !EMAIL.test(address);
    setUnavailable(submit, loading);
    children.push(submit);
    placeChildren(form, children);
    placeChildren(slot, [form]);
    // measured only when its text changes, so a height the reader dragged
    // survives a redraw of the comment form
    if (step !== 'token') {
      drawnToken = null;
    } else if (token !== drawnToken) {
      drawnToken = token;
      tokenField.setValue(token);
    }
  }

  /**
   * shows the subscription. The step goes first: the change of the reader draws the form through update(), which
   * takes a subscription that comes while the form still asks for one to be new
   *
   * @param isNew  the reader has just made it, and did not have it before
   */
  function showSubscription(isNew: boolean) {
    justSubscribed = isNew;
    step = 'subscribed';
    setUserSubscribed('email', true);
  }

  // asks the server whether the link in the email has confirmed the subscription: once on the
  // address step, and while the form waits for the token or has just unsubscribed, on each return
  // to the page and every few seconds until the token in the email expires
  function watch() {
    stopWatching?.();
    stopWatching = null;
    if (step === 'subscribed') {
      return;
    }
    const watching = step;
    const confirmed = () => {
      if (destroyed) {
        return;
      }
      showSubscription(watching !== 'email');
      render();
    };

    if (watching === 'email') {
      // once, for a subscription made in another tab since the page loaded
      let active = true;
      if (!document.hidden) {
        void getEmailSubscription()
          .catch(() => null)
          .then((subscription) => {
            if (active && subscription?.address && subscription.user.id === user?.id) {
              confirmed();
            }
          });
      }
      stopWatching = () => {
        active = false;
      };
      return;
    }
    // the token step waits for one address; a link to an earlier, perhaps mistyped one does not end
    // it, and pasting this step's token still replaces that address. The wait outlives the panel, as
    // a reply form goes once the reply is sent, and the reader's state brings the subscription back here
    if (watching === 'token') {
      return;
    }
    stopWatching = watchConfirmation(() => user?.id, () => true, confirmed);
  }

  async function send(currentToken: string = token) {
    if (loading) {
      return;
    }
    const sending = step;
    loading = true;
    error = null;
    render();
    try {
      if (sending === 'email') {
        let verification;
        let isNew = true;
        try {
          verification = await emailVerificationForSubscribe(address);
        } catch (err) {
          // the status says the address is subscribed already; the code only picks the message
          if ((err as { status?: number }).status !== 409) {
            throw err;
          }
          verification = { address, updated: true };
          isNew = false;
        }
        if (verification.updated) {
          showSubscription(isNew);
        } else {
          token = '';
          step = 'token';
          // started here and not when the step is drawn: a panel closed before the answer came draws
          // nothing, and the reader may still open the link
          awaitConfirmation(address);
        }
      } else if (sending === 'token') {
        await emailConfirmationForSubscribe(currentToken);
        showSubscription(true);
      }
    } catch (err) {
      error = extractErrorMessageFromResponse(err, intl);
    } finally {
      loading = false;
      render();
    }
  }

  function onToken(evt: Event) {
    evt.preventDefault();
    const value = tokenField.textarea.value;
    error = null;
    // a token still being pasted or typed is not sent, the server would refuse it
    const pasted = value.trim();
    try {
      if (pasted.length > 0 && isJwtExpired(pasted)) {
        error = intl.formatMessage(messages.expiredToken);
      } else if (isCompleteToken(pasted)) {
        void send(pasted);
      }
    } catch {
      // a text that is no token at all waits for the reader to finish it
    }
    token = value;
    render();
  }

  function toEmailStep() {
    error = null;
    step = 'email';
    render();
  }

  async function leave() {
    loading = true;
    render();
    try {
      await unsubscribeFromEmailUpdates();
      setUserSubscribed('email', false);
      step = 'unsubscribed';
    } catch (err) {
      error = extractErrorMessageFromResponse(err, intl);
    } finally {
      loading = false;
      render();
    }
  }

  return {
    update(next: User | null) {
      user = next;
      // the link in an email confirmed a subscription meanwhile, the one this step waits for or one the
      // box under a comment asked for
      if ((step === 'token' || step === 'email') && user?.email_subscription) {
        justSubscribed = true;
        step = 'subscribed';
      }
      render();
    },
    destroy() {
      destroyed = true;
      stopWatching?.();
      stopWatching = null;
      control.keepOpen(false);
    },
  };
}

export const messages = defineMessages({
  token: {
    id: 'subscribeByEmail.token',
    defaultMessage: 'Paste the token from the email, or click the link in it',
  },
  expiredToken: {
    id: 'token.expired',
    defaultMessage: 'Token is expired',
  },
  haveSubscribed: {
    id: 'subscribeByEmail.have-been-subscribed',
    defaultMessage: 'You have subscribed to email updates',
  },
  subscribed: {
    id: 'subscribeByEmail.subscribed',
    defaultMessage: 'You are subscribed to email updates',
  },
  submit: {
    id: 'subscribeByEmail.submit',
    defaultMessage: 'Submit',
  },
  subscribe: {
    id: 'subscribeByEmail.subscribe',
    defaultMessage: 'Subscribe',
  },
  subscribeByEmail: {
    id: 'subscribeByEmail.subscribe-by-email',
    defaultMessage: 'Subscribe by email',
  },
  onlyRegisteredUsers: {
    id: 'subscribeByEmail.only-registered-users',
    defaultMessage: 'Only available to registered users',
  },
  email: {
    id: 'subscribeByEmail.email',
    defaultMessage: 'Email',
  },
  subscribeToReplies: {
    id: 'subscribeByEmail.subscribe-to-replies',
    defaultMessage: 'Email subscription to replies',
  },
  subscribeToRepliesDescription: {
    id: 'subscribeByEmail.subscribe-to-replies-description',
    defaultMessage: 'Get an email about every reply to your comments on this site and to the discussions under them.',
  },
  back: {
    id: 'subscribeByEmail.back',
    defaultMessage: 'Back',
  },
  unsubscribe: {
    id: 'subscribeByEmail.unsubscribe',
    defaultMessage: 'Unsubscribe',
  },
  haveUnsubscribed: {
    id: 'subscribeByEmail.have-been-unsubscribed',
    defaultMessage: 'You have unsubscribed from email updates',
  },
  close: {
    id: 'subscribeByEmail.close',
    defaultMessage: 'Close',
  },
});
