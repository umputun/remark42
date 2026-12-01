// A dropdown in plain TypeScript: a link-styled title button and, while open, a panel with the
// content. The content is built each time the panel opens and destroyed when it closes, so every
// opening starts from a fresh state, as the preact Dropdown's children did.
//
// A click outside closes the panel, and so does the embedding page's clickOutside message, unless
// the content keeps it open (a step that waits for something from outside the widget). Opening a
// dropdown closes the others. While one is open, the page is kept tall enough to show it.

import { classes, element } from '../../common/dom.ts';
import { isFromParent, parseMessage } from '../../utils/post-message.ts';
import { buttonClassName, buttonElement } from '../button/button-element.ts';
import styles from './dropdown.module.css';

/** the dropdowns that are open or opening */
const openDropdowns: Set<{ close(): void }> = new Set();

interface DropdownProps {
  title: string;
  buttonTitle?: string;
  disabled?: boolean;
  /** an extra class for the root */
  mix?: string;
}

export interface DropdownControl {
  /** closes the panel */
  close: () => void;
  /** while on, a click outside leaves the panel open */
  keepOpen: (on: boolean) => void;
}

interface DropdownContent {
  destroy: () => void;
}

/**
 * @param root  an empty element; its attributes and children are this component's
 * @param openContent  builds the content into the element given, each time the panel opens
 */
export function dropdownElement(
  root: HTMLElement,
  initial: DropdownProps,
  openContent: (items: HTMLDivElement, control: DropdownControl) => DropdownContent
) {
  let props = initial;
  let active = false;
  let keptOpen = false;
  let translateX = 0;
  let destroyed = false;
  let content: DropdownContent | null = null;
  let heightTimer: ReturnType<typeof setInterval> | undefined;
  let storedHeight: string | null = null;
  let heightStored = false;

  const title = buttonElement({ kind: 'link', mix: styles.title });
  title.setAttribute('aria-haspopup', 'listbox');
  title.setAttribute('aria-expanded', 'false');
  const items = element('div', { class: styles.items });
  const panel = element('div', { class: styles.content, tabindex: -1, role: 'listbox' }, [items]);
  root.append(title);

  const self = { close };
  const control: DropdownControl = {
    close,
    keepOpen(on) {
      keptOpen = on;
    },
  };

  title.addEventListener('click', toggle);
  // the verdict is reached in the capture phase, before the click reaches the content: a handler
  // there that redraws and detaches the clicked node would otherwise make it look outside
  document.addEventListener('click', onOutsideClick, { capture: true });
  window.addEventListener('message', onMessage);
  render();

  function render() {
    root.className = classes(styles.root, active && styles.active, props.mix);
    root.dataset.dropdown = 'true';
    title.className = buttonClassName({ kind: 'link', mix: styles.title });
    // written out as false while closed, as preact writes an aria attribute given false
    title.setAttribute('aria-expanded', active ? 'true' : 'false');
    title.disabled = Boolean(props.disabled);
    if (props.buttonTitle === undefined) {
      title.removeAttribute('title');
    } else {
      title.title = props.buttonTitle;
    }
    if (title.textContent !== props.title) {
      title.textContent = props.title;
    }
    panel.style.transform = `translateX(${translateX}px)`;
  }

  async function toggle() {
    if (active) {
      close();
      return;
    }
    openDropdowns.forEach((other) => other !== self && other.close());
    openDropdowns.add(self);
    active = true;
    render();
    root.append(panel);
    content = openContent(items, control);

    await new Promise((resolve) => setTimeout(resolve));
    if (!active || destroyed) {
      return;
    }
    adjustPosition();
    watchHeight();
  }

  // moves the panel left when it would stick out past the right edge of the window, or right when
  // it starts left of the window
  function adjustPosition() {
    const rect = panel.getBoundingClientRect();
    if (rect.left > 0) {
      if (rect.right <= window.innerWidth) {
        return;
      }
      translateX = -Math.min(rect.left, rect.right - window.innerWidth);
    } else {
      translateX = -rect.left;
    }
    render();
  }

  // keeps the page tall enough for the open panel, which the iframe height follows
  function watchHeight() {
    storedHeight = document.body.style.minHeight;
    heightStored = true;
    let previousBottom: number | null = null;
    heightTimer = setInterval(() => {
      if (!active) {
        return;
      }
      const rect = panel.getBoundingClientRect();
      const bottom = window.scrollY + Math.abs(rect.top) + panel.scrollHeight + 10;
      if (previousBottom === null && bottom <= window.innerHeight) {
        return;
      }
      if (bottom !== previousBottom) {
        previousBottom = bottom;
        document.body.style.minHeight = `${bottom}px`;
      }
    }, 100);
  }

  function close() {
    if (!active) {
      return;
    }
    active = false;
    keptOpen = false;
    translateX = 0;
    content?.destroy();
    content = null;
    items.replaceChildren();
    panel.remove();
    stopWatching();
    render();
  }

  function stopWatching() {
    openDropdowns.delete(self);
    clearInterval(heightTimer);
    heightTimer = undefined;
    if (heightStored) {
      document.body.style.minHeight = storedHeight ?? '';
      heightStored = false;
    }
  }

  function onOutsideClick(evt: MouseEvent) {
    if (!active || keptOpen || root.contains(evt.target as Node)) {
      return;
    }
    close();
  }

  function onMessage(evt: MessageEvent) {
    if (!isFromParent(evt) || !parseMessage(evt).clickOutside || !active || keptOpen) {
      return;
    }
    close();
  }

  return {
    update(next: DropdownProps) {
      props = next;
      render();
    },
    destroy() {
      destroyed = true;
      // a panel kept open can be removed while open, for example when the reader signs out on the
      // token step, so it stops its timer and puts the page height back itself
      if (active) {
        active = false;
        content?.destroy();
        content = null;
      }
      stopWatching();
      document.removeEventListener('click', onOutsideClick, { capture: true });
      window.removeEventListener('message', onMessage);
    },
  };
}
