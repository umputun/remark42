// The Telegram subscription in plain TypeScript: a dropdown that asks the server for a link to the
// bot, shows it with a Check button, and then the subscription with a way to end it and start again.
//
// The step and the link are kept in sessionStorage, per site and user, so closing and opening the
// panel, or reloading the page, does not ask for a new link while the server still keeps the old one.

import { readStored, type SessionStore, writeStored } from '../../../hooks/session-storage.ts';
import { telegramCurrentSubscribtion, telegramSubscribe, telegramUnsubcribe } from '../../../common/api.ts';
import { element, placeChildren } from '../../../common/dom.ts';
import { defineMessages, intl } from '../../../common/intl.ts';
import { siteId } from '../../../common/settings.ts';
import { setUserSubscribed } from '../../../state/user.ts';
import { extractErrorMessageFromResponse } from '../../../utils/errorUtils.ts';
import { buttonElement } from '../../button/button-element.ts';
import { preloaderElement } from '../../preloader-element.ts';
import { telegramLink } from '../../telegram/telegram-link-element.ts';
import { subscriptionDropdown } from '../subscription-dropdown.ts';
import type { User } from '../../../common/types.ts';

/** how long the server keeps a subscription link, see telegramSubscribeCtrl in the backend */
const LINK_LIFETIME = 10 * 60 * 1000;

/**
 * the longest an open panel goes without comparing the link's deadline with the clock. One timer
 * set for the whole lifetime would not count the time a computer spends asleep
 */
const EXPIRY_CHECK_INTERVAL = 10 * 1000;

type Step = 'initial' | 'subscribed' | 'unsubscribed';
/** a link and the time the server forgets it */
type TelegramLinkState = { token: string; bot: string; expires: number };

/**
 * @param root  an empty div; its attributes and children are this component's
 * @param initial  the reader; only a registered one can subscribe
 */
export function mountSubscribeByTelegram(root: HTMLElement, initial: User | null) {
  const labels = {
    title: intl.formatMessage(messages.telegram),
    buttonTitle: intl.formatMessage(messages.subscribeByTelegram),
    onlyRegistered: intl.formatMessage(messages.onlyRegisteredUsers),
  };
  return subscriptionDropdown(root, initial, labels, (items, user) => telegramForm(items, user));
}

/** what the panel keeps for the page view where the browser refuses the frame its storage */
const memory: Map<string, string> = new Map();
const memoryStore: SessionStore = {
  getItem: (key) => memory.get(key) ?? null,
  setItem: (key, value) => {
    memory.set(key, value);
  },
};

/** sessionStorage, or a store for the page view where the browser refuses the frame its storage */
function sessionStore(): SessionStore {
  let store: SessionStore = memoryStore;
  try {
    store = window.sessionStorage;
  } catch {
    // reading the property throws where storage is refused; the store for the page view stays
  }
  return store;
}

/**
 * The content of the open dropdown.
 *
 * @param slot  the element whose children the form sets
 */
function telegramForm(slot: HTMLElement, user: User | null) {
  const userId = user?.id ?? '';
  // sessionStorage outlives a sign-out, and the server issues a link to one user of one site, so
  // the state is kept per site and user and the next user of the tab gets a link of their own
  const owner = `${encodeURIComponent(siteId)}/${encodeURIComponent(userId)}`;
  const stepKey = `telegram-subscription-step/${owner}`;
  const linkKey = `telegram-subscription-telegram/${owner}`;
  // read once the panel opens: where the browser blocks storage in a frame, reading it throws, and
  // the closed button must still draw. The panel then keeps its link for the page view, the
  // subscription coming from the server
  const storage = sessionStore();
  let step: Step = readStored(storage, stepKey, 'initial') as Step;
  let telegram: TelegramLinkState | null = readStored(storage, linkKey, null) as TelegramLinkState | null;
  // the server knows the subscription, which the reader may have started or ended in another tab, so
  // it decides between subscribed and not; the stored step keeps the link of a subscription under way.
  // A link that ended in a subscription was used up, so it goes when the subscription has gone
  if (user?.telegram_subscription) {
    step = 'subscribed';
  } else if (step === 'subscribed') {
    step = 'initial';
    writeStored(storage, stepKey, step);
    telegram = null;
    writeStored(storage, linkKey, null);
  }
  let loading = false;
  let error: string | null = null;
  let destroyed = false;
  let expiryTimer: ReturnType<typeof setTimeout> | undefined;
  /** the link the expiry timer watches */
  let watchedToken: string | undefined;

  const root = element('div', { class: 'subscribe-by-telegram' });
  const preloader = preloaderElement('subscribe-by-telegram-preloader');
  const errorBox = element('div', { class: 'auth-error' });
  let link: ReturnType<typeof telegramLink> | null = null;
  const note = element('p');
  const action = buttonElement({ kind: 'primary', size: 'large' });
  action.addEventListener('click', () => void (step === 'subscribed' ? leave() : rejoin()));
  placeChildren(slot, [root]);

  render();
  // a stored link that has expired was dropped by the first render, which asked for a new one
  if (!telegram && !loading) {
    void fetchLink();
  }

  function setStep(next: Step) {
    step = next;
    writeStored(storage, stepKey, step);
    if (next !== 'initial') {
      setUserSubscribed('telegram', next === 'subscribed');
    }
  }

  function setLink(next: TelegramLinkState | null) {
    telegram = next;
    writeStored(storage, linkKey, telegram);
  }

  function render() {
    if (destroyed) {
      return;
    }
    const children: Node[] = [];
    if (loading) {
      children.push(preloader);
    } else {
      if (error && (!telegram || step !== 'initial')) {
        errorBox.textContent = error;
        children.push(errorBox);
      }
      if (telegram && step === 'initial') {
        const linkProps = { bot: telegram.bot, token: telegram.token, errorMessage: error, onSubmit: checkLink };
        if (link) {
          link.update(linkProps);
        } else {
          link = telegramLink(linkProps);
        }
        children.push(...link.nodes());
      } else {
        link = null;
      }
      if (step === 'subscribed' || step === 'unsubscribed') {
        note.textContent = intl.formatMessage(
          step === 'subscribed' ? messages.haveSubscribed : messages.haveUnsubscribed,
        );
        action.textContent = intl.formatMessage(step === 'subscribed' ? messages.unsubscribe : messages.resubscribe);
        children.push(note, action);
      }
    }
    placeChildren(root, children);
    watchExpiry();
  }

  // a link the server has forgotten is dropped, at once when it is already that old and by the
  // timer when it gets there with the panel open, and a new one is asked for. An error on screen
  // came from checking the dropped link, so it goes with it
  function watchExpiry() {
    const shown = telegram && step === 'initial' ? telegram : null;
    if (shown?.token === watchedToken && (shown !== null) === (expiryTimer !== undefined)) {
      return;
    }
    clearTimeout(expiryTimer);
    expiryTimer = undefined;
    watchedToken = shown?.token;
    if (!shown) {
      return;
    }
    const dropIfExpired = () => {
      if (shown.expires > Date.now()) {
        return false;
      }
      expiryTimer = undefined;
      watchedToken = undefined;
      error = null;
      setLink(null);
      render();
      void fetchLink();
      return true;
    };
    if (dropIfExpired()) {
      return;
    }
    const checkLater = () => {
      expiryTimer = setTimeout(
        () => {
          if (!dropIfExpired()) {
            checkLater();
          }
        },
        Math.min(EXPIRY_CHECK_INTERVAL, shown.expires - Date.now()),
      );
    };
    checkLater();
  }

  /** @returns whether a link came */
  async function fetchLink(showLoading: boolean = true): Promise<boolean> {
    if (showLoading) {
      loading = true;
      render();
    }
    try {
      // counted from before the request, so the link is never shown past the server's own deadline
      const expires = Date.now() + LINK_LIFETIME;
      const { token, bot } = await telegramSubscribe();
      if (destroyed) {
        return false;
      }
      setLink({ token, bot, expires });
      return true;
    } catch (err) {
      if (destroyed) {
        return false;
      }
      // a 409 means the reader is subscribed already, whatever code picks its message
      const refusal = err as { error?: string; status?: number };
      if (refusal.error === 'already subscribed' || refusal.status === 409) {
        setStep('subscribed');
        return false;
      }
      error = extractErrorMessageFromResponse(err, intl);
      return false;
    } finally {
      if (showLoading) {
        loading = false;
      }
      render();
    }
  }

  function checkLink() {
    if (!telegram) {
      return;
    }
    const { token } = telegram;
    loading = true;
    render();
    telegramCurrentSubscribtion({ token })
      .then(({ updated }) => {
        error = null;
        if (updated) {
          setStep('subscribed');
        }
      })
      .catch((err) => {
        // a refusal of a link that has been replaced meanwhile says nothing about the one on screen
        if (telegram?.token === token) {
          error = extractErrorMessageFromResponse(err, intl);
        }
      })
      .finally(() => {
        loading = false;
        render();
      });
  }

  async function leave() {
    loading = true;
    render();
    try {
      await telegramUnsubcribe();
      error = null;
      setStep('unsubscribed');
    } catch (err) {
      error = extractErrorMessageFromResponse(err, intl);
    } finally {
      loading = false;
      render();
    }
  }

  async function rejoin() {
    error = null;
    render();
    if (await fetchLink(false)) {
      setStep('initial');
      render();
    }
  }

  return {
    update() {
      render();
    },
    destroy() {
      destroyed = true;
      clearTimeout(expiryTimer);
      expiryTimer = undefined;
    },
  };
}

const messages = defineMessages({
  haveSubscribed: {
    id: 'subscribeByTelegram.have-been-subscribed',
    defaultMessage: 'You have subscribed to Telegram updates',
  },
  haveUnsubscribed: {
    id: 'subscribeByTelegram.have-been-unsubscribed',
    defaultMessage: 'You have unsubscribed from Telegram updates',
  },
  unsubscribe: {
    id: 'subscribeByTelegram.unsubscribe',
    defaultMessage: 'Unsubscribe',
  },
  resubscribe: {
    id: 'subscribeByTelegram.resubscribe',
    defaultMessage: 'Resubscribe',
  },
  subscribeByTelegram: {
    id: 'subscribeByTelegram.subscribe-by-telegram',
    defaultMessage: 'Subscribe by Telegram',
  },
  onlyRegisteredUsers: {
    id: 'subscribeByTelegram.only-registered-users',
    defaultMessage: 'Only available to registered users',
  },
  telegram: {
    id: 'subscribeByTelegram.telegram',
    defaultMessage: 'Telegram',
  },
});
