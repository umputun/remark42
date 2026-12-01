// The RSS subscription in plain TypeScript: a dropdown with the feeds of this page, of the whole
// site and of the replies to the reader.

import { API_BASE, BASE_URL } from '../../../common/constants.config.ts';
import { defineMessages, intl } from '../../../common/intl.ts';
import { element } from '../../../common/dom.ts';
import { siteId, url } from '../../../common/settings.ts';
import { dropdownElement } from '../../dropdown/dropdown-element.ts';
import styles from './subscribe-by-rss.module.css';
import type { User } from '../../../common/types.ts';

/** The address of a feed. */
export function createSubscribeUrl(type: 'post' | 'site' | 'reply', urlParams: string = '') {
  return `${BASE_URL}${API_BASE}/rss/${type}?site=${siteId}${urlParams}`;
}

/**
 * @param root  an empty div; its attributes and children are this component's
 * @param initial  the reader, whose replies one feed has
 */
export function mountSubscribeByRss(root: HTMLElement, initial: User | null) {
  let user = initial;
  const dropdownProps = {
    title: intl.formatMessage(messages.title),
    buttonTitle: intl.formatMessage(messages.buttonTitle),
    mix: styles.rssDropdown,
  };

  const dropdown = dropdownElement(root, dropdownProps, (items) => {
    items.replaceChildren(
      ...feeds().map(([href, label]) =>
        element('div', {}, [element('a', { href, class: styles.link, target: '_blank', rel: 'noreferrer' }, [label])])
      )
    );
    return { destroy() {} };
  });

  function feeds(): Array<[string, string]> {
    return [
      [createSubscribeUrl('post', `&url=${url}`), intl.formatMessage(messages.thread)],
      [createSubscribeUrl('site'), intl.formatMessage(messages.site)],
      [createSubscribeUrl('reply', `&user=${user?.id ?? null}`), intl.formatMessage(messages.replies)],
    ];
  }

  return {
    update(next: User | null) {
      user = next;
      dropdown.update(dropdownProps);
    },
    destroy() {
      dropdown.destroy();
    },
  };
}

const messages = defineMessages({
  thread: {
    id: 'subscribeByRSS.thread',
    defaultMessage: 'This page',
  },
  site: {
    id: 'subscribeByRSS.site',
    defaultMessage: 'All pages',
  },
  replies: {
    id: 'subscribeByRSS.replies',
    defaultMessage: 'Replies',
  },
  buttonTitle: {
    id: 'subscribeByRSS.button-title',
    defaultMessage: 'Subscribe by RSS',
  },
  title: {
    id: 'subscribeByRSS.title',
    defaultMessage: 'RSS',
  },
});
