import {
  emailConfirmationForSubscribe,
  emailVerificationForSubscribe,
  getEmailSubscription,
  telegramCurrentSubscribtion,
  telegramSubscribe,
  telegramUnsubcribe,
  unsubscribeFromEmailUpdates,
} from '../../common/api.ts';
import type { IntlShape } from '../../common/intl.ts';
import type { Theme, User } from '../../common/types.ts';
import { state } from '../../state/state.ts';
import { setUserSubscribed } from '../../state/user.ts';
import { isUserAnonymous } from '../../utils/isUserAnonymous.ts';
import { signInDeps } from '../auth/sign-in-deps.ts';
import type { CommentFormBase } from '../comment/comment-element.js';

import type { mountSubscribeByEmail } from './__subscribe-by-email/subscribe-by-email-element.js';
import type { mountSubscribeByTelegram } from './__subscribe-by-telegram/subscribe-by-telegram-element.js';
import { loadEmoji } from './emoji-data.ts';

let textareaCounter = 0;

/** the id the field of a form that appears takes, counted across every form on the page */
export function nextTextareaId(): string {
  textareaCounter += 1;
  return `textarea_${textareaCounter}`;
}

/** starts the count of field ids again, for a test that draws a page of its own */
export function resetTextareaIds(): void {
  textareaCounter = 0;
}

/** The props and deps of the plain email subscription, for this reader, theme and locale. */
export function subscribeByEmailArgs(user: User | null, theme: Theme, intl: IntlShape) {
  const props: Parameters<typeof mountSubscribeByEmail>[1] = {
    subscribed: Boolean(user?.email_subscription),
    userId: user?.id,
    anonymous: isUserAnonymous(user),
    theme,
  };
  const deps: Parameters<typeof mountSubscribeByEmail>[2] = {
    intl,
    verify: emailVerificationForSubscribe,
    confirm: emailConfirmationForSubscribe,
    unsubscribe: unsubscribeFromEmailUpdates,
    subscription: getEmailSubscription,
    setSubscribed: setUserSubscribed,
  };

  return { props, deps };
}

/** The props and deps of the plain Telegram subscription, for this reader, theme and locale. */
export function subscribeByTelegramArgs(user: User | null, theme: Theme, intl: IntlShape) {
  const props: Parameters<typeof mountSubscribeByTelegram>[1] = {
    userId: user?.id ?? '',
    anonymous: isUserAnonymous(user),
    theme,
  };
  const deps: Parameters<typeof mountSubscribeByTelegram>[2] = {
    intl,
    subscribe: telegramSubscribe,
    check: (token) => telegramCurrentSubscribtion({ token }),
    unsubscribe: telegramUnsubcribe,
    // read when the panel opens: where the browser blocks storage in a frame, reading it throws,
    // and the closed button must still draw
    get storage() {
      return sessionStorage;
    },
  };

  return { props, deps };
}

/** what every form takes from the state and the locale: the reader, the theme and the sign-in */
export function formBase(intl: IntlShape): CommentFormBase {
  const { user, theme } = state;
  return {
    nextTextareaId,
    loadEmoji,
    theme,
    signIn: signInDeps(intl, theme),
    rssIntl: intl,
    email: subscribeByEmailArgs(user, theme, intl),
    telegram: subscribeByTelegramArgs(user, theme, intl),
  };
}
