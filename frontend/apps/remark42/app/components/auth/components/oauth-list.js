// The OAuth sign-in buttons in plain JavaScript, drawn as the preact OAuth component draws them.

import { classes, element } from '../../../common/dom.js';
import { BASE_URL } from '../../../common/constants.config.ts';
import { intl } from '../../../common/intl.ts';
import { siteId } from '../../../common/settings.ts';
import { state } from '../../../state/state.ts';
import { messages } from '../auth.messages.ts';
import { getButtonVariant, getProviderData } from './oauth.utils.ts';
import styles from './oauth.module.css';

const location = encodeURIComponent(`${window.location.origin}${window.location.pathname}?selfClose`);

/**
 * @param {import('../../../common/types.ts').OAuthProvider[]} providers
 * @param {(evt: MouseEvent) => void} onOauthClick  a provider's button was clicked
 */
export function oauthList(providers, onOauthClick) {
  const variant = getButtonVariant(providers.length);
  const root = element('ul', { class: classes('oauth', styles.root) });

  const items = providers.map((provider) => {
    const icon = element('img', {
      class: 'oauth-icon',
      src: '',
      width: 20,
      height: 20,
      alt: '',
      'aria-hidden': 'true',
    });
    const button = element(
      'a',
      {
        target: '_blank',
        rel: 'noopener noreferrer',
        href: `${BASE_URL}/auth/${provider}/login?from=${location}&site=${siteId}`,
        class: classes('oauth-button', styles.button, styles[variant], styles[provider]),
      },
      [icon]
    );
    button.addEventListener('click', onOauthClick);
    root.append(element('li', { class: classes('oauth-item', styles.item) }, [button]));
    return { provider, button, icon };
  });

  function render() {
    for (const { provider, button, icon } of items) {
      // a provider with two icons shows the one of the theme
      const { name, icon: src } = getProviderData(provider, state.theme);
      button.dataset.providerName = name;
      button.title = intl.formatMessage(messages.oauthTitle, { provider: name });
      // only when it differs: setting a source again restarts the image's load
      if (icon.getAttribute('src') !== src) {
        icon.src = src;
      }
    }
  }

  render();
  return {
    root,
    /** draws the icons of the theme as it is now */
    update: render,
  };
}
