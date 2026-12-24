// The lines under the comment form with the subscriptions in them: replies to the reader by email or
// Telegram, and the feed of the page. subscription-line.ts words them.

import { element, placeChildren, SVG_NS, svgElement } from '../../common/dom.ts';
import { intl } from '../../common/intl.ts';
import { replyChannels } from '../../common/reply-channels.ts';
import { isRssSubscription } from '../../common/settings.ts';
import type { User } from '../../common/types.ts';
import { mountSubscribeByEmail } from './__subscribe-by-email/subscribe-by-email-element.ts';
import { mountSubscribeByRss } from './__subscribe-by-rss/subscribe-by-rss-element.ts';
import { mountSubscribeByTelegram } from './__subscribe-by-telegram/subscribe-by-telegram-element.ts';
import { isSubscribedMessage, messages, repliesMessage } from './subscription-line.ts';

/** @param mode  the form of a new comment has both lines, and the form of a reply the one about replies */
export function subscriptionLines(mode: 'main' | 'reply', initial: User) {
  const channels = replyChannels();
  const emailRoot = element('div');
  const email = channels.email ? mountSubscribeByEmail(emailRoot, initial) : null;
  const telegramRoot = element('div');
  const telegram = channels.telegram ? mountSubscribeByTelegram(telegramRoot, initial) : null;
  const rssRoot = element('div');
  const rss = mode === 'main' && isRssSubscription ? mountSubscribeByRss(rssRoot, initial) : null;

  const replies = element('div', { class: 'comment-form-replies' });
  const tick = svgElement(
    'svg',
    {
      class: 'comment-form-replies-icon',
      width: '11',
      height: '9',
      viewBox: '0 0 11 9',
      xmlns: SVG_NS,
      'aria-hidden': 'true',
    },
    [
      svgElement('path', {
        d: 'M1 4.5l3 3 6-6.5',
        fill: 'none',
        stroke: 'currentColor',
        'stroke-width': '1.8',
        'stroke-linecap': 'round',
        'stroke-linejoin': 'round',
      }),
    ],
  );
  const feed = element('div', { class: 'comment-form-feed' }, rss ? sentence('feed', { rss: () => rssRoot }) : []);

  /** what the line about replies was last drawn from: a redraw that changes nothing leaves an open panel in place */
  let drawn: { key: keyof typeof messages; user: User } | null = null;

  /** the words of a line, with the control that `controls` gives for a tag in place of the tagged text */
  function sentence(key: keyof typeof messages, controls: Record<string, (title: string) => Node>) {
    const text = intl.formatMessage(messages[key], controls);
    return (Array.isArray(text) ? text : [text]).map((part) =>
      part instanceof Node ? part : document.createTextNode(String(part))
    );
  }

  return {
    /** @returns the lines to show, none when the page or the site turned every subscription off */
    update(user: User): Node[] {
      rss?.update(user);
      const key = repliesMessage({
        ...channels,
        emailOn: Boolean(user.email_subscription),
        telegramOn: Boolean(user.telegram_subscription),
      });
      if (key && (drawn?.key !== key || drawn.user !== user)) {
        drawn = { key, user };
        const words = sentence(key, {
          email: (title) => {
            email?.update(user, title);
            return emailRoot;
          },
          telegram: (title) => {
            telegram?.update(user, title);
            return telegramRoot;
          },
        });
        placeChildren(replies, isSubscribedMessage(key) ? [tick, ...words] : words);
      }
      return [...(key ? [replies] : []), ...(rss ? [feed] : [])];
    },
    destroy() {
      email?.destroy();
      telegram?.destroy();
      rss?.destroy();
    },
  };
}
