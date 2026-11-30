// The OAuth sign-in buttons in plain JavaScript, drawn as the preact OAuth component draws them.

import { classes } from '../../../common/dom.js';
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
  const root = document.createElement('ul');
  root.className = classes('oauth', styles.root);

  const items = providers.map((provider) => {
    const item = document.createElement('li');
    item.className = classes('oauth-item', styles.item);
    const button = document.createElement('a');
    button.target = '_blank';
    button.rel = 'noopener noreferrer';
    button.href = `${BASE_URL}/auth/${provider}/login?from=${location}&site=${siteId}`;
    button.className = classes('oauth-button', styles.button, styles[variant], styles[provider]);
    button.addEventListener('click', onOauthClick);
    const icon = document.createElement('img');
    icon.className = 'oauth-icon';
    icon.src = '';
    icon.width = 20;
    icon.height = 20;
    icon.alt = '';
    icon.setAttribute('aria-hidden', 'true');
    button.append(icon);
    item.append(button);
    root.append(item);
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
