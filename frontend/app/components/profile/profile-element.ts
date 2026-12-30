// The profile page in plain TypeScript: the user, their comments a page at a time, and for the
// reader's own profile the users they hid, the sign-out and the request to delete their data. mountProfile places the
// profile after a node the caller owns once there is somebody to show and keeps it current. It
// lives as long as its frame: the page closes the profile by removing the frame.

import { getUserComments } from '../../common/api.ts';
import { watchReader } from '../../common/fetcher.ts';
import { classes, element, placeChildren, setUnavailable } from '../../common/dom.ts';
import { getDirection } from '../../common/direction.ts';
import { defineMessages, intl } from '../../common/intl.ts';
import { requestDeletion } from '../../utils/email.ts';
import { parseQuery } from '../../utils/parse-query.ts';
import { setStyles } from '../../utils/set-dom-props.ts';
import { isUserAnonymous } from '../../utils/isUserAnonymous.ts';
import { getHiddenUsers } from '../../utils/hidden-users.ts';
import { IS_STORAGE_AVAILABLE } from '../../common/constants.ts';
import { isUserWebsite } from '../../common/settings.ts';
import { openReaderChannel } from '../../state/reader-sync.ts';
import { postMessageToParent } from '../../utils/post-message.ts';
import { askReader } from '../../utils/reader.ts';
import { avatarElement } from '../avatar/avatar-element.ts';
import { mountProfileWebsite } from './profile-website.ts';
import { type CommentProps, mountComment } from '../comment/comment-element.ts';
import { preloaderElement } from '../preloader-element.ts';
import { spinnerElement } from '../spinner/spinner-element.ts';
import { mountSettings } from '../settings/user-lists.ts';
import { crossIcon, signOutIcon } from '../icons.ts';
import { iconButtonElement } from '../icon-button/icon-button-element.ts';
import { buttonElement } from '../auth/components/button-element.ts';
import { messages as authMessages } from '../auth/auth.messages.ts';
import type { Comment as CommentData, Profile as ProfileUser, User } from '../../common/types.ts';

const COMMENTS_LIMIT = 10;
// the page Gravatar's own documentation names for uploading and choosing an avatar; a signed-out
// visitor is taken through the Gravatar login and returned to it
const GRAVATAR_AVATARS_URL = 'https://gravatar.com/profile/avatars';

/** Email sign-in is the only provider whose avatar is taken from Gravatar */
function isEmailUser(id: string) {
  return id.startsWith('email_');
}

/**
 * Asks the widget to sign the reader out, and the page to close the profile. The page removes this
 * frame on the message, and a logout request sent from here would go with it, so the request is
 * the widget's to make: its document stays
 */
function signout() {
  postMessageToParent({ profile: null, signout: true });
}

/** whether the profile's own slide runs, so that a transitionend is coming */
function sliding(profile: HTMLElement): boolean {
  return profile.getAnimations().some((a) => (a as CSSTransition).transitionProperty === 'transform');
}

/** @param anchor  the profile goes right after it, in the same parent */
export function mountProfile(anchor: Node) {
  const query = parseQuery();

  // the author whose name was clicked, or, when readers open their own profile, whoever the widget
  // frame answers is signed in
  let user: ProfileUser | null = query.id ? { id: query.id, name: query.name, picture: query.picture } : null;
  // only the widget frame knows whether the reader is the one shown; the page never says
  let readerId: string | undefined;
  let isCurrent = false;
  let isAdmin = false;
  let isCommentsLoading = false;
  let error = false;
  let comments: CommentData[] | null = null;
  let commentsAmount = 0;
  let skip = 0;
  let isSigningOut = false;
  // the browser is no longer signed in as the reader: the actions of the profile, which stays for an address typed in
  // it or is about to close, would go out as somebody else
  let readerLeft = false;
  // the request to delete the reader's data failed; its own flag, since the list's error comes
  // with a Retry that loads comments
  let deletionFailed = false;

  let root: HTMLDivElement | undefined;
  // the users the reader hid, on their own profile only, as the settings of the widget list them
  let hiddenUsers: HTMLElement | undefined;
  const mounted: Array<{ article: HTMLElement; comment: ReturnType<typeof mountComment> }> = [];

  const say = (name: keyof typeof messages) => intl.formatMessage(messages[name]);

  const close = iconButtonElement();
  close.title = say('close');
  close.append(crossIcon('16'));
  const closeWrapper = element('div', { class: 'profile-close-button-wrapper' }, [close]);
  closeWrapper.addEventListener('click', () => handleClickClose());

  const sidebar = element('aside');
  const header = element('header', { class: 'profile-header' });
  let avatar: ReturnType<typeof avatarElement> | undefined;
  const avatarBox = element('div', { class: 'profile-avatar' });
  const name = element('div', { class: 'profile-title profile-name' });
  const id = element('div', { class: 'profile-id' });
  // asked for once there is somebody to show; an anonymous user has none
  let website: ReturnType<typeof mountProfileWebsite> | undefined;
  const info = element('div', { class: 'profile-info' }, [name, id]);
  const signoutButton = element('button', {
    class: 'profile-signout',
    title: intl.formatMessage(authMessages.signout),
  });
  signoutButton.addEventListener('click', () => handleClickLogout());
  const signoutIcon = signOutIcon();
  let signoutSpinner: HTMLDivElement | undefined;

  const editAvatar = element('p', { class: 'profile-edit-avatar' }, [
    element('a', { href: GRAVATAR_AVATARS_URL, target: '_blank', rel: 'noopener noreferrer' }, [say('editAvatar')]),
    element('span', { class: 'profile-edit-avatar-hint' }, [say('editAvatarHint')]),
  ]);

  const content = element('section', { class: 'profile-comments' });
  const retry = buttonElement({ kind: 'link', size: 'sm' });
  retry.textContent = say('retry');
  retry.addEventListener('click', () => fetchComments());
  const errorContent = element('div', { class: 'profile-error-content' }, [
    element('p', { class: 'profile-error' }, [say('error')]),
    retry,
  ]);
  const preloader = preloaderElement('profile-preloader');

  const titleWrapper = element('div', { class: 'profile-title-wrapper' });
  const title = element('h3', { class: 'profile-title profile-comments-title' });
  // the browser suite reads the count by its class
  const counter = element('div', {
    class: 'comments-counter',
    'data-testid': 'comments-counter',
  });
  const counterWrapper = element('div', { class: 'profile-counter-wrapper' }, [counter]);
  const loadMoreWrapper = element('div', { class: 'profile-load-more-wrapper' });
  const loadMore = buttonElement({ kind: 'link', size: 'sm' });
  loadMore.textContent = say('loadMore');
  loadMore.addEventListener('click', () => fetchComments());
  let loadMoreSpinner: HTMLDivElement | undefined;
  const emptyState = element('p', { class: 'profile-emptyState' }, [say('empty')]);

  const footer = element('footer', { class: 'profile-footer' });
  const deletionError = element('p', { class: 'profile-error', role: 'alert' }, [say('error')]);
  const removeData = buttonElement({ kind: 'hollow', size: 'sm' });
  removeData.textContent = say('requestDeletion');
  removeData.addEventListener('click', () => handleClickRequestRemoveData());

  function avatarProps() {
    const shown = user as ProfileUser;
    return {
      url: shown.picture,
      size: 32,
      identicon: isUserAnonymous(shown as unknown as User),
    };
  }

  async function fetchComments() {
    const userId = user?.id;
    if (!userId) {
      return;
    }
    isCommentsLoading = true;
    error = false;
    render();

    try {
      const page = await getUserComments(userId, { skip, limit: COMMENTS_LIMIT });
      // the skip count moves on after a successful fetch, before the page is drawn
      skip += COMMENTS_LIMIT;
      comments = [...(comments || []), ...page.comments];
      commentsAmount = page.count;
    } catch {
      error = true;
    }
    isCommentsLoading = false;
    render();
  }

  function handleClickClose() {
    if (!root) {
      return;
    }
    root.classList.remove('profile_appear');
    root.classList.add('profile_disappear');
    // no transition ends when nothing slides: under reduced motion, with a site's own styles, or when the
    // opening slide has not moved yet
    if (!sliding(root)) {
      postMessageToParent({ profile: null });
      return;
    }
    // the page removes the frame on the message, so the listener goes with it. transitionend
    // bubbles, and the close button's own transition ends first. The end of the opening slide can
    // still be on its way too, and comes while the closing one runs
    root.addEventListener('transitionend', (evt) => {
      if (root && evt.target === root && !sliding(root)) {
        postMessageToParent({ profile: null });
      }
    });
  }

  function handleClickLogout() {
    if (isSigningOut || readerLeft) {
      return;
    }
    isSigningOut = true;
    render();
    signout();
  }

  async function handleClickRequestRemoveData() {
    if (isSigningOut || readerLeft) {
      return;
    }
    deletionFailed = false;
    render();
    try {
      await requestDeletion();
    } catch {
      // the reader stays signed in, so the request can be made again
      deletionFailed = true;
      render();
      return;
    }
    // it would end the session of whoever the browser is signed in as by now
    if (isSigningOut || readerLeft) {
      return;
    }
    isSigningOut = true;
    signout();
  }

  function handleKeydown(evt: KeyboardEvent) {
    if (evt.code !== 'Escape') {
      return;
    }
    postMessageToParent({ profile: null });
  }

  function commentProps(data: CommentData) {
    return {
      user: null,
      data,
      level: 0,
      view: 'user',
    } as CommentProps;
  }

  function render() {
    if (!user) {
      return;
    }
    if (!root) {
      root = element('div', { dir: getDirection(intl.locale), class: 'profile' });
      anchor.parentNode?.insertBefore(root, anchor.nextSibling);
    }

    sidebar.className = classes('profile-sidebar', isCurrent && 'profile_current');
    if (avatar) {
      avatar.update(avatarProps());
    } else {
      avatar = avatarElement(avatarProps());
      avatarBox.append(avatar.img);
    }
    name.textContent = user.name;
    id.textContent = user.id;
    if (isUserWebsite && !isUserAnonymous(user as unknown as User)) {
      const props = { userId: user.id, isCurrent, isAdmin };
      if (website) {
        website.update(props);
      } else {
        const box = element('div');
        info.append(box);
        website = mountProfileWebsite(box, props);
      }
    }

    const headerParts: Node[] = [avatarBox, info];
    if (isCurrent) {
      // the button keeps the focus until the profile closes and gives it back to the widget
      setUnavailable(signoutButton, isSigningOut || readerLeft);
      placeChildren(signoutButton, [isSigningOut ? (signoutSpinner ??= spinnerElement()) : signoutIcon]);
      headerParts.push(signoutButton);
    }
    placeChildren(header, headerParts);

    const sidebarParts: Node[] = [header];
    if (isCurrent && isEmailUser(user.id)) {
      sidebarParts.push(editAvatar);
    }

    const contentParts: Node[] = [];
    if (error && !readerLeft) {
      contentParts.push(errorContent);
    }
    if (comments === null && isCommentsLoading && !readerLeft) {
      contentParts.push(preloader);
    }
    // held comments are among those loaded for the reader, and whoever is at the browser now may be somebody else
    if (comments !== null && !readerLeft) {
      if (comments.length) {
        title.textContent = say(isCurrent ? 'myComments' : 'comments');
        placeChildren(titleWrapper, commentsAmount > 0 ? [title, counterWrapper] : [title]);
        counter.textContent = String(commentsAmount);
        contentParts.push(titleWrapper);

        // the list only grows, a page at a time
        comments.forEach((data, i) => {
          if (mounted[i]) {
            mounted[i].comment.update(commentProps(data));
          } else {
            const article = element('article');
            mounted.push({ article, comment: mountComment(article, commentProps(data)) });
          }
          contentParts.push(mounted[i].article);
        });

        if (commentsAmount > skip) {
          if (isCommentsLoading) {
            placeChildren(loadMoreWrapper, [loadMoreSpinner ??= spinnerElement('gray')]);
          } else {
            placeChildren(loadMoreWrapper, [loadMore]);
          }
          contentParts.push(loadMoreWrapper);
        }
      } else {
        contentParts.push(emptyState);
      }
    }
    // after the comments, in the part that scrolls
    if (isCurrent && hiddenUsers) {
      contentParts.push(hiddenUsers);
    }
    placeChildren(content, contentParts);
    sidebarParts.push(content);

    if (isCurrent && !isUserAnonymous(user as unknown as User)) {
      setUnavailable(removeData, readerLeft);
      placeChildren(footer, deletionFailed ? [deletionError, removeData] : [removeData]);
      sidebarParts.push(footer);
    }
    placeChildren(sidebar, sidebarParts);
    placeChildren(root, [closeWrapper, sidebar]);
  }

  /**
   * Lists the users the reader hid, once their own profile is shown and when there are any. The
   * list is the one the profile opened with: a user shown again stays in it, dimmed, with the action
   * that hides them again. The widget follows each change through the browser's storage
   */
  function listHiddenUsers() {
    if (hiddenUsers || !IS_STORAGE_AVAILABLE) {
      return;
    }
    const hidden = getHiddenUsers();
    if (Object.keys(hidden).length === 0) {
      return;
    }
    hiddenUsers = element('div');
    mountSettings(hiddenUsers, { user: null, blockedUsers: [], hiddenUsers: hidden, onUnblockSomeone: () => {} });
  }

  /** draws the profile for the first time, then lets it fade in */
  function appear() {
    const first = !root;
    render();
    // the dialog starts at its close button: the page moves the focus into this frame once it
    // shows it, and the frame's focus is where the document had it
    if (first && root) {
      // the sidebar is still outside the window, and a browser that scrolled to the button would show it
      // before it slides in, and cut its way out short
      const focusClose = () => close.focus({ preventScroll: true });
      focusClose();
      // a frame the page still hides takes no focus, so the close button takes it when the page
      // shows the frame and moves the focus into it
      window.addEventListener(
        'focus',
        () => {
          if (document.activeElement === document.body) {
            focusClose();
          }
        },
        { once: true },
      );
    }
    if (root && !root.classList.contains('profile_appear') && !root.classList.contains('profile_disappear')) {
      // the class starts the transition, so the browser first takes the profile as it is without it
      void root.offsetWidth;
      root.classList.add('profile_appear');
    }
  }

  const pageStyles = { height: '100%', padding: 0 };
  setStyles(document.documentElement, pageStyles);
  setStyles(document.body, pageStyles);
  document.addEventListener('keydown', handleKeydown);
  // the page keeps the content behind the profile in reach until now, as the frame had no way to close before
  postMessageToParent({ profileMounted: true });

  appear();
  fetchComments();

  // what the profile sends goes out as whoever the browser is signed in as. After a sign-in or a sign-out in
  // another tab, or once the server refused their session, that is not the reader it was opened for, whose name it
  // still shows
  const readerChannel = openReaderChannel(globalThis.BroadcastChannel);
  const readerGone = () => {
    if (!(isCurrent || isAdmin) || isSigningOut || readerLeft) {
      return;
    }
    readerLeft = true;
    if (website?.keepAddress()) {
      render();
    } else {
      postMessageToParent({ profile: null });
    }
  };
  if (readerChannel) {
    readerChannel.onmessage = readerGone;
  }
  const sessionGone = () => {
    readerChannel?.postMessage('expired');
    readerGone();
  };
  watchReader({ shown: () => readerId, ended: sessionGone, replaced: sessionGone });

  if (query.token) {
    askReader(query.token).then((reader) => {
      readerId = reader?.id;
      isAdmin = Boolean(reader?.admin);
      if (!query.id) {
        if (reader) {
          user = reader;
          isCurrent = true;
          listHiddenUsers();
          appear();
          fetchComments();
        } else {
          // the reader signed out before the profile asked, so there is nobody to show
          postMessageToParent({ profile: null });
        }
        return;
      }
      isCurrent = reader?.id === query.id;
      if (isCurrent) {
        listHiddenUsers();
      }
      render();
    });
  }
}

const messages = defineMessages({
  close: { id: 'profile.close', defaultMessage: 'Close profile' },
  myComments: { id: 'user.my-comments', defaultMessage: 'Your comments' },
  comments: { id: 'user.comments', defaultMessage: 'Comments' },
  loadMore: { id: 'user.load-more', defaultMessage: 'Load more' },
  empty: { id: 'empty-state', defaultMessage: 'No comments yet.' },
  error: { id: 'errors.0', defaultMessage: 'Something went wrong. Please try again a bit later.' },
  retry: { id: 'retry', defaultMessage: 'Retry' },
  editAvatar: { id: 'profile.edit-avatar', defaultMessage: 'Edit avatar' },
  editAvatarHint: {
    id: 'profile.edit-avatar-hint',
    defaultMessage:
      'The avatar comes from Gravatar for the email you sign in with. After changing it there, sign out and sign in again; a browser may still show the old one for up to a week.',
  },
  requestDeletion: { id: 'profile.request-to-delete-data', defaultMessage: 'Request deletion of my data' },
});
