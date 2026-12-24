// The comments widget in plain TypeScript: the auth panel, the form for a new comment, the pinned
// comments, the sort picker and the threads, drawn from the state whenever it changes.

import {
  classes,
  element,
  FOCUSABLE,
  focusInto,
  focusLost,
  isUnavailable,
  placeChildren,
  setUnavailable,
} from '../../common/dom.ts';
import { keyedParts } from '../../common/list.ts';
import { getDirection } from '../../common/direction.ts';
import { defineMessages, intl } from '../../common/intl.ts';
import { COMMENT_NODE_CLASSNAME_PREFIX, IS_MOBILE, MAX_SHOWN_ROOT_COMMENTS } from '../../common/constants.ts';
import { maxShownComments, noFooter, siteId, url } from '../../common/settings.ts';
import { getComment } from '../../common/api.ts';
import { setRedraw, state } from '../../state/state.ts';
import { fetchBlockedUsers, fetchUser, signout } from '../../state/user.ts';
import { showNewSince, startVisit } from '../../state/visits.ts';
import { addComment, fetchComments, loadMoreComments, threadSettled } from '../../state/comments.ts';
import { isFromParent, parseMessage, postMessageToParent, updateIframeHeight } from '../../utils/post-message.ts';
import { answerReaderAsks } from '../../utils/reader.ts';
import { announce, setAnnouncer } from '../../utils/announce.ts';
import { focusProfileOpener } from '../../utils/profile-opener.ts';
import { extractErrorMessageFromResponse } from '../../utils/errorUtils.ts';
import { buttonElement } from '../auth/components/button-element.ts';
import { mountAuthPanel } from '../auth-panel/panel.ts';
import { mountCommentForm } from '../comment-form/comment-form-element.ts';
import { mountConnectedComment, type OwnProps } from '../comment/connect.ts';
import { pageComments, SCHEMA_WEB_PAGE } from '../comment/schema-item.ts';
import { preloaderElement } from '../preloader-element.ts';
import { mountSettings } from '../settings/user-lists.ts';
import { mountSortPicker } from '../sort-picker-element.ts';
import { mountThread } from '../thread/thread-element.ts';
import { unfoldForLink } from '../../state/thread.ts';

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
  heading: {
    id: 'root.heading',
    defaultMessage: 'Comments: {count}',
  },
  moreShown: {
    id: 'root.more-shown',
    defaultMessage: 'More comments are shown.',
  },
  // the profile's, for the same failure: a list that did not load and a way to ask again
  retry: { id: 'retry', defaultMessage: 'Retry' },
});

/** The comments a comment is a reply to, from its parent up to the top of its thread. */
function ancestorsOf(id: string): string[] {
  const parents: Record<string, string> = {};
  for (const [key, children] of Object.entries(state.comments.childComments)) {
    children.forEach((child) => (parents[child] = key));
  }
  const ancestors: string[] = [];
  for (let parent = parents[id]; parent && !ancestors.includes(parent); parent = parents[parent]) {
    ancestors.push(parent);
  }
  return ancestors;
}

/**
 * The ids of the threads, each once. A thread the state holds twice, as an answer racing a reload
 * can leave it, is one thread: it takes one place in the page and in the count of threads shown.
 */
function threadIds(): string[] {
  return Array.from(new Set(state.comments.topComments));
}

/**
 * A part drawn into an element of its own, made when it is first wanted and destroyed when it is
 * not wanted any more. `element` gives the element to put on the page, and `settle` draws the part
 * into it once it is there: a part measures what it draws, and nothing measures off the page.
 */
function slot<P extends { destroy(): void }>(make: () => HTMLElement, mount: (root: HTMLElement) => P) {
  let current: { root: HTMLElement; part: P | null } | null = null;

  return {
    /** @returns the element to place, or null when the part is not wanted */
    element(wanted: boolean): HTMLElement | null {
      if (!wanted) {
        current?.part?.destroy();
        current = null;
        return null;
      }
      current ??= { root: make(), part: null };
      return current.root;
    },
    /** @param refresh  brings a part already drawn up to date */
    settle(refresh?: (part: P) => void) {
      if (!current) {
        return;
      }
      if (current.part) {
        refresh?.(current.part);
      } else {
        current.part = mount(current.root);
      }
    },
  };
}

const blank = (tag: keyof HTMLElementTagNameMap) => () => element(tag);

/**
 * Draws the widget into an empty element, and again whenever the state changes.
 *
 * @param node  the element the widget is drawn in; it holds the widget alone
 */
export function mountRoot(node: HTMLElement) {
  let isUserLoading = true;
  // without max_shown_comments a phone starts with the first MAX_SHOWN_ROOT_COMMENTS and a desktop
  // with every comment loaded, as before the setting applied to desktop
  let commentsShown = maxShownComments ?? (IS_MOBILE ? MAX_SHOWN_ROOT_COMMENTS : Infinity);
  let isLoadingMore = false;
  let wasSomeoneUnblocked = false;
  let isSettingsVisible = false;

  const widget = element('div');
  node.append(widget);

  // the count heads the widget for a screen reader, which lists the headings of a page and jumps
  // between them; the page shows the count its own way, if at all
  const heading = element('h2', { class: 'root-title' });
  // what changed out of the reader's sight is said here, politely: a comment posted, a vote the
  // server refused, more comments shown. It stays on the page from the start, since a region
  // added with its text in it is not read out
  const announcements = element('div', { class: 'root-announcement', role: 'status' });
  setAnnouncer(announcements);

  const preloader = preloaderElement('root-preloader');

  const authPanelProps = () => ({
    user: state.user,
    hiddenUsers: state.hiddenUsers,
    isCommentsDisabled: Boolean(state.info.read_only),
    postInfo: state.info,
    onBlockedUsersShow,
    onBlockedUsersHide,
  });
  const authPanel = slot(blank('div'), (root) => mountAuthPanel(root, authPanelProps()));

  const main = element('div');

  const settingsProps = () => ({
    user: state.user,
    hiddenUsers: state.hiddenUsers,
    blockedUsers: state.bannedUsers,
    onUnblockSomeone: () => {
      wasSomeoneUnblocked = true;
    },
  });
  const settings = slot(blank('div'), (root) => mountSettings(root, settingsProps()));

  const formProps = (): Parameters<typeof mountCommentForm>[1] => ({
    // the drafts of every widget on this origin share one record, and two sites can show the same
    // url; the escaped site id has no '/', and reply drafts are keyed by comment ids, which have none
    id: `${encodeURIComponent(siteId)}/${encodeURI(url || '')}`,
    user: state.user,
    mix: 'root-input',
    mode: 'main',
  });
  const form = slot(
    blank('div'),
    (root) => mountCommentForm(root, formProps(), { onSubmit: (text, title) => addComment(text, title) }),
  );

  const pinnedRegion = element('div', {
    class: 'root-pinned-comments',
    role: 'region',
    'aria-label': intl.formatMessage(messages.pinnedComments),
  });
  const pinned = keyedParts(
    pinnedRegion,
    'article',
    (article, id) => mountConnectedComment(article, pinnedProps(id)),
    (part, id) => part.update(pinnedProps(id)),
  );

  const sortPickerBox = element('div', { class: 'root-sort-picker', 'data-nosnippet': 'true' });
  const sortPicker = slot(blank('span'), (root) => {
    const picker = mountSortPicker(root, state.comments.sort);
    // the picker holds nothing to let go of
    return { update: picker.update, destroy() {} };
  });

  const threadsBox = element('div', { class: 'root-threads' });
  // the list holds the threads only: the preloader and the button below are not its items
  const threadList = element('div', { role: 'list' });
  const threads = keyedParts(
    threadList,
    'div',
    (item, id) => mountThread(item, { id, level: 0 }),
    (part) => part.update(),
  );
  // the page the comments are on, for a program reading the markup: without it a search engine takes
  // the comments for the posts of a forum. It stands beside the list and names the comments by id,
  // since around the list it would count the replies in it as the page's own comments too
  const pageItem = element('div', { itemscope: true, itemtype: SCHEMA_WEB_PAGE }, [
    element('link', { itemprop: 'url', href: url }),
  ]);
  const commentsPreloader = preloaderElement('root-preloader');
  const showMoreButton = buttonElement({ className: 'root-more-comments' });
  showMoreButton.append(element('span', { 'data-nosnippet': 'true' }, [intl.formatMessage(messages.showMore)]));
  showMoreButton.addEventListener('click', () => showMore());
  // the sign-in form's error box, and a button like Show more
  const loadErrorBox = element('div', { class: 'auth-error', role: 'alert' });
  const retryButton = buttonElement({ className: 'root-more-comments' });
  retryButton.textContent = intl.formatMessage(messages.retry);
  // the link the page was opened with is followed once the thread is there, as after a first load
  retryButton.addEventListener('click', () => {
    // the button goes while the thread loads; the focus it had goes to the first thread, or back to the
    // button when the load fails again
    const held = retryButton.ownerDocument.activeElement === retryButton;
    void loadComments().then((loaded) => {
      if (held && focusLost(retryButton.ownerDocument)) {
        // an empty thread leaves the form, at the top of the widget
        const first = threadList.isConnected ? threadList.querySelector('article') : null;
        if (!loaded) {
          if (retryButton.isConnected) {
            retryButton.focus();
          }
        } else if (first) {
          focusInto(first);
        } else {
          main.querySelector<HTMLElement>(FOCUSABLE)?.focus();
        }
      }
      if (loaded) {
        window.setTimeout(() => checkUrlHash());
      }
    });
  });

  const footerText = element('span', { 'data-nosnippet': 'true' });
  // a line of the widget, not the footer of the page it is on, so it claims no landmark
  const footer = element('p', { class: 'root-copyright' }, [footerText]);
  const powered = intl.formatMessage(messages.poweredBy, {
    a: (title: string) => element('a', { class: 'root-copyright-link', href: 'https://remark42.com/' }, [title]),
  });
  footerText.append(...(typeof powered === 'string' ? [powered] : powered));

  /** The pinned comments to show. */
  function pinnedShown() {
    return state.comments.pinnedComments
      .map((id) => state.comments.allComments[id])
      .filter((comment) => !comment.hidden);
  }

  function pinnedProps(id: string): OwnProps {
    return {
      view: 'pinned',
      data: state.comments.allComments[id],
      level: 0,
      disabled: true,
      mix: 'root-pinned-comment',
    };
  }

  /**
   * Puts the threads, or the preloader in their place, and the button for more into their box,
   * which is on the page, and draws the threads into it.
   */
  function renderThreads() {
    const topComments = threadIds();
    const countLeft = state.comments.page.countLeft;
    const hasHiddenComments = commentsShown < topComments.length;
    const renderComments = hasHiddenComments ? topComments.slice(0, commentsShown) : topComments;
    const isShowMoreButtonVisible = hasHiddenComments || countLeft > 0;

    if (state.comments.isFetching) {
      threads.destroy();
      placeChildren(threadsBox, [commentsPreloader]);
      return;
    }

    // a failed load stays in view, with its Retry, until the thread loads: a comment the reader
    // posts meanwhile is drawn below it and does not stand for the thread
    const { loadError } = state.comments;
    const children: Node[] = [];
    if (loadError !== null) {
      loadErrorBox.textContent = extractErrorMessageFromResponse(loadError, intl);
      children.push(loadErrorBox, retryButton);
    }
    if (renderComments.length > 0) {
      children.push(threadList);
    }
    if (isShowMoreButtonVisible) {
      // the button keeps the focus while the next page loads
      setUnavailable(showMoreButton, isLoadingMore);
      children.push(showMoreButton);
    }
    const named = pageComments(state, renderComments);
    if (named.length > 0) {
      pageItem.setAttribute('itemref', named.map((id) => `${COMMENT_NODE_CLASSNAME_PREFIX}${id}`).join(' '));
      children.push(pageItem);
    }
    placeChildren(threadsBox, children);

    threads.update(renderComments);
  }

  function render() {
    widget.setAttribute('dir', getDirection(intl.locale));
    widget.className = classes('root', state.theme);

    heading.textContent = intl.formatMessage(messages.heading, { count: String(state.info.count) });

    // the elements go on the page first, and the parts are drawn into them after
    const children: Node[] = [heading];
    const inMain: Node[] = [];
    let pinnedComments: ReturnType<typeof pinnedShown> = [];
    let mainShown = false;
    if (isUserLoading) {
      children.push(preloader);
      authPanel.element(false);
      settings.element(false);
      form.element(false);
    } else {
      children.push(authPanel.element(true) as Node, main);

      if (isSettingsVisible) {
        form.element(false);
        sortPicker.element(false);
        threads.destroy();
        pinned.destroy();
        inMain.push(settings.element(true) as Node);
      } else {
        mainShown = true;
        settings.element(false);
        const formRoot = form.element(!state.info.read_only);
        if (formRoot) {
          inMain.push(formRoot);
        }
        pinnedComments = pinnedShown();
        if (pinnedComments.length > 0) {
          inMain.push(pinnedRegion);
        }
        inMain.push(sortPickerBox, threadsBox);
        placeChildren(sortPickerBox, [sortPicker.element(true) as Node]);
      }
      placeChildren(main, inMain);
    }
    if (!noFooter) {
      children.push(footer);
    }
    children.push(announcements);
    placeChildren(widget, children);

    authPanel.settle((panel) => panel.update(authPanelProps()));
    settings.settle((part) => part.update(settingsProps()));
    form.settle((part) => part.update(formProps()));
    sortPicker.settle((part) => part.update(state.comments.sort));
    if (mainShown) {
      // a comment the state lists twice is drawn once
      pinned.update(Array.from(new Set(pinnedComments.map((comment) => comment.id))));
      renderThreads();
    }
  }

  // the parent page is told the height only once the global preloader is replaced with content,
  // so the page never shrinks the frame to the preloader's size
  let heightObserver: ResizeObserver | null = null;
  function startHeightReporting() {
    if (heightObserver) {
      return;
    }
    updateIframeHeight();
    heightObserver = new ResizeObserver(() => updateIframeHeight());
    heightObserver.observe(document.body);
  }

  async function onBlockedUsersShow() {
    const { user } = state;
    if (user && user.admin) {
      await fetchBlockedUsers();
    }
    isSettingsVisible = true;
    render();
  }

  async function onBlockedUsersHide() {
    // the comments of someone unblocked are shown again
    if (wasSomeoneUnblocked) {
      fetchComments({ keepLoaded: true });
    }
    wasSomeoneUnblocked = false;
    isSettingsVisible = false;
    render();
  }

  /**
   * loads the first page of the thread, and says whether it came. A failure is in the state, which
   * draws it in the thread's place with a button to ask again
   */
  function loadComments(): Promise<boolean> {
    return fetchComments().then(
      () => true,
      () => false,
    );
  }

  /**
   * the first control of the root thread at `index` in the list, where the focus goes when the button that
   * showed the thread had it: the thread is drawn above the button, and the button may go
   */
  function firstThreadNotIn(before: Set<Element>) {
    return Array.from(threadList.children).find((item) => !before.has(item))?.querySelector('article') ?? null;
  }

  /**
   * moves the focus from Show more to the first thread it showed, unless the reader has moved it. A page that
   * comes can reorder the threads already loaded, so the thread is found among those not drawn before
   */
  function focusShown(before: Set<Element>) {
    const doc = showMoreButton.ownerDocument;
    if (!doc.hasFocus() || !(doc.activeElement === showMoreButton || doc.activeElement === doc.body)) {
      return;
    }
    const first = firstThreadNotIn(before);
    if (first) {
      focusInto(first);
    }
  }

  /** reveals the loaded threads that are hidden, and once there are none, loads the next page */
  function showMore() {
    if (isUnavailable(showMoreButton)) {
      return;
    }
    const loaded = threadIds().length;
    const shown = commentsShown;
    const held = showMoreButton.ownerDocument.activeElement === showMoreButton;
    const before = new Set(Array.from(threadList.children));

    if (shown < loaded) {
      commentsShown = shown + MAX_SHOWN_ROOT_COMMENTS;
      render();
      announce(intl.formatMessage(messages.moreShown));
      if (held) {
        focusShown(before);
      }
      return;
    }

    isLoadingMore = true;
    render();
    loadMoreComments()
      .then(
        (added) => {
          commentsShown = Math.max(shown, loaded) + MAX_SHOWN_ROOT_COMMENTS;
          render();
          // a page a change of sort overtook is dropped, and the thread starts again from the top
          if (added) {
            announce(intl.formatMessage(messages.moreShown));
            if (held) {
              focusShown(before);
            }
          }
        },
        // the button stays for another try
        (err) => console.error('Remark42: failed to load more comments', err),
      )
      .finally(() => {
        isLoadingMore = false;
        render();
      });
  }

  /** the scroll to a linked comment that waits for the comment to be drawn */
  let pendingScroll = 0;
  /** how many links the widget has started to follow, the last one's number */
  let linksFollowed = 0;

  function toMessage(hash: string) {
    // the hash comes from the embedding page and the answer goes back to it, so it is looked up
    // as the comment id it stands for and never as a selector, which could match anything in here
    const comment = document.getElementById(hash.slice(1));
    if (!comment) {
      return;
    }
    // the height goes out before the position, both measured now: the frame reports a change of
    // its height when the browser next lays it out, and a page still sized for less would stop
    // short of the comment
    updateIframeHeight();
    postMessageToParent({ scrollTo: comment.getBoundingClientRect().top });
    comment.classList.add('comment_highlighting');
    window.setTimeout(() => comment.classList.remove('comment_highlighting'), 5e3);
  }

  /**
   * `restTries` counts the loads of the rest of the thread made for this link, up to two. A load of
   * the thread from its start, made by a change of sort or a reload, drops or replaces the threads
   * loaded meanwhile, so a link whose comment is not drawn is followed once no such load is on its
   * way, which `settled` says. `link` numbers the link followed: a call that goes on with an older
   * one than the last stops, so a link followed meanwhile is not followed again
   */
  function checkUrlHash(
    e?: (Event & { newURL: string }) | undefined,
    restTries: number = 0,
    settled: boolean = false,
    link: number = ++linksFollowed,
  ) {
    if (link !== linksFollowed) {
      return;
    }
    const hash = e ? `#${e.newURL.split('#')[1]}` : window.location.hash;

    if (hash.indexOf(`#${COMMENT_NODE_CLASSNAME_PREFIX}`) !== 0) {
      return;
    }
    if (e) e.preventDefault();
    // a newer link wins over the scroll an older one is still waiting for
    window.clearTimeout(pendingScroll);

    const linked = hash.slice(COMMENT_NODE_CLASSNAME_PREFIX.length + 1);
    if (document.getElementById(hash.slice(1))) {
      // drawn, so nothing around it is folded, but the comment itself can be, with its text hidden
      unfoldForLink([linked]);
      toMessage(hash);
      return;
    }
    if (!settled) {
      void threadSettled().then(() => checkUrlHash(undefined, restTries, true, link));
      return;
    }
    const ancestors = ancestorsOf(linked);
    // the top of the thread the comment is in
    const id = ancestors[ancestors.length - 1] ?? linked;
    const topComments = threadIds();
    if (restTries < 2 && topComments.indexOf(id) === -1 && state.comments.page.countLeft > 0) {
      // the comment is on a page not loaded yet: the rest of the thread comes first, and then the
      // link is followed again from the location, which holds the same hash. Only for a comment of
      // this thread: with several widgets on the page the link reaches all of them, and the others
      // would load their whole threads for a comment none of them holds
      getComment(linked).then(
        () =>
          loadMoreComments({ rest: true }).then(
            () => checkUrlHash(undefined, restTries + 1, false, link),
            (err) => console.error('Remark42: failed to load the linked comment', err),
          ),
        () => undefined,
      );
      return;
    }
    // the comment and the threads around it, folded by the reader or by their score, are opened for this view
    unfoldForLink([linked, ...ancestors]);
    const indexHash = topComments.findIndex((item) => item === id);
    const multiplierCollapsed = Math.ceil(indexHash / MAX_SHOWN_ROOT_COMMENTS);
    commentsShown += MAX_SHOWN_ROOT_COMMENTS * multiplierCollapsed;
    render();
    pendingScroll = window.setTimeout(() => toMessage(hash), 500);
  }

  function onMessage(event: MessageEvent) {
    if (!isFromParent(event)) {
      return;
    }
    const data = parseMessage(event);
    // the theme is applied, state included, by the listener in remark.ts, which is in place before
    // the widget is drawn. The profile asking for a sign-out: nothing has been ended yet, so the
    // request is made here
    if (data.signout === true) {
      signout();
    }
    // the page has given the focus back to this frame: it goes to the control the profile was
    // opened with
    if (data.profileClosed === true) {
      focusProfileOpener();
    }
  }

  // set before the first drawing, so a change made while the widget is drawn is drawn too
  setRedraw(render);
  render();

  // if the user fetch hangs, the preloader's height is reported anyway, so the parent page is not
  // left with an unbounded frame
  window.setTimeout(startHeightReporting, 5000);

  // read before the thread's first load moves it. The comments are marked once the reader is known,
  // so a signed-in reader's own comments are never marked on the way
  const lastVisit = startVisit();
  const userLoading = fetchUser().finally(() => {
    isUserLoading = false;
    showNewSince(lastVisit);
    render();
    startHeightReporting();
  });
  Promise.all([userLoading, loadComments()]).finally(() => {
    window.setTimeout(() => checkUrlHash());
    window.addEventListener('hashchange', (e) => checkUrlHash(e as Event & { newURL: string }));
  });

  window.addEventListener('message', onMessage);
  answerReaderAsks(() => state.user);
}
