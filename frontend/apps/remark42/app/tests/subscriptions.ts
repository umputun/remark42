/**
 * The subscriptions under the comment form, each drawn into a div of its own with what the form
 * gives it from the store, for tests of one subscription alone.
 */

import type { Drawing } from 'tests/utils';
import { subscribeByEmailArgs, subscribeByTelegramArgs } from 'components/comment-form/form-deps';
import { mountSubscribeByRss } from 'components/comment-form/__subscribe-by-rss/subscribe-by-rss-element.js';
import { mountSubscribeByEmail } from 'components/comment-form/__subscribe-by-email/subscribe-by-email-element.js';
import { mountSubscribeByTelegram } from 'components/comment-form/__subscribe-by-telegram/subscribe-by-telegram-element.js';

const box = (root: HTMLElement) => root.appendChild(document.createElement('div'));

export function drawRss(userId: string | null) {
  return (root: HTMLElement, { store, intl }: Drawing) =>
    mountSubscribeByRss(box(root), { userId, theme: store.getState().theme! }, intl);
}

// the reader is passed as the store holds it: a state with no reader at all is not a signed-out one
export function emailArgs({ store, intl }: Drawing) {
  const { user, theme } = store.getState();
  return subscribeByEmailArgs(user as never, theme!, intl, store.dispatch as never);
}

export function drawEmail(root: HTMLElement, drawing: Drawing) {
  const { props, deps } = emailArgs(drawing);
  return mountSubscribeByEmail(box(root), props, deps);
}

export function telegramArgs({ store, intl }: Drawing) {
  const { user, theme } = store.getState();
  return subscribeByTelegramArgs(user as never, theme!, intl);
}

export function drawTelegram(root: HTMLElement, drawing: Drawing) {
  const { props, deps } = telegramArgs(drawing);
  return mountSubscribeByTelegram(box(root), props, deps);
}
