import type { Drawing } from 'tests/utils';
import { profileDeps } from 'components/profile/profile-deps';
import { mountProfile } from 'components/profile/profile-element.js';

/** the profile as the widget draws it: placed after an empty text node, which holds nothing else */
export function drawProfile(root: HTMLElement, { store, intl }: Drawing) {
  const anchor = document.createTextNode('');
  root.append(anchor);
  return mountProfile(anchor, profileDeps(intl, store.dispatch as never));
}
