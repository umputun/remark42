// The box under the comment a reader has just posted that offers a subscription to replies: an
// address field, or one button for a reader signed in by email whose address this browser holds,
// and a way to Telegram where the site has it. Then "check your inbox", which notices the link in
// the email being opened, and the subscription once it is there.
//
// The comment it sits under can be drawn anew, so where the box is, and the address typed, are kept
// here by the comment's id and survive that. The watch for the link in the email outlives the box:
// a reader who closes it, or posts again, and then opens the link is still marked subscribed.

import { emailVerificationForSubscribe, telegramCurrentSubscribtion, telegramSubscribe } from '../../common/api.ts';
import { element, placeChildren, SVG_NS, svgElement } from '../../common/dom.ts';
import { defineMessages, intl } from '../../common/intl.ts';
import { replyChannels } from '../../common/reply-channels.ts';
import type { User } from '../../common/types.ts';
import { awaitConfirmation } from '../../state/email-confirmation.ts';
import { setUserSubscribed } from '../../state/user.ts';
import { extractErrorMessageFromResponse } from '../../utils/errorUtils.ts';
import { signInAddress } from '../auth/auth.utils.ts';
import { buttonElement } from '../button/button-element.ts';
import { EMAIL, messages as emailMessages } from '../comment-form/__subscribe-by-email/subscribe-by-email-element.ts';
import { inputElement } from '../input/input-element.ts';
import { preloaderElement } from '../preloader-element.ts';
import { telegramLink } from '../telegram/telegram-link-element.ts';

type Step = 'offer' | 'telegram' | 'sent' | 'done';

interface Kept {
  /** the comment the box is under */
  id: string;
  step: Step;
  address: string;
  /** the reader chose to type an address in place of the one this browser holds */
  typing: boolean;
  /** the channel the reader subscribed by, once done */
  channel: 'email' | 'telegram';
}

let kept: Kept | null = null;

/** how long the server keeps a Telegram subscription link, see telegramSubscribeCtrl in the backend */
const TELEGRAM_LINK_LIFETIME = 10 * 60 * 1000;

export interface SubscriptionOfferProps {
  /** the comment the box is under */
  id: string;
  user: User | null;
}

interface SubscriptionOfferHandlers {
  /** the cross: the box goes until the reader posts again; `keyboard` when it was pressed from the keyboard */
  onClose: (keyboard: boolean) => void;
  /** "Don't ask again", with `keyboard` as for the cross */
  onDecline: (keyboard: boolean) => void;
}

/** @param root  an empty div; its attributes and children are this component's */
export function mountSubscriptionOffer(
  root: HTMLElement,
  initial: SubscriptionOfferProps,
  { onClose, onDecline }: SubscriptionOfferHandlers,
) {
  let props = initial;
  if (kept?.id !== props.id) {
    kept = { id: props.id, step: 'offer', address: '', typing: false, channel: 'email' };
  }
  const box: Kept = kept;
  // the link to the bot was asked for by the box that was drawn before; this one starts over
  if (box.step === 'telegram') {
    box.step = 'offer';
  }
  /** an email subscription or a Check on its way */
  let loading = false;
  /** the link to the bot on its way */
  let starting = false;
  let error: string | null = null;
  let destroyed = false;
  let telegram: { token: string; bot: string; expires: number } | null = null;
  let link: ReturnType<typeof telegramLink> | null = null;

  const say = (name: keyof typeof messages, values?: Record<string, string>) =>
    intl.formatMessage(messages[name], values) as string;

  root.className = 'subscription-offer';
  root.setAttribute('role', 'group');
  root.setAttribute('aria-label', say('label'));
  root.dataset.testid = 'subscription-offer';
  // how the reader last used the box: a key, or a click with no pointer behind it, as a screen reader
  // makes, hands the keyboard on when a step takes the control away; a mouse or a touch leaves it be
  let byKeyboard = false;
  // keyup as well: a Tab that brings the keyboard in from outside is pressed outside and let go inside
  for (const type of ['keydown', 'keyup']) {
    root.addEventListener(type, () => {
      byKeyboard = true;
    }, true);
  }
  root.addEventListener('pointerdown', () => {
    byKeyboard = false;
  }, true);
  root.addEventListener('click', (evt) => {
    byKeyboard = evt.detail === 0;
  }, true);

  const close = element('button', { class: 'subscription-offer-close', type: 'button', title: say('notNow') }, [
    svgElement('svg', { width: '12', height: '12', viewBox: '0 0 12 12', xmlns: SVG_NS, 'aria-hidden': 'true' }, [
      svgElement('path', {
        d: 'M1 1l10 10M11 1L1 11',
        stroke: 'currentColor',
        'stroke-width': '1.6',
        'stroke-linecap': 'round',
      }),
    ]),
  ]);
  close.setAttribute('aria-label', say('notNow'));
  close.addEventListener('click', () => onClose(byKeyboard));

  const title = element('div', { class: 'subscription-offer-title' });
  const text = element('div', { class: 'subscription-offer-text' });
  // a screen reader reads the title and the text again whenever a step changes them
  const state = element('div', { 'aria-live': 'polite', 'aria-atomic': 'true' }, [title, text]);

  const form = element('form', { class: 'subscription-offer-row' });
  form.addEventListener('submit', (evt) => {
    evt.preventDefault();
    void subscribeByEmail();
  });
  const addressField = inputElement(
    { className: 'subscription-offer-address', type: 'email' },
    { placeholder: intl.formatMessage(emailMessages.email), autocomplete: 'email' },
  );
  addressField.setAttribute('aria-label', intl.formatMessage(emailMessages.email));
  addressField.addEventListener('input', () => {
    box.address = addressField.value;
    error = null;
    render();
  });
  const notify = buttonElement({
    kind: 'primary',
    size: 'large',
    className: 'subscription-offer-button',
    type: 'submit',
  });
  const notifyLabel = document.createTextNode('');
  const preloader = preloaderElement('subscription-offer-preloader');
  const otherAddress = buttonElement({ kind: 'link' });
  otherAddress.textContent = say('otherAddress');
  otherAddress.addEventListener('click', () => {
    box.typing = true;
    box.address = '';
    render();
    addressField.focus();
  });

  const toTelegram = buttonElement({ kind: 'link' });
  const telegramChoice = intl.formatMessage(messages.orTelegram, {
    telegram: (chunk: string) => {
      toTelegram.textContent = chunk;
      return toTelegram;
    },
  });
  const orTelegram = element(
    'span',
    {},
    (Array.isArray(telegramChoice) ? telegramChoice : [telegramChoice]).map((part) =>
      part instanceof Node ? part : String(part)
    ),
  );
  toTelegram.addEventListener('click', () => void openTelegram());
  const startTelegram = buttonElement({ kind: 'primary', size: 'large', className: 'subscription-offer-button' });
  const startLabel = document.createTextNode(say('startTelegram'));
  startTelegram.append(startLabel);
  startTelegram.addEventListener('click', () => void openTelegram());
  const telegramRow = element('div', { class: 'subscription-offer-row' });
  const telegramBox = element('div', { class: 'subscription-offer-telegram' });

  const back = buttonElement({ kind: 'link' });
  back.textContent = intl.formatMessage(emailMessages.back);
  back.addEventListener('click', () => {
    // a Check or a new link on its way finishes first, so nothing is left waiting behind the offer
    if (loading || starting) {
      return;
    }
    error = null;
    telegram = null;
    link = null;
    goTo('offer');
  });
  const changeAddress = buttonElement({ kind: 'link' });
  changeAddress.textContent = say('changeAddress');
  changeAddress.addEventListener('click', () => {
    box.typing = true;
    goTo('offer');
  });

  const decline = buttonElement({ kind: 'link', className: 'subscription-offer-decline' });
  decline.textContent = say('decline');
  decline.addEventListener('click', () => onDecline(byKeyboard));
  const more = element('div', { class: 'subscription-offer-more' });
  const errorBox = element('div', { class: 'subscription-offer-error', role: 'alert' });

  render();

  /** writes a text of the live region only when it changes, so a redraw the reader did not see is not read out */
  function setText(el: HTMLElement, value: string) {
    if (el.textContent !== value) {
      el.textContent = value;
    }
  }

  function goTo(step: Step) {
    box.step = step;
    render();
  }

  function render() {
    if (destroyed) {
      return;
    }
    // only the keyboard is handed on: a click leaves the focus where the browser puts it, and no ring shows
    const hadFocus = byKeyboard && root.contains(root.ownerDocument.activeElement);
    draw();
    if (hadFocus && !root.hidden && !root.contains(root.ownerDocument.activeElement)) {
      nextControl().focus();
    }
  }

  /**
   * where the keyboard goes when a step took away the control it was on: to what the reader does next in the
   * step now shown, or to the cross where the step only says something
   */
  function nextControl(): HTMLElement {
    if (box.step === 'offer') {
      if (!replyChannels().email) {
        return startTelegram;
      }
      return addressField.isConnected ? addressField : notify;
    }
    if (box.step === 'telegram') {
      return telegramBox.querySelector<HTMLElement>('a') ?? back;
    }
    if (box.step === 'sent') {
      return changeAddress;
    }
    return close;
  }

  function draw() {
    const { email, telegram: byTelegram } = replyChannels();
    const { user } = props;
    const subscribedBy = (channel: 'email' | 'telegram') =>
      Boolean(channel === 'email' ? user?.email_subscription : user?.telegram_subscription);
    // a subscription made meanwhile in the line under the form, or by the link of an earlier box, ends the offer
    if (box.step !== 'done' && (subscribedBy('email') || subscribedBy('telegram'))) {
      box.channel = subscribedBy('email') ? 'email' : 'telegram';
      box.step = 'done';
    }
    // and once the reader unsubscribes there, the box has nothing true left to say
    root.hidden = box.step === 'done' && !subscribedBy(box.channel);
    if (root.hidden) {
      placeChildren(root, []);
      return;
    }

    const children: Node[] = [close, state];

    if (box.step === 'offer' && email) {
      setText(title, say('emailTitle'));
      setText(text, say('emailText'));
      const known = signInAddress(user);
      const rowParts: Node[] = [];
      if (known && !box.typing) {
        notifyLabel.data = say('notifyAt', { address: known });
        notify.disabled = false;
        rowParts.push(notify, otherAddress);
      } else {
        if (addressField.value !== box.address) {
          addressField.value = box.address;
        }
        addressField.readOnly = loading;
        notifyLabel.data = say('notify');
        // off for an address that cannot be sent, when nothing is pressed; a request on its way leaves
        // the button where the keyboard is, only marked
        notify.disabled = !EMAIL.test(box.address);
        rowParts.push(addressField, notify);
      }
      markBusy(notify, loading);
      placeChildren(notify, [loading ? preloader : notifyLabel]);
      placeChildren(form, rowParts);
      children.push(form);
      if (error !== null) {
        errorBox.textContent = error;
        children.push(errorBox);
      }
      markBusy(toTelegram, loading || starting);
      placeChildren(more, byTelegram ? [orTelegram, ...(starting ? [preloader] : []), decline] : [decline]);
      children.push(more);
    } else if (box.step === 'offer') {
      setText(title, say('telegramTitle'));
      setText(text, say('telegramText'));
      // the button stays where the keyboard is until the link arrives, and the step with the link takes it over
      markBusy(startTelegram, loading || starting);
      placeChildren(startTelegram, [starting ? preloader : startLabel]);
      placeChildren(telegramRow, [startTelegram]);
      children.push(telegramRow);
      if (error !== null) {
        errorBox.textContent = error;
        children.push(errorBox);
      }
      placeChildren(more, [decline]);
      children.push(more);
    } else if (box.step === 'telegram') {
      setText(title, say('telegramTitle'));
      setText(text, say('telegramText'));
      const parts: Node[] = [];
      if (telegram) {
        const linkProps = { bot: telegram.bot, token: telegram.token, errorMessage: error, onSubmit: checkTelegram };
        if (link) {
          link.update(linkProps);
        } else {
          link = telegramLink(linkProps);
        }
        // a Check, or a new link for an expired one, on its way keeps the link and its button, where the keyboard is
        const nodes = link.nodes();
        const check = nodes.find((node): node is HTMLButtonElement => node instanceof HTMLButtonElement);
        if (check) {
          markBusy(check, loading || starting);
        }
        parts.push(...nodes);
      }
      if (loading || starting) {
        parts.push(preloader);
      }
      if (!telegram && error !== null) {
        errorBox.textContent = error;
        parts.push(errorBox);
      }
      placeChildren(telegramBox, parts);
      children.push(telegramBox);
      // the way back to the offer, from where a failed or expired link is asked for again
      markBusy(back, loading || starting);
      placeChildren(more, [back, decline]);
      children.push(more);
    } else if (box.step === 'sent') {
      setText(title, say('sentTitle'));
      setText(text, say('sentText', { address: box.address }));
      placeChildren(more, [changeAddress, decline]);
      children.push(more);
    } else {
      setText(title, say(box.channel === 'email' ? 'doneEmailTitle' : 'doneTelegramTitle'));
      setText(text, say(box.channel === 'email' ? 'doneEmailText' : 'doneTelegramText'));
    }
    placeChildren(root, children);
  }

  function done(channel: 'email' | 'telegram') {
    box.channel = channel;
    box.step = 'done';
    // the state draws the widget again, the box with it
    setUserSubscribed(channel, true);
    render();
  }

  async function subscribeByEmail() {
    const known = signInAddress(props.user);
    const oneClick = Boolean(known) && !box.typing;
    const address = oneClick ? known : box.address.trim();
    // an address the reader signed in with passed the server's own check, which takes a local
    // domain with no dot that the pattern for a typed one refuses
    if ((!oneClick && !EMAIL.test(address)) || loading || starting) {
      return;
    }
    box.address = address;
    loading = true;
    error = null;
    render();
    try {
      let updated: boolean;
      try {
        ({ updated } = await emailVerificationForSubscribe(address));
      } catch (err) {
        // the address is subscribed already; the status says so, whatever the code
        if ((err as { status?: number }).status !== 409) {
          throw err;
        }
        updated = true;
      }
      if (updated) {
        // the reader is subscribed whether or not the box is still there to say so
        setUserSubscribed('email', true);
      } else {
        // the address needs confirming after all, the one this browser holds included
        box.typing = true;
        box.step = 'sent';
        awaitConfirmation(address);
      }
      if (destroyed) {
        return;
      }
      loading = false;
      if (updated) {
        done('email');
      } else {
        render();
      }
    } catch (err) {
      loading = false;
      error = extractErrorMessageFromResponse(err, intl);
      render();
    }
  }

  /** asks for a link to the bot, from the offer or in place of an expired one, and shows it once it is there */
  async function openTelegram() {
    if (loading || starting) {
      return;
    }
    error = null;
    starting = true;
    render();
    // the reader can leave the step meanwhile, by Back from an expired link, and a late answer then changes nothing
    const from = box.step;
    try {
      // counted from before the request, so the link is never used past the server's own deadline
      const expires = Date.now() + TELEGRAM_LINK_LIFETIME;
      const { token, bot } = await telegramSubscribe();
      if (destroyed) {
        return;
      }
      if (box.step !== from) {
        starting = false;
        render();
        return;
      }
      telegram = { token, bot, expires };
      box.step = 'telegram';
    } catch (err) {
      // a 409 means the reader is subscribed already, whatever code picks its message
      const refusal = err as { error?: string; status?: number };
      const subscribed = refusal.error === 'already subscribed' || refusal.status === 409;
      if (subscribed) {
        setUserSubscribed('telegram', true);
      }
      if (destroyed) {
        return;
      }
      if (subscribed) {
        starting = false;
        done('telegram');
        return;
      }
      if (box.step === from) {
        error = extractErrorMessageFromResponse(err, intl);
      }
    }
    starting = false;
    render();
  }

  function checkTelegram() {
    if (!telegram || loading || starting) {
      return;
    }
    // the server has forgotten the link: a new one, which the reader starts the bot with again
    if (Date.now() > telegram.expires) {
      void openTelegram();
      return;
    }
    const { token } = telegram;
    loading = true;
    render();
    telegramCurrentSubscribtion({ token })
      .then(({ updated }) => {
        loading = false;
        error = null;
        if (updated) {
          done('telegram');
        } else {
          render();
        }
      })
      .catch((err) => {
        loading = false;
        error = extractErrorMessageFromResponse(err, intl);
        render();
      });
  }

  return {
    update(next: SubscriptionOfferProps) {
      props = next;
      render();
    },
    destroy() {
      destroyed = true;
    },
  };
}

/** a button whose request is on its way: it keeps the keyboard, which a disabled one drops, and says it is unavailable */
function markBusy(button: HTMLButtonElement, busy: boolean) {
  if (busy) {
    button.setAttribute('aria-disabled', 'true');
  } else {
    button.removeAttribute('aria-disabled');
  }
}

const messages = defineMessages({
  label: {
    id: 'subscriptionOffer.label',
    defaultMessage: 'Reply notifications',
  },
  notNow: {
    id: 'subscriptionOffer.not-now',
    defaultMessage: 'Not now',
  },
  emailTitle: {
    id: 'subscriptionOffer.email-title',
    defaultMessage: 'Get an email when someone replies?',
  },
  emailText: {
    id: 'subscriptionOffer.email-text',
    defaultMessage: 'For replies to any of your comments on this site. Every email has an unsubscribe link.',
  },
  telegramTitle: {
    id: 'subscriptionOffer.telegram-title',
    defaultMessage: 'Get a Telegram message when someone replies?',
  },
  telegramText: {
    id: 'subscriptionOffer.telegram-text',
    defaultMessage: 'For replies to any of your comments on this site.',
  },
  notify: {
    id: 'subscriptionOffer.notify',
    defaultMessage: 'Notify me',
  },
  notifyAt: {
    id: 'subscriptionOffer.notify-at',
    defaultMessage: 'Notify me at {address}',
  },
  otherAddress: {
    id: 'subscriptionOffer.other-address',
    defaultMessage: 'Use another address',
  },
  orTelegram: {
    id: 'subscriptionOffer.or-telegram',
    defaultMessage: 'or get replies in <telegram>Telegram</telegram>',
  },
  startTelegram: {
    id: 'subscriptionOffer.start-telegram',
    defaultMessage: 'Get replies in Telegram',
  },
  decline: {
    id: 'subscriptionOffer.decline',
    defaultMessage: "Don't ask again",
  },
  sentTitle: {
    id: 'subscriptionOffer.sent-title',
    defaultMessage: 'Check your inbox',
  },
  sentText: {
    id: 'subscriptionOffer.sent-text',
    defaultMessage: 'Open the link sent to {address} to confirm. This page will notice it.',
  },
  changeAddress: {
    id: 'subscriptionOffer.change-address',
    defaultMessage: 'Change the address',
  },
  doneEmailTitle: {
    id: 'subscriptionOffer.done-email-title',
    defaultMessage: 'You will get replies by email',
  },
  doneEmailText: {
    id: 'subscriptionOffer.done-email-text',
    defaultMessage: 'To stop, use the line under the comment form or the link in any of the emails.',
  },
  doneTelegramTitle: {
    id: 'subscriptionOffer.done-telegram-title',
    defaultMessage: 'You will get replies in Telegram',
  },
  doneTelegramText: {
    id: 'subscriptionOffer.done-telegram-text',
    defaultMessage: 'To stop, use the line under the comment form.',
  },
});
