// A panel that closes on a click outside it: anywhere else in the widget, or on the page that embeds it.

import { isFromParent, parseMessage } from '../utils/post-message.ts';

/**
 * Calls onOutside for every click outside root. A frame hears no click on the page around it, so the
 * embed script reports those.
 *
 * @param root  what counts as inside: the panel with the button that opens it
 * @returns what stops it
 */
export function watchClicksOutside(root: HTMLElement, onOutside: () => void): () => void {
  function onClick(evt: MouseEvent) {
    if (!root.contains(evt.target as Node)) {
      onOutside();
    }
  }
  // the page also posts its hash, title and theme, and extensions post messages of their own
  function onMessage(evt: MessageEvent) {
    if (isFromParent(evt) && parseMessage(evt).clickOutside) {
      onOutside();
    }
  }

  // the verdict is reached in the capture phase, before the click reaches the content: a handler
  // there that redraws and detaches the clicked node would otherwise make it look outside
  document.addEventListener('click', onClick, { capture: true });
  window.addEventListener('message', onMessage);
  return () => {
    document.removeEventListener('click', onClick, { capture: true });
    window.removeEventListener('message', onMessage);
  };
}
