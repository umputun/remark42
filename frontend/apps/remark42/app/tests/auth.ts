/** The sign-in form and the auth panel drawn as the widget draws them, for tests of either alone. */

import type { Drawing } from 'tests/utils';
import { signInDeps } from 'components/auth/sign-in-deps';
import { mountSignIn } from 'components/auth/sign-in.js';
import { mountAuthPanel, type AuthPanelProps } from 'components/auth-panel/panel.js';

/** what the sign-in form needs, from the test's store and locale */
export function testSignInDeps({ store, intl }: Drawing) {
  return signInDeps(intl, store.getState().theme!, store.dispatch as never);
}

/** the sign-in form in a div of its own */
export function drawSignIn(root: HTMLElement, drawing: Drawing) {
  return mountSignIn(root.appendChild(document.createElement('div')), testSignInDeps(drawing));
}

/** the auth panel in a div of its own, with these props */
export function drawAuthPanel(props: AuthPanelProps) {
  return (root: HTMLElement, drawing: Drawing) =>
    mountAuthPanel(root.appendChild(document.createElement('div')), props, testSignInDeps(drawing));
}
