// The channels replies reach a reader by on this page: what the server offers, less what the page
// that embeds the widget turned off.

import { isEmailSubscription, isTelegramSubscription } from './settings.ts';
import { StaticStore } from './static-store.ts';

export function replyChannels(): { email: boolean; telegram: boolean } {
  const { config } = StaticStore;
  return {
    email: Boolean(config.email_notifications && isEmailSubscription),
    telegram: Boolean(config.telegram_notifications && isTelegramSubscription),
  };
}
