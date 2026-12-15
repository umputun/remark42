import { defineMessages, intl, setIntl } from './common/intl.ts';
import { getDirection } from './common/direction.ts';
import { getDocumentLang } from './common/document-lang.ts';
import { loadLocale } from './utils/loadLocale.ts';
import { isFromParent, parseMessage, postMessageToParent, updateIframeHeight } from './utils/post-message.ts';
import { mountRoot } from './components/root/root-element.ts';
import { mountProfile } from './components/profile/profile-element.ts';
import { NODE_ID, THEMES } from './common/constants.ts';
import type { Config, Theme } from './common/types.ts';
import { StaticStore } from './common/static-store.ts';
import { getConfig } from './common/api.ts';
import { element, focusLost, placeChildren } from './common/dom.ts';
import { buttonElement } from './components/button/button-element.ts';
import { preloaderElement } from './components/preloader-element.ts';
import { extractErrorMessageFromResponse } from './utils/errorUtils.ts';
import { fetchHiddenUsers, followHiddenUsersAcrossFrames, followReaderAcrossFrames, setTheme } from './state/user.ts';
import { restoreCollapsedThreads } from './state/thread.ts';
import { locale, rawParams, theme } from './common/settings.ts';
import { markSiteFills, passedNames } from './common/site-fills.ts';

if (document.readyState === 'loading') {
  document.addEventListener('DOMContentLoaded', init);
} else {
  init();
}

// the embed script resolves 'auto' before posting, so the document only ever receives light or dark
function isTheme(value: unknown): value is Theme {
  return THEMES.includes(value as Theme);
}

/** marks the button fills a site set, read from the widget's node, which the buttons are inside */
function markFills() {
  markSiteFills(
    document.documentElement,
    document.getElementById(NODE_ID) ?? document.body,
    passedNames(window.name),
  );
}

function applyTheme(next: Theme) {
  document.body.classList.toggle('dark', next === 'dark');
  // global.css and custom-properties.css key each theme's own colors on these classes, on the
  // element a site's custom_properties are set on, so a site's value wins in both themes
  document.documentElement.classList.toggle('light', next === 'light');
  document.documentElement.classList.toggle('dark', next === 'dark');
  document.documentElement.style.colorScheme = next;
  markFills();
  // the widget draws from the state, whose initial theme is the URL's
  setTheme(next);
}

async function init(): Promise<void> {
  const node = document.getElementById(NODE_ID);

  markFills();
  // a value custom.css gives the fills applies once that stylesheet has loaded
  window.addEventListener('load', () => markFills(), { once: true });

  if (!node) {
    throw new Error("Remark42: Can't find root node.");
  }

  // before the await below: a theme the parent posts while the locale loads would otherwise reach
  // no listener. The parent can flip it at any time after that too
  window.addEventListener('message', (evt) => {
    if (!isFromParent(evt)) {
      return;
    }

    const data = parseMessage(evt);

    if (isTheme(data.theme)) {
      applyTheme(data.theme);
    }
  });

  // the inline listener in iframe.html keeps the latest theme the parent posted before this bundle
  // ran; the URL only has the one the iframe was built with
  const current = window.remark_config?.theme;
  applyTheme(isTheme(current) ? current : theme);

  const messages = await loadLocale(locale).catch(() => ({}));
  // before the configuration: a failure to get it is said in the reader's language
  setIntl(locale, messages);

  // locale is fixed for the life of the page (no message updates it after init), so this only
  // needs to run once, unlike the theme above which a parent page can flip at any time
  document.documentElement.dir = getDirection(locale);
  // an empty catalogue means the widget shows English, either chosen or because the catalogue failed to load
  document.documentElement.lang = Object.keys(messages).length > 0 ? getDocumentLang(locale) : 'en';

  fetchHiddenUsers();
  restoreCollapsedThreads();
  if (rawParams.page !== 'profile') {
    followReaderAcrossFrames();
    followHiddenUsersAcrossFrames();
  }

  // the preloader stays until the configuration comes, and the widget is drawn in its place
  const config = await loadConfig(node);
  node.innerHTML = '';
  StaticStore.config = {
    ...config,
    simple_view: config.simple_view || rawParams.simple_view === 'true',
  };

  // the page embedding the widget names this frame for a screen reader; only the document knows the
  // reader's language
  postMessageToParent({
    frameTitle: `${
      intl.formatMessage(rawParams.page === 'profile' ? frameNames.profile : frameNames.comments)
    } | Remark42`,
  });
  if (rawParams.page === 'profile') {
    drawProfile(node);
  } else {
    mountRoot(node);
  }
}

/**
 * Asks for the instance's configuration until it comes. Nothing is drawn without it: the comments
 * frame says the request failed and offers Retry, and the profile, opened over the page, is
 * closed, since the page has no other way for the reader to leave it.
 */
function loadConfig(node: HTMLElement): Promise<Config> {
  return new Promise((resolve) => {
    const attempt = (focus: boolean) =>
      getConfig().then(resolve, (err) => {
        if (rawParams.page === 'profile') {
          postMessageToParent({ profile: null });
          return;
        }
        showConfigError(node, err, focus, (held) => {
          placeChildren(node, [preloaderElement('preloader_view_iframe')]);
          attempt(held);
        });
      });
    attempt(false);
  });
}

/** the message of a failed request for the configuration, with the button that asks again */
function showConfigError(node: HTMLElement, err: unknown, focus: boolean, retry: (held: boolean) => void) {
  const button = buttonElement({ className: 'root-more-comments' });
  button.textContent = intl.formatMessage(frameNames.retry);
  // the frame follows the message's height, which changes as the window does, until Retry replaces it
  const heightObserver = new ResizeObserver(() => updateIframeHeight());
  button.addEventListener('click', () => {
    heightObserver.disconnect();
    retry(document.activeElement === button);
  }, { once: true });
  placeChildren(node, [
    element('div', { class: 'auth-error', role: 'alert' }, [extractErrorMessageFromResponse(err, intl)]),
    button,
  ]);
  // a Retry that held the focus gives it to the next one when the request fails again, unless the
  // reader has moved on meanwhile
  if (focus && focusLost(document)) {
    button.focus();
  }
  // the root reports the height once it is drawn, and here it is not
  heightObserver.observe(document.body);
}

/** The profile draws nothing until there is somebody to show, and then places itself here. */
function drawProfile(node: HTMLElement) {
  const anchor = document.createTextNode('');
  node.append(anchor);
  mountProfile(anchor);
}

const frameNames = defineMessages({
  comments: { id: 'user.comments', defaultMessage: 'Comments' },
  profile: { id: 'profile.title', defaultMessage: 'Profile' },
  // the root's, for a failed first load of the comments
  retry: { id: 'retry', defaultMessage: 'Retry' },
});
