import { createIntl } from 'common/intl';
import { getDirection } from 'common/direction';
import { getDocumentLang } from 'common/document-lang';
import { loadLocale } from 'utils/loadLocale';
import { parseMessage, isFromParent } from 'utils/post-message';
import { mountRoot } from 'components/root/root-element.js';
import { mountProfile } from 'components/profile/profile-element.js';
import { votesDeps } from './components/comment/connect.ts';
import { requestDeletion } from './utils/email.ts';
import { NODE_ID, THEMES } from 'common/constants';
import type { Theme } from 'common/types';
import { StaticStore } from 'common/static-store';
import { getConfig, getUserComments } from 'common/api';
import type { IntlShape } from 'common/intl';
import { fetchHiddenUsers, followReaderAcrossFrames, setTheme } from './state/user.ts';
import { restoreCollapsedThreads } from './state/thread.ts';
import { locale, theme, rawParams } from 'common/settings';

if (document.readyState === 'loading') {
  document.addEventListener('DOMContentLoaded', init);
} else {
  init();
}

// the embed script resolves 'auto' before posting, so the document only ever receives light or dark
function isTheme(value: unknown): value is Theme {
  return THEMES.includes(value as Theme);
}

function applyTheme(next: Theme) {
  document.body.classList.toggle('dark', next === 'dark');
  // global.css and custom-properties.css key each theme's own colors on these classes, on the
  // element a site's custom_properties are set on, so a site's value wins in both themes
  document.documentElement.classList.toggle('light', next === 'light');
  document.documentElement.classList.toggle('dark', next === 'dark');
  document.documentElement.style.colorScheme = next;
  // the widget draws from the state, whose initial theme is the URL's
  setTheme(next);
}

async function init(): Promise<void> {
  const node = document.getElementById(NODE_ID);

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

  node.innerHTML = '';

  // locale is fixed for the life of the page (no message updates it after init), so this only
  // needs to run once, unlike the theme above which a parent page can flip at any time
  document.documentElement.dir = getDirection(locale);
  // an empty catalogue means the widget shows English, either chosen or because the catalogue failed to load
  document.documentElement.lang = Object.keys(messages).length > 0 ? getDocumentLang(locale) : 'en';

  fetchHiddenUsers();
  restoreCollapsedThreads();
  if (rawParams.page !== 'profile') {
    followReaderAcrossFrames();
  }

  const config = await getConfig();
  StaticStore.config = {
    ...config,
    simple_view: config.simple_view || rawParams.simple_view === 'true',
  };

  const intl = createIntl(locale, messages);
  if (rawParams.page === 'profile') {
    drawProfile(node, intl);
  } else {
    mountRoot(node, { intl });
  }
}

/** The profile draws nothing until there is somebody to show, and then places itself here. */
function drawProfile(node: HTMLElement, intl: IntlShape) {
  const anchor = document.createTextNode('');
  node.append(anchor);
  mountProfile(anchor, { intl, getUserComments, requestDeletion, votes: votesDeps(intl) });
}
