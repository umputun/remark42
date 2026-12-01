// The OAuth sign-in buttons in plain TypeScript, drawn as the preact OAuth component draws them.

import { classes, element } from '../../../common/dom.ts';
import { BASE_URL } from '../../../common/constants.config.ts';
import { intl } from '../../../common/intl.ts';
import { siteId } from '../../../common/settings.ts';
import { state } from '../../../state/state.ts';
import { messages } from '../auth.messages.ts';
import { getButtonVariant, getProviderData } from './oauth.utils.ts';
import styles from './oauth.module.css';
import type { OAuthProvider } from '../../../common/types.ts';

const location = encodeURIComponent(`${window.location.origin}${window.location.pathname}?selfClose`);

/** @param onOauthClick  a provider's button was clicked */
export function oauthList(providers: OAuthProvider[], onOauthClick: (evt: MouseEvent) => void) {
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
    const { name } = getProviderData(provider, state.theme);
    const button = element(
      'a',
      {
        target: '_blank',
        rel: 'noopener noreferrer',
        href: `${BASE_URL}/auth/${provider}/login?from=${location}&site=${siteId}`,
        class: classes('oauth-button', styles.button, styles[variant], styles[provider]),
        'data-provider-name': name,
        title: intl.formatMessage(messages.oauthTitle, { provider: name }),
      },
      [icon]
    );
    button.addEventListener('click', onOauthClick);
    root.append(element('li', { class: classes('oauth-item', styles.item) }, [button]));
    return { provider, icon };
  });

  function render() {
    for (const { provider, icon } of items) {
      // a provider with two icons shows the one of the theme
      const { icon: src } = getProviderData(provider, state.theme);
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
