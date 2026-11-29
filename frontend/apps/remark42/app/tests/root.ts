import type { Drawing } from 'tests/utils';
import { mountRoot } from 'components/root/root-element.js';

/** the widget as the entry draws it, into the container itself */
export function drawRoot(root: HTMLElement, { store, intl }: Drawing) {
  return mountRoot(root, { store: store as never, intl });
}
