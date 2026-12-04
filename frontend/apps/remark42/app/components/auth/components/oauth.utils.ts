import type { OAuthProvider, Theme } from '../../../common/types.ts';
import { capitalizeFirstLetter } from '../../../utils/capitalize-first-letter.ts';

import { OAUTH_DATA } from './oauth.consts.ts';

export function getButtonVariant(num: number) {
  if (num === 2) {
    return 'name';
  }

  if (num === 1) {
    return 'full';
  }

  return 'icon';
}

export function getProviderData(provider: OAuthProvider, theme: Theme) {
  const data = OAUTH_DATA[provider as keyof typeof OAUTH_DATA];

  if (!data) {
    return { name: capitalizeFirstLetter(provider), icon: OAUTH_DATA.custom };
  }

  if (typeof data !== 'string') {
    return {
      name: data.name,
      icon: data.icons[theme],
    };
  }

  return { name: capitalizeFirstLetter(provider), icon: data };
}
