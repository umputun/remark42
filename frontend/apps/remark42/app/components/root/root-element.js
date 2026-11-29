// The comments widget in plain JavaScript: the auth panel, the form for a new comment, the pinned
// comments, the sort picker and the threads, kept in step with the store as the preact Root was.

import '../../styles/global.css';
import { classes, placeChildren } from '../../common/dom.js';
import { getDirection } from '../../common/direction.ts';
import { defineMessages } from '../../common/intl-message.ts';
import { COMMENT_NODE_CLASSNAME_PREFIX, IS_MOBILE, MAX_SHOWN_ROOT_COMMENTS } from '../../common/constants.ts';
import { maxShownComments, noFooter, url } from '../../common/settings.ts';
import { getComment, getPreview, uploadImage } from '../../common/api.ts';
import {
  blockUser,
  fetchBlockedUsers,
  fetchUser,
  hideUser,
  signout,
  unblockUser,
  unhideUser,
} from '../../store/user/actions.ts';
import { addComment, fetchComments, loadMoreComments, updateSorting } from '../../store/comments/actions.ts';
import { setCommentsReadOnlyState } from '../../store/post-info/actions.ts';
import { isUserAnonymous } from '../../utils/isUserAnonymous.ts';
import { isFromParent, parseMessage, postMessageToParent, updateIframeHeight } from '../../utils/post-message.ts';
import { answerReaderAsks } from '../../utils/reader.ts';
import { buttonElement } from '../auth/components/button-element.js';
import { signInDeps } from '../auth/sign-in-deps.ts';
import { mountAuthPanel } from '../auth-panel/panel.js';
import { mountCommentForm } from '../comment-form/comment-form-element.js';
import { nextTextareaId, subscribeByEmailArgs, subscribeByTelegramArgs } from '../comment-form/form-deps.ts';
import { loadEmoji } from '../comment-form/emoji-data.ts';
import { mountConnectedComment } from '../comment/connect.ts';
import { preloaderElement } from '../preloader-element.js';
import { mountSettings } from '../settings/user-lists.js';
import { mountSortPicker } from '../sort-picker-element.js';
import { isThreadShown, mountThread } from '../thread/thread-element.js';
import styles from './root.module.css';

/** @typedef {import('../../store/index.ts').Store} Store */
/** @typedef {import('../../store/index.ts').StoreState} StoreState */

const messages = defineMessages({
  pinnedComments: {
    id: 'root.pinned-comments',
    defaultMessage: 'Pinned comments',
  },
  showMore: {
    id: 'root.show-more',
    defaultMessage: 'Show more',
  },
  poweredBy: {
    id: 'root.powered-by',
    defaultMessage: 'Powered by <a>Remark42</a>',
  },
});

/**
 * The top of the thread a reply to a collapsed comment is in, from the id in a link.
 *
 * @param {string} hash
 * @param {StoreState} state
 */
function getCollapsedParent(hash, state) {
  /** @type {Record<string, string>} */
  const parents = {};
  for (const [key, children] of Object.entries(state.comments.childComments)) {
    children.forEach((child) => (parents[child] = key));
  }
  let id = hash.replace(`#${COMMENT_NODE_CLASSNAME_PREFIX}`, '');
  while (parents[id]) {
    id = parents[id];
  }
  return id;
}

/**
 * The ids of the threads, each once. A thread the store holds twice, as an answer racing a reload
 * can leave it, is one thread: it takes one place in the page and in the count of threads shown.
 *
 * @param {StoreState} state
 * @returns {string[]}
 */
function threadIds(state) {
  return Array.from(new Set(state.comments.topComments));
}

/**
 * Comments around the given one, in the order they appear: as many each way as the screen could
 * hold, counting each as half the height of a placeholder so that short comments still fill it.
 *
 * @param {Element} comment
 * @returns {Set<string>}
 */
function getCommentsAround(comment) {
  const all = Array.from(document.querySelectorAll(`article[id^="${COMMENT_NODE_CLASSNAME_PREFIX}"]`));
  const index = all.indexOf(comment);
  const reach = Math.ceil(window.screen.height / 50);

  return new Set(
    all
      .slice(Math.max(0, index - reach), index + reach + 1)
      .map((node) => node.id.slice(COMMENT_NODE_CLASSNAME_PREFIX.length))
  );
}

/**
 * A part drawn into an element of its own, made when it is first wanted and destroyed when it is
 * not wanted any more. `element` gives the element to put on the page, and `settle` draws the part
 * into it once it is there: a part measures what it draws, and nothing measures off the page.
 *
 * @template {{ destroy(): void }} P
 * @param {() => HTMLElement} make
 * @param {(root: HTMLElement) => P} mount
 * @param {() => void} [onGone]  called when a part that was drawn is destroyed
 */
function slot(make, mount, onGone) {
  /** @type {{ root: HTMLElement, part: P | null } | null} */
  let current = null;

  function destroy() {
    if (current?.part) {
      current.part.destroy();
      onGone?.();
    }
    current = null;
  }

  return {
    /**
     * @param {boolean} wanted
     * @returns {HTMLElement | null}  the element to place, or null when the part is not wanted
     */
    element(wanted) {
      if (!wanted) {
        destroy();
        return null;
      }
      current ??= { root: make(), part: null };
      return current.root;
    },
    /** @param {(part: P) => void} [refresh]  brings a part already drawn up to date */
    settle(refresh) {
      if (!current) {
        return;
      }
      if (current.part) {
        refresh?.(current.part);
      } else {
        current.part = mount(current.root);
      }
    },
    destroy,
  };
}

/** @param {keyof HTMLElementTagNameMap} tag */
const blank = (tag) => () => document.createElement(tag);

/**
 * @typedef {object} RootDeps
 * @property {Store} store
 * @property {import('../../common/intl-message.ts').IntlShape} intl
 */

/**
 * Draws the widget into an empty element and keeps it in step with the store until destroyed.
 *
 * @param {HTMLElement} node  the element the widget is drawn in; it holds the widget alone
 * @param {RootDeps} deps
 */
export function mountRoot(node, deps) {
  const { store, intl } = deps;
  const { dispatch } = store;

  let isUserLoading = true;
  // without max_shown_comments a phone starts with the first MAX_SHOWN_ROOT_COMMENTS and a desktop
  // with every comment loaded, as before the setting applied to desktop
  let commentsShown = maxShownComments ?? (IS_MOBILE ? MAX_SHOWN_ROOT_COMMENTS : Infinity);
  let isLoadingMore = false;
  let wasSomeoneUnblocked = false;
  let isSettingsVisible = false;
  /** @type {ReadonlySet<string>} */
  let revealedComments = new Set();
  let destroyed = false;
  /** @type {Set<number>} the timers a link to a comment set, cleared on destroy */
  const timers = new Set();
  /**
   * @param {() => void} fn
   * @param {number} [ms]
   */
  const later = (fn, ms = 0) => {
    const id = window.setTimeout(() => {
      timers.delete(id);
      fn();
    }, ms);
    timers.add(id);
  };

  const signInFor = () => signInDeps(intl, store.getState().theme, dispatch);

  const widget = document.createElement('div');
  node.append(widget);

  const preloader = slot(
    () => preloaderElement(styles.preloader),
    () => ({ destroy() {} })
  );

  const authPanelProps = () => {
    const state = store.getState();
    return {
      user: state.user,
      hiddenUsers: state.hiddenUsers,
      isCommentsDisabled: Boolean(state.info.read_only),
      postInfo: state.info,
      signout: () => dispatch(signout()),
      onBlockedUsersShow,
      onBlockedUsersHide,
      onCommentsChangeReadOnlyMode: (/** @type {boolean} */ readOnly) => dispatch(setCommentsReadOnlyState(readOnly)),
    };
  };
  const authPanel = slot(blank('div'), (root) => mountAuthPanel(root, authPanelProps(), signInFor()));

  const main = document.createElement('div');

  const settingsProps = () => {
    const state = store.getState();
    return {
      theme: state.theme,
      intl,
      user: state.user,
      hiddenUsers: state.hiddenUsers,
      blockedUsers: state.bannedUsers,
      blockUser: (/** @type {string} */ id, /** @type {string} */ name, /** @type {any} */ ttl) =>
        dispatch(blockUser(id, name, ttl)),
      unblockUser: (/** @type {string} */ id) => dispatch(unblockUser(id)),
      hideUser: (/** @type {import('../../common/types.ts').User} */ user) => dispatch(hideUser(user)),
      unhideUser: (/** @type {string} */ id) => dispatch(unhideUser(id)),
      onUnblockSomeone: () => {
        wasSomeoneUnblocked = true;
      },
    };
  };
  const settings = slot(blank('div'), (root) => mountSettings(root, settingsProps()));

  /** @type {string | null} */
  let textareaId = null;
  const formArgs = () => {
    const state = store.getState();
    const { user, theme } = state;
    const imageUploadHandler = isUserAnonymous(user) ? undefined : uploadImage;
    textareaId ??= nextTextareaId();
    /** @type {Parameters<typeof mountCommentForm>[1]} */
    const props = {
      id: encodeURI(url || ''),
      textareaId,
      user,
      mix: styles.input,
      mode: 'main',
      theme,
    };
    /** @type {Parameters<typeof mountCommentForm>[2]} */
    const formDeps = {
      intl,
      onSubmit: (text, title) => dispatch(addComment(text, title)),
      getPreview: (text) => getPreview(text),
      uploadImage: imageUploadHandler && ((image) => imageUploadHandler(image)),
      loadEmoji: () => loadEmoji(),
      theme,
      signIn: signInFor(),
      rss: { props: { userId: user?.id ?? null, theme }, intl },
      email: subscribeByEmailArgs(user, theme, intl, dispatch),
      telegram: subscribeByTelegramArgs(user, theme, intl),
    };
    return /** @type {const} */ ([props, formDeps]);
  };
  const form = slot(
    blank('div'),
    (root) => mountCommentForm(root, ...formArgs()),
    () => {
      // a form that comes back is a new form, and takes a new id
      textareaId = null;
    }
  );

  const pinnedRegion = document.createElement('div');
  pinnedRegion.className = styles.pinnedComments;
  pinnedRegion.setAttribute('role', 'region');
  /** @type {Map<string, { article: HTMLElement, part: ReturnType<typeof mountConnectedComment> }>} */
  const pinned = new Map();

  const sortPickerBox = document.createElement('div');
  sortPickerBox.className = styles.sortPicker;
  sortPickerBox.setAttribute('data-nosnippet', 'true');
  const sortProps = () => ({
    sort: store.getState().comments.sort,
    onChange: (/** @type {import('../../common/types.ts').Sorting} */ next) => dispatch(updateSorting(next)),
  });
  const sortPicker = slot(blank('span'), (root) => {
    const picker = mountSortPicker(root, sortProps(), intl);
    // the picker holds nothing to let go of
    return { update: picker.update, destroy() {} };
  });

  const threadsBox = document.createElement('div');
  threadsBox.className = styles.threads;
  const threadList = document.createElement('div');
  // the list holds the threads only: the preloader and the button below are not its items
  threadList.setAttribute('role', 'list');
  /** @type {Map<string, { item: HTMLElement, part: ReturnType<typeof mountThread> }>} */
  const threads = new Map();
  const commentsPreloader = slot(
    () => preloaderElement(styles.preloader),
    () => ({ destroy() {} })
  );
  const showMoreButton = buttonElement({ className: styles.moreComments });
  const showMoreText = document.createElement('span');
  showMoreText.setAttribute('data-nosnippet', 'true');
  showMoreButton.append(showMoreText);
  showMoreButton.addEventListener('click', () => showMore());

  const footer = document.createElement('p');
  footer.className = styles.copyright;
  footer.setAttribute('role', 'contentinfo');
  const footerText = document.createElement('span');
  footerText.setAttribute('data-nosnippet', 'true');
  footer.append(footerText);
  const powered = intl.formatMessage(messages.poweredBy, {
    a: (/** @type {string} */ title) => {
      const link = document.createElement('a');
      link.className = styles.copyrightLink;
      link.href = 'https://remark42.com/';
      link.textContent = title;
      return link;
    },
  });
  footerText.append(...(typeof powered === 'string' ? [powered] : powered));

  const threadDeps = { store, intl, revealed: () => revealedComments };

  function destroyThreads() {
    for (const { part } of threads.values()) {
      part.destroy();
    }
    threads.clear();
  }

  function destroyPinned() {
    for (const { part } of pinned.values()) {
      part.destroy();
    }
    pinned.clear();
  }

  /**
   * The pinned comments to show.
   *
   * @param {StoreState} state
   */
  function pinnedShown(state) {
    return state.comments.pinnedComments
      .map((id) => state.comments.allComments[id])
      .filter((comment) => !comment.hidden);
  }

  /**
   * Draws the pinned comments into their region, which is on the page.
   *
   * @param {ReturnType<typeof pinnedShown>} shown
   */
  function renderPinned(shown) {
    const ids = new Set(shown.map((comment) => comment.id));
    for (const [id, { part }] of pinned) {
      if (!ids.has(id)) {
        part.destroy();
        pinned.delete(id);
      }
    }
    pinnedRegion.setAttribute('aria-label', intl.formatMessage(messages.pinnedComments));
    for (const comment of shown) {
      /** @type {import('../comment/connect.ts').OwnProps} */
      const own = { view: 'pinned', data: comment, level: 0, disabled: true, mix: styles.pinnedComment };
      const drawn = pinned.get(comment.id);
      if (drawn) {
        drawn.part.update(own);
      } else {
        const article = pinnedRegion.appendChild(document.createElement('article'));
        pinned.set(comment.id, { article, part: mountConnectedComment(article, own, { store, intl, forms: true }) });
      }
    }
    placeChildren(
      pinnedRegion,
      shown.map((comment) => /** @type {HTMLElement} */ (pinned.get(comment.id)?.article))
    );
  }

  /**
   * Puts the threads, or the preloader in their place, and the button for more into their box,
   * which is on the page, and draws the threads into it.
   *
   * @param {StoreState} state
   */
  function renderThreads(state) {
    const topComments = threadIds(state);
    const countLeft = state.comments.page.countLeft;
    const hasHiddenComments = commentsShown < topComments.length;
    const renderComments = hasHiddenComments ? topComments.slice(0, commentsShown) : topComments;
    const isShowMoreButtonVisible = hasHiddenComments || countLeft > 0;

    if (state.comments.isFetching) {
      destroyThreads();
      placeChildren(threadsBox, [/** @type {Node} */ (commentsPreloader.element(true))]);
      commentsPreloader.settle();
      return;
    }
    commentsPreloader.element(false);

    /** @type {Node[]} */
    const children = [];
    if (renderComments.length > 0) {
      children.push(threadList);
    }
    if (isShowMoreButtonVisible) {
      showMoreButton.disabled = isLoadingMore;
      showMoreText.textContent = intl.formatMessage(messages.showMore);
      children.push(showMoreButton);
    }
    placeChildren(threadsBox, children);

    const drawn = renderComments.filter((id) => isThreadShown(state, id));
    const ids = new Set(drawn);
    for (const [id, { part }] of threads) {
      if (!ids.has(id)) {
        part.destroy();
        threads.delete(id);
      }
    }
    for (const id of drawn) {
      const thread = threads.get(id);
      if (thread) {
        thread.part.update();
      } else {
        // put on the page before it is drawn; placeChildren puts it in its place below
        const item = threadList.appendChild(document.createElement('div'));
        threads.set(id, { item, part: mountThread(item, { id, level: 0 }, threadDeps) });
      }
    }
    placeChildren(
      threadList,
      drawn.map((id) => /** @type {HTMLElement} */ (threads.get(id)?.item))
    );
  }

  function render() {
    if (destroyed) {
      return;
    }
    const state = store.getState();

    widget.setAttribute('dir', getDirection(intl.locale));
    widget.className = classes(styles.root, state.theme === 'dark' ? styles.themeDark : styles.themeLight, state.theme);

    // the elements go on the page first, and the parts are drawn into them after
    /** @type {Node[]} */
    const children = [];
    /** @type {Node[]} */
    const inMain = [];
    /** @type {ReturnType<typeof pinnedShown>} */
    let pinnedComments = [];
    let mainShown = false;
    if (isUserLoading) {
      children.push(/** @type {Node} */ (preloader.element(true)));
      authPanel.element(false);
      settings.element(false);
      form.element(false);
    } else {
      preloader.element(false);
      children.push(/** @type {Node} */ (authPanel.element(true)), main);

      if (isSettingsVisible) {
        form.element(false);
        sortPicker.element(false);
        destroyThreads();
        destroyPinned();
        commentsPreloader.element(false);
        inMain.push(/** @type {Node} */ (settings.element(true)));
      } else {
        mainShown = true;
        settings.element(false);
        const formRoot = form.element(!state.info.read_only);
        if (formRoot) {
          inMain.push(formRoot);
        }
        pinnedComments = pinnedShown(state);
        if (pinnedComments.length > 0) {
          inMain.push(pinnedRegion);
        }
        inMain.push(sortPickerBox, threadsBox);
        placeChildren(sortPickerBox, [/** @type {Node} */ (sortPicker.element(true))]);
      }
      placeChildren(main, inMain);
    }
    if (!noFooter) {
      children.push(footer);
    }
    placeChildren(widget, children);

    preloader.settle();
    authPanel.settle((panel) => panel.update(authPanelProps(), signInFor()));
    settings.settle((part) => part.update(settingsProps()));
    form.settle((part) => part.update(...formArgs()));
    sortPicker.settle((part) => part.update(sortProps(), intl));
    if (mainShown) {
      renderPinned(pinnedComments);
      renderThreads(state);
    }
  }

  // the parent page is told the height only once the global preloader is replaced with content,
  // so the page never shrinks the frame to the preloader's size
  /** @type {ResizeObserver | null} */
  let heightObserver = null;
  function startHeightReporting() {
    if (heightObserver || destroyed) {
      return;
    }
    updateIframeHeight();
    heightObserver = new ResizeObserver(() => updateIframeHeight());
    heightObserver.observe(document.body);
  }

  async function onBlockedUsersShow() {
    const { user } = store.getState();
    if (user && user.admin) {
      await dispatch(fetchBlockedUsers());
    }
    isSettingsVisible = true;
    render();
  }

  async function onBlockedUsersHide() {
    // the comments of someone unblocked are shown again
    if (wasSomeoneUnblocked) {
      dispatch(fetchComments({ keepLoaded: true }));
    }
    wasSomeoneUnblocked = false;
    isSettingsVisible = false;
    render();
  }

  /** reveals the loaded threads that are hidden, and once there are none, loads the next page */
  function showMore() {
    const loaded = threadIds(store.getState()).length;
    const shown = commentsShown;

    if (shown < loaded) {
      commentsShown = shown + MAX_SHOWN_ROOT_COMMENTS;
      render();
      return;
    }

    isLoadingMore = true;
    render();
    /** @type {Promise<unknown>} */ (dispatch(loadMoreComments()))
      .then(
        () => {
          commentsShown = Math.max(shown, loaded) + MAX_SHOWN_ROOT_COMMENTS;
          render();
        },
        // the button stays for another try
        (err) => console.error('Remark42: failed to load more comments', err)
      )
      .finally(() => {
        isLoadingMore = false;
        render();
      });
  }

  /** @param {string} hash */
  function toMessage(hash) {
    // the hash comes from the embedding page and the answer goes back to it, so it is looked up
    // as the comment id it stands for and never as a selector, which could match anything in here
    const target = document.getElementById(hash.slice(1));
    if (!target) {
      return;
    }

    // comments out of view are placeholders that grow once they come into view, and the frame
    // reports its height only while it is on screen. Scrolled to placeholder positions on a page
    // still sized for the preloader, the host page stops short with its footer in view and then
    // grows under the reader. So the comments the reader will see are drawn first, and the height
    // they take goes out before the position, both measured now.
    revealedComments = getCommentsAround(target);
    render();
    const comment = document.getElementById(hash.slice(1));
    if (!comment) {
      return;
    }
    updateIframeHeight();
    postMessageToParent({ scrollTo: comment.getBoundingClientRect().top });
    comment.classList.add('comment_highlighting');
    later(() => {
      comment.classList.remove('comment_highlighting');
    }, 5e3);
  }

  /**
   * `restLoaded` is set when the thread was loaded to its end for this link, which happens once
   *
   * @param {(Event & { newURL: string }) | undefined} [e]
   * @param {boolean} [restLoaded]
   */
  function checkUrlHash(e, restLoaded = false) {
    if (destroyed) {
      return;
    }
    const hash = e ? `#${e.newURL.split('#')[1]}` : window.location.hash;

    if (hash.indexOf(`#${COMMENT_NODE_CLASSNAME_PREFIX}`) !== 0) {
      return;
    }
    if (e) e.preventDefault();

    if (document.getElementById(hash.slice(1))) {
      toMessage(hash);
      return;
    }
    const state = store.getState();
    const id = getCollapsedParent(hash, state);
    const topComments = threadIds(state);
    if (!restLoaded && topComments.indexOf(id) === -1 && state.comments.page.countLeft > 0) {
      // the comment is on a page not loaded yet: the rest of the thread comes first, and then the
      // link is followed again from the location, which holds the same hash. Only for a comment of
      // this thread: with several widgets on the page the link reaches all of them, and the others
      // would load their whole threads for a comment none of them holds
      getComment(hash.slice(COMMENT_NODE_CLASSNAME_PREFIX.length + 1)).then(
        () => {
          // a widget gone while the server answered loads nothing more
          if (destroyed) {
            return undefined;
          }
          return /** @type {Promise<unknown>} */ (dispatch(loadMoreComments({ rest: true }))).then(
            () => checkUrlHash(undefined, true),
            (err) => console.error('Remark42: failed to load the linked comment', err)
          );
        },
        () => undefined
      );
      return;
    }
    const indexHash = topComments.findIndex((item) => item === id);
    const multiplierCollapsed = Math.ceil(indexHash / MAX_SHOWN_ROOT_COMMENTS);
    commentsShown += MAX_SHOWN_ROOT_COMMENTS * multiplierCollapsed;
    render();
    later(() => toMessage(hash), 500);
  }

  const onHashChange = (/** @type {Event} */ e) => checkUrlHash(/** @type {Event & { newURL: string }} */ (e));

  /** @param {MessageEvent} event */
  function onMessage(event) {
    if (!isFromParent(event)) {
      return;
    }
    const data = parseMessage(event);
    // the theme is applied, store included, by the listener in remark.ts, which is in place before
    // the widget is drawn. The profile asking for a sign-out: nothing has been ended yet, so the
    // request is made here
    if (data.signout === true) {
      dispatch(signout());
    }
  }

  // subscribed before the first drawing, so a dispatch made while the widget is drawn is drawn too
  const unsubscribe = store.subscribe(render);
  render();

  // if the user fetch hangs, the preloader's height is reported anyway, so the parent page is not
  // left with an unbounded frame
  const heightFallbackTimeout = window.setTimeout(startHeightReporting, 5000);

  const userLoading = /** @type {Promise<unknown>} */ (dispatch(fetchUser())).finally(() => {
    isUserLoading = false;
    render();
    startHeightReporting();
  });
  Promise.all([userLoading, dispatch(fetchComments())]).finally(() => {
    if (destroyed) {
      return;
    }
    later(() => checkUrlHash());
    window.addEventListener('hashchange', onHashChange);
  });

  window.addEventListener('message', onMessage);
  const stopAnsweringReaderAsks = answerReaderAsks(() => store.getState().user);

  return {
    destroy() {
      destroyed = true;
      unsubscribe();
      window.clearTimeout(heightFallbackTimeout);
      timers.forEach((id) => window.clearTimeout(id));
      timers.clear();
      heightObserver?.disconnect();
      stopAnsweringReaderAsks();
      window.removeEventListener('message', onMessage);
      window.removeEventListener('hashchange', onHashChange);
      destroyThreads();
      destroyPinned();
      authPanel.destroy();
      settings.destroy();
      form.destroy();
      sortPicker.destroy();
      widget.remove();
    },
  };
}
