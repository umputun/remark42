import type { StylesDeclaration } from './utils/set-dom-props.ts';
import { setAttributes, setStyles } from './utils/set-dom-props.ts';
import { createIframe } from './utils/create-iframe.ts';
import { postMessageToIframe } from './utils/post-message.ts';
import type { ProfileRequest } from './common/types.ts';

const PROFILE_TITLE = 'Profile | Remark42';

let root: HTMLDivElement | null = null;
let iframe: HTMLIFrameElement | null = null;
/** the widget's frame the profile was opened from, where the focus goes back to */
let opener: () => HTMLIFrameElement | null = () => null;
/** the elements of the page this module made inert, and only those, to give back */
let madeInert: Element[] = [];

/** whether a profile is open and not closing: a frame that reports itself mounted after its close changes nothing */
let open = false;

/**
 * Takes the page behind the profile out of reach while the profile is open: the keyboard, a
 * screen reader's cursor and the pointer stay in the dialog, as they do with a modal dialog of the
 * browser's own. An element the page made inert itself is left as it is
 */
function makePageInert() {
  restorePage();
  madeInert = Array.from(document.body.children).filter((el) => el !== root && !(el as HTMLElement).inert);
  madeInert.forEach((el) => ((el as HTMLElement).inert = true));
  root?.setAttribute('aria-modal', 'true');
}

function restorePage() {
  madeInert.forEach((el) => ((el as HTMLElement).inert = false));
  madeInert = [];
  root?.removeAttribute('aria-modal');
}

/** puts the focus back in the widget, on the control the profile was opened with */
function returnFocus() {
  const target = opener();
  if (!target?.isConnected) {
    return;
  }
  target.focus();
  postMessageToIframe(target, { profileClosed: true });
}

/** whether the reader asked for less motion, so the profile neither fades in nor out */
function reducedMotion() {
  return window.matchMedia?.('(prefers-reduced-motion: reduce)').matches ?? false;
}

function removeIframe() {
  iframe?.parentNode?.removeChild(iframe);
}

function createElement<K extends keyof HTMLElementTagNameMap>(
  tagName: K,
  styles: StylesDeclaration,
  attrs?: Record<string, string>,
) {
  const element = document.createElement(tagName);
  setStyles(element, styles);
  setAttributes(element, attrs);
  return element;
}

function createFragment(params: ProfileRequest & Record<string, string | unknown>) {
  removeIframe();
  // the iframe is hidden until it reveals itself, and a hidden element cannot take
  // focus, so focus from the reveal rather than on a timer
  const created: HTMLIFrameElement = createIframe({
    ...params,
    page: 'profile',
    styles: styles.iframe,
    onReveal: () => created.isConnected && created.focus(),
  });
  // the comments iframe carries the generic title; this one is told apart from it until its document
  // names it in the reader's language
  setAttributes(created, { title: PROFILE_TITLE });
  iframe = created;

  // a site's router that replaces the body takes the dialog with it
  if (!root?.isConnected) {
    root = createElement('div', styles.root, { role: 'dialog', 'aria-label': PROFILE_TITLE });
    document.body.appendChild(root);
  }
  // a dialog used again keeps no name from the widget that opened it last, until the new frame gives its own
  root.setAttribute('aria-label', PROFILE_TITLE);

  root.appendChild(iframe);
  setStyles(root, { ...styles.rootShown, transition: reducedMotion() ? 'none' : styles.root.transition });
  // the page stays in reach until the frame reports its profile mounted: a frame that fails to load, or whose
  // document stops before the profile, has no Escape and no close button, and the page is the only way out
  restorePage();
}

function animateAppear(): void {
  window.requestAnimationFrame(() => {
    if (!root || !iframe) {
      return;
    }
    setStyles(root, styles.rootAppear);
  });
}

/** the fade of a profile closing, which an open or a removal of the profile cancels */
let closing: (() => void) | null = null;

/** stops a fade under way, so it neither hides the overlay nor removes a frame opened since */
function cancelClosing() {
  closing?.();
  closing = null;
}

/** whether the overlay's own fade runs: a site's animations on its dialogs, which reach this one too, do not count */
function fading(el: HTMLElement): boolean {
  return el.getAnimations().some((a) => (a as CSSTransition).transitionProperty === 'opacity');
}

/** fades the overlay out, then hides it and calls done; at once under reduced motion */
function animateDisappear(done: () => void) {
  cancelClosing();
  const finish = () => {
    closing = null;
    if (root) {
      setStyles(root, styles.rootHidden);
    }
    done();
  };
  if (reducedMotion()) {
    finish();
    return;
  }
  function stopListening() {
    root?.removeEventListener('transitionend', handleTransitionEnd);
    root?.removeEventListener('transitioncancel', handleTransitionEnd);
  }
  function handleTransitionEnd(evt: TransitionEvent) {
    if (!root || evt.target !== root) {
      return;
    }
    // a close during the fade-in reports that fade canceled while the fade-out runs: only the end of the last one counts
    if (fading(root)) {
      return;
    }
    stopListening();
    finish();
  }
  const frame = window.requestAnimationFrame(() => {
    if (!root || !iframe) {
      return;
    }
    setStyles(root, styles.rootDisappear);
    // a profile closed before it began to fade in has nothing to fade, and no transition would end
    if (!fading(root)) {
      finish();
      return;
    }
    root.addEventListener('transitionend', handleTransitionEnd);
    root.addEventListener('transitioncancel', handleTransitionEnd);
  });
  closing = () => {
    window.cancelAnimationFrame(frame);
    stopListening();
  };
}

function handleKeydown(evt: KeyboardEvent) {
  if (evt.code !== 'Escape') {
    return;
  }
  closeProfile();
}

/**
 * @param from  the widget's frame that asked for the profile, as it is when the profile closes: a
 *   widget that takes another's place takes over its profile
 */
export function openProfile(
  params: ProfileRequest & Record<string, string | unknown>,
  from: () => HTMLIFrameElement | null = () => null,
) {
  opener = from;
  open = true;
  // a profile opened again while the last one fades: the fade must not take the new one away
  cancelClosing();
  setStyles(document.body, { overflow: 'hidden' });
  createFragment(params);
  animateAppear();
  window.addEventListener('keydown', handleKeydown);
}

/** the profile frame drew its profile and listens for Escape, so the page behind it can go out of reach */
export function profileMounted() {
  if (open) {
    makePageInert();
  }
}

/** names the profile frame and its dialog in the reader's language, as the frame reports it */
export function nameProfile(title: string) {
  iframe?.setAttribute('title', title);
  root?.setAttribute('aria-label', title);
}

// Turbo Drive keeps a copy of the page to show again on Back and Forward, taken as it leaves the page. An open
// profile goes first: in the copy it would be an overlay with nobody to talk to, over host content left inert
document.addEventListener('turbo:before-cache', () => removeProfile());

// ownsWindow reports whether the message came from the profile frame this module created. The
// host page's listener has no other way to tell it apart: any frame on the page can post to the
// parent, and nothing about the message itself says where it came from
export function ownsWindow(source: MessageEventSource | null): boolean {
  return source !== null && iframe !== null && source === iframe.contentWindow;
}

export function closeProfile() {
  open = false;
  window.removeEventListener('keydown', handleKeydown);
  // the page is back at once, so the focus can go back to it while the profile fades
  restorePage();
  returnFocus();
  // the frame that closes, and not one opened while it fades
  const fading = iframe;
  animateDisappear(() => {
    if (iframe === fading) {
      removeIframe();
    }
    document.body.style.removeProperty('overflow');
  });
}

/**
 * Takes an open profile away at once, with the widget it belongs to. Left on the page it would
 * have nobody to talk to: its sign-out is a message to that widget, and so is its close button
 */
export function removeProfile() {
  open = false;
  window.removeEventListener('keydown', handleKeydown);
  cancelClosing();
  restorePage();

  if (!iframe?.isConnected) {
    return;
  }

  removeIframe();
  if (root) {
    setStyles(root, styles.rootHidden);
  }
  document.body.style.removeProperty('overflow');
}

const styles = {
  root: {
    display: 'none',
    position: 'fixed',
    top: 0,
    right: 0,
    bottom: 0,
    left: 0,
    width: '100%',
    height: '100%',
    transition: 'opacity 0.5s ease-in',
    background: 'rgba(0, 0, 0, .4)',
    opacity: 0,
    zIndex: 99999999,
  },
  rootShown: {
    display: 'block',
  },
  rootHidden: {
    display: 'none',
  },
  rootAppear: {
    opacity: '1',
  },
  rootDisappear: {
    opacity: '0',
    transition: 'opacity 0.3s ease-out',
  },
  iframe: {
    position: 'absolute',
    right: 0,
    width: '100%',
    height: '100%',
  },
};
