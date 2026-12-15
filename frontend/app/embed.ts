import { COMMENT_NODE_CLASSNAME_PREFIX, NODE_ID } from './common/constants.config.ts';
import { parseMessage, postMessageToIframe } from './utils/post-message.ts';
import { createIframe } from './utils/create-iframe.ts';
import type { Theme, ThemeSetting } from './common/types.ts';
import { closeProfile, nameProfile, openProfile, ownsWindow, profileMounted, removeProfile } from './profile.ts';

// marks the iframes this module builds, so a createInstance can tell one no widget owns any more,
// such as one copied in with the element's markup, from a loading placeholder the integrator left
const IFRAME_MARKER = 'data-remark42-iframe';

// what the 'auto' theme follows. Evaluated on the host page: inside the iframe the query reports the
// color-scheme of the iframe element, which is the theme the widget was given, not the visitor's
// preference
const DARK_SCHEME_QUERY = '(prefers-color-scheme: dark)';

type Handle = { changeTheme: (theme: ThemeSetting) => void; destroy: () => void };

// the widgets on the page, one for each element. Every createInstance installs four listeners plus
// a title observer, all closing over that call's iframe, and `detach` takes them off; given the
// iframe the next widget uses, it also removes its own. A call into an element with a widget for
// the same configuration returns that widget's handle, and any other call into it replaces the
// widget with a new iframe. A call into another element adds a widget and replaces only the one the
// script mounted by itself as it loaded, and widgets whose element has left the page: a
// single-page site that mounts into a new element on each route has no instance of those to
// destroy. `key` is the configuration the iframe was built from, without the element and the
// theme, which a handle changes in place
type Instance = {
  key: string;
  auto: boolean;
  handle: Handle;
  detach: (next?: HTMLIFrameElement) => void;
  iframe: () => HTMLIFrameElement;
};
const instances = new Map<Element, Instance>();

// the comments iframe that opened the profile overlay, which is one for the whole page
let profileOpener: HTMLIFrameElement | null = null;

if (document.readyState === 'loading') {
  document.addEventListener('DOMContentLoaded', init);
} else {
  init();
}

function init() {
  window.REMARK42 = window.REMARK42 || {};
  window.REMARK42.createInstance = (config) => createInstance(config);

  // a single-page site loads this script once, often on a route without the comments node, and
  // waits for the event to call createInstance itself later. With no element to mount into, the
  // script leaves the mounting to that call, and the event goes out even when this first call throws
  try {
    if (window.remark_config?.node != null || document.getElementById(NODE_ID)) {
      createInstance(window.remark_config, true);
    }
  } finally {
    window.dispatchEvent(new Event('REMARK42::ready'));
  }
}

// the configuration a widget is built from, as text two calls can be compared by: without the
// element, which keys the widgets, and the theme, which a handle changes without a new iframe
function mountKey(config: typeof window.remark_config): string {
  const { node: _node, theme: _theme, ...rest } = config;

  return JSON.stringify(
    Object.keys(rest)
      .sort()
      .map((name) => [name, rest[name as keyof typeof rest]]),
  );
}

// resolves 'auto' to the theme the visitor's system prefers. The widget itself only knows light and dark
function resolveTheme(theme: ThemeSetting): Theme {
  if (theme !== 'auto') {
    return theme;
  }

  return window.matchMedia?.(DARK_SCHEME_QUERY).matches ? 'dark' : 'light';
}

// the config with 'auto' resolved, for building an iframe: its URL carries the theme the document
// starts in, and the document only knows light and dark
function withResolvedTheme(config: typeof window.remark_config) {
  return config.theme ? { ...config, theme: resolveTheme(config.theme) } : config;
}

// `auto` marks the widget the script mounts by itself as it loads
function createInstance(config: typeof window.remark_config, auto = false): Handle {
  // `node` lets a single-page application mount the widget into an element it owns instead of
  // the one carrying the default id. config may be undefined here, the check below reports it
  const node = config?.node;

  if (node != null && !(node instanceof Element)) {
    throw new Error('Remark42: `node` must be a DOM element.');
  }

  const root = node ?? document.getElementById(NODE_ID);

  if (!root) {
    throw new Error("Remark42: Can't find root node.");
  }
  if (!window.remark_config) {
    throw new Error('Remark42: Config object is undefined.');
  }
  if (!window.remark_config.site_id) {
    throw new Error('Remark42: Site ID is undefined.');
  }

  config.url = (config.url || `${window.location.origin}${window.location.pathname}`).split('#')[0];
  // a copy of its own: the widget the script mounts gets window.remark_config itself, which another
  // widget's changeTheme writes to as the default for later mounts
  config = { ...config };

  const key = mountKey(config);
  const current = instances.get(root);

  // the same widget asked for again, its iframe still in place: its handle, and the theme this
  // call carries
  if (current && current.key === key && current.iframe().parentNode === root) {
    // the widgets whose element has left the page go on every call, this one included; the element
    // asked for is kept even while it is off the page, as an application may put it back
    instances.forEach((instance, element) => {
      if (element !== root && !element.isConnected) {
        instance.detach(current.iframe());
        instances.delete(element);
      }
    });
    if (!auto) {
      current.auto = false;
    }
    if (config.theme) {
      current.handle.changeTheme(config.theme);
    }
    publish();

    return current.handle;
  }

  let titleObserver: MutationObserver | null = null;
  // absent where the browser has no matchMedia, and then 'auto' stays light
  const darkScheme = window.matchMedia?.(DARK_SCHEME_QUERY);

  const iframe = createIframe(params());
  iframe.setAttribute(IFRAME_MARKER, '');

  // an iframe of this module that no widget owns any more, such as one a host page copied in with
  // the element's markup, goes, so the element shows one widget
  root.querySelectorAll<HTMLIFrameElement>(`:scope > iframe[${IFRAME_MARKER}]`).forEach((stray) => {
    if (stray !== current?.iframe()) {
      stray.remove();
    }
  });
  root.appendChild(iframe);

  // after the throwing validation above, so a rejected call leaves a working instance alone
  instances.forEach((instance, element) => {
    if (element === root || instance.auto || !element.isConnected) {
      instance.detach(iframe);
      instances.delete(element);
    }
  });

  const handle: Handle = {
    changeTheme: (theme) => {
      if (isCurrent()) {
        changeTheme(theme);
      }
    },
    destroy: () => {
      if (isCurrent()) {
        destroy();
      }
    },
  };
  instances.set(root, { key, auto, handle, detach, iframe: () => iframe });

  window.addEventListener('message', handleReceiveMessage);
  window.addEventListener('hashchange', handleHashChange);
  document.addEventListener('click', postClickOutsideToIframe);
  darkScheme?.addEventListener('change', handleSchemeChange);

  const titleElement = document.querySelector('title');

  if (titleElement) {
    // the whole title, not the node that changed: a title can be several text nodes, one of them
    // emptied while the others still name the page
    titleObserver = new MutationObserver(() => postTitleToIframe(document.title));
    titleObserver.observe(titleElement, {
      subtree: true,
      characterData: true,
      childList: true,
    });
  }

  // the configuration as it goes into an iframe URL, which cannot carry a DOM element, with the
  // theme resolved
  function params() {
    const { node: _node, ...rest } = config;

    return withResolvedTheme(rest);
  }

  function handleReceiveMessage(event: MessageEvent): void {
    // only the frames this module created. window.parent is reachable by every frame on the page,
    // an advertisement among them, and the handler below resizes the widget, scrolls the page and
    // opens the profile overlay, so an unchecked sender can drive all three. A message whose
    // sender was removed before delivery has no source, and the iframe has no contentWindow once
    // the host page drops the root without destroy(), which leaves this listener attached. No
    // source on both sides is not a match
    if (event.source === null || (event.source !== iframe.contentWindow && !ownsWindow(event.source))) {
      return;
    }
    // the profile overlay is one for the page and talks to the widget that opened it; with every
    // widget acting on its sign-out, each would end the session again
    if (event.source !== iframe.contentWindow && profileOpener !== iframe) {
      return;
    }

    const data = parseMessage(event);

    if (typeof data.height === 'number') {
      iframe.style.height = `${data.height}px`;
    }

    if (typeof data.frameTitle === 'string') {
      if (event.source === iframe.contentWindow) {
        iframe.title = data.frameTitle;
      } else {
        nameProfile(data.frameTitle);
      }
    }

    if (typeof data.scrollTo === 'number') {
      const { scrollTo } = data;
      const scroll = () => {
        // destroy() may have removed the iframe in the frames this waits for
        if (iframe.isConnected) {
          window.scrollTo(window.pageXOffset, scrollTo + iframe.getBoundingClientRect().top + window.pageYOffset);
        }
      };

      // the frame posts its new height just before this. Scrolling in the frame that applies it
      // counts everything below the iframe as shifted once the scroll brings it into view, the
      // page footer when the comment is near the end, so one frame is drawn at the new height
      // first. A hidden tab draws no frames, and a link opened in the background scrolls at once
      if (document.visibilityState === 'hidden') {
        scroll();
      } else {
        requestAnimationFrame(() => requestAnimationFrame(scroll));
      }
    }

    if (data.profileMounted === true) {
      profileMounted();
    }

    if (typeof data.profile === 'object') {
      if (data.profile === null) {
        closeProfile();
      } else {
        profileOpener = iframe;
        openProfile({ ...params(), ...data.profile }, () => profileOpener);
      }
    }

    if (data.signout === true) {
      postMessageToIframe(iframe, { signout: true });
    }

    if (data.inited === true) {
      // remove placeholder content added by the user before comments loaded
      Array.from(root!.childNodes)
        .filter((node) => node !== iframe)
        .forEach((node) => node.remove());

      postHashToIframe();
      postTitleToIframe(document.title);
      // a changeTheme made before the document loaded was posted to a frame with no one listening,
      // and the iframe URL only carries the theme it was built with
      applyTheme();
    }
  }

  function postHashToIframe(hash = window.location.hash) {
    if (!hash.startsWith(`#${COMMENT_NODE_CLASSNAME_PREFIX}`)) {
      return;
    }

    postMessageToIframe(iframe, { hash });
  }

  function handleHashChange(evt: HashChangeEvent) {
    const url = new URL(evt.newURL);

    postHashToIframe(url.hash);
  }

  function postTitleToIframe(title: string) {
    postMessageToIframe(iframe, { title });
  }

  // sets the configured theme, with 'auto' resolved, on the iframe element and posts it to the
  // document inside, which matches its own color-scheme to it
  function applyTheme() {
    if (!config.theme) {
      return;
    }

    const theme = resolveTheme(config.theme);

    iframe.style.colorScheme = theme;
    postMessageToIframe(iframe, { theme });
  }

  function handleSchemeChange() {
    if (config.theme === 'auto') {
      applyTheme();
    }
  }

  function postClickOutsideToIframe(evt: MouseEvent) {
    if (iframe.contains(evt.target as Node)) {
      return;
    }
    postMessageToIframe(iframe, { clickOutside: true });
  }

  function changeTheme(theme: ThemeSetting) {
    config.theme = theme;
    window.remark_config.theme = theme;
    applyTheme();
  }

  function detach(next?: HTMLIFrameElement) {
    if (next && next !== iframe) {
      iframe.remove();
      // the widget taking this one's place takes over the profile it opened
      if (profileOpener === iframe) {
        profileOpener = next;
      }
    }

    window.removeEventListener('message', handleReceiveMessage);
    window.removeEventListener('hashchange', handleHashChange);
    document.removeEventListener('click', postClickOutsideToIframe);
    darkScheme?.removeEventListener('change', handleSchemeChange);

    if (titleObserver) {
      titleObserver.disconnect();
      // Allow browser to drop observer and iframe captured in callback
      // to prevent attempts to send messages to detached frame
      titleObserver = null;
    }
  }

  // a handle stays with the widget it was returned for: once another widget has taken this
  // element, or this one is destroyed, its methods leave the page alone
  function isCurrent() {
    return instances.get(root!)?.handle === handle;
  }

  function destroy() {
    detach();
    instances.delete(root!);

    iframe.remove();
    // the overlay belongs to the widget that opened it; another widget's goes on
    if (profileOpener === iframe) {
      profileOpener = null;
      removeProfile();
    }
  }

  publish();

  return handle;
}

// the page-wide methods act on every widget on the page, and each handle on its own widget. The
// page-wide destroy takes both methods away once it has destroyed every widget, so every
// createInstance installs them again
function publish() {
  // TODO: These do not appear in Chrome DevTools
  window.REMARK42.changeTheme = (theme) => {
    instances.forEach((instance) => instance.handle.changeTheme(theme));
  };
  window.REMARK42.destroy = () => {
    // a copy, as each destroy takes its widget out of the map
    Array.from(instances.values()).forEach((instance) => instance.handle.destroy());
    delete window.REMARK42.changeTheme;
    delete window.REMARK42.destroy;
  };
}
