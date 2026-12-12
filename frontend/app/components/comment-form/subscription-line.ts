// The sentences under the comment form that hold the subscription controls: one about replies to the
// reader, by email or Telegram, and one about the feed of the page. Each is a whole message with a
// tag around every control, so a translation puts the controls where its grammar wants them.

import { defineMessages } from '../../common/intl.ts';

/** the reply channels the site offers here, and the ones the reader is subscribed by */
export interface ReplyChannels {
  email: boolean;
  telegram: boolean;
  emailOn: boolean;
  telegramOn: boolean;
}

/**
 * The sentence about replies, null when the site offers neither channel. A subscription by a
 * channel the site does not offer here is left out, as the channel is.
 */
export function repliesMessage({ email, telegram, emailOn, telegramOn }: ReplyChannels): keyof typeof messages | null {
  const byEmail = email && emailOn;
  const byTelegram = telegram && telegramOn;
  if (byEmail && byTelegram) {
    return 'onByBoth';
  }
  if (byEmail) {
    return telegram ? 'onByEmailOfferTelegram' : 'onByEmail';
  }
  if (byTelegram) {
    return email ? 'onByTelegramOfferEmail' : 'onByTelegram';
  }
  if (email && telegram) {
    return 'offerBoth';
  }
  if (email) {
    return 'offerEmail';
  }
  if (telegram) {
    return 'offerTelegram';
  }
  return null;
}

/** whether the sentence says the reader is subscribed, which puts a tick before it */
export function isSubscribedMessage(key: keyof typeof messages): boolean {
  return key.startsWith('on');
}

export const messages = defineMessages({
  offerEmail: {
    id: 'commentForm.replies-by-email',
    defaultMessage: 'Get replies to your comments by <email>Email</email>',
  },
  offerTelegram: {
    id: 'commentForm.replies-by-telegram',
    defaultMessage: 'Get replies to your comments by <telegram>Telegram</telegram>',
  },
  offerBoth: {
    id: 'commentForm.replies-by-email-or-telegram',
    defaultMessage: 'Get replies to your comments by <email>Email</email> or <telegram>Telegram</telegram>',
  },
  // the reader is subscribed: the state takes the place of the offer
  onByEmail: {
    id: 'commentForm.replies-come-by-email',
    defaultMessage: 'Replies to your comments come by <email>email</email>',
  },
  onByTelegram: {
    id: 'commentForm.replies-come-by-telegram',
    defaultMessage: 'Replies to your comments come by <telegram>Telegram</telegram>',
  },
  onByBoth: {
    id: 'commentForm.replies-come-by-email-and-telegram',
    defaultMessage: 'Replies to your comments come by <email>email</email> and <telegram>Telegram</telegram>',
  },
  onByEmailOfferTelegram: {
    id: 'commentForm.replies-come-by-email-offer-telegram',
    defaultMessage:
      'Replies to your comments come by <email>email</email>, and can come by <telegram>Telegram</telegram> too',
  },
  onByTelegramOfferEmail: {
    id: 'commentForm.replies-come-by-telegram-offer-email',
    defaultMessage:
      'Replies to your comments come by <telegram>Telegram</telegram>, and can come by <email>email</email> too',
  },
  feed: {
    id: 'commentForm.follow-by-rss',
    defaultMessage: 'Follow this page by <rss>RSS</rss>',
  },
});
