// The panel above the comments, in plain TypeScript: the signed-in user with their sign-out
// button, the sign-in form on a read-only page, the warnings about blocked cookies, and the
// settings and read-only switches. mountAuthPanel fills an element the caller owns; update()
// redraws it in place and destroy() takes the sign-in form down with it.

import { element, FOCUSABLE, focusLost, placeChildren } from '../../common/dom.ts';
import { IS_STORAGE_AVAILABLE, IS_THIRD_PARTY } from '../../common/constants.ts';
import { defineMessages, intl } from '../../common/intl.ts';
import { setCommentsReadOnlyState } from '../../state/comments.ts';
import { signout } from '../../state/user.ts';
import { getHiddenUsers } from '../../utils/hidden-users.ts';
import { postMessageToParent } from '../../utils/post-message.ts';
import { rememberProfileOpener } from '../../utils/profile-opener.ts';
import { issueReaderToken } from '../../utils/reader.ts';
import { isUserAnonymous } from '../../utils/isUserAnonymous.ts';
import { avatarElement } from '../avatar/avatar-element.ts';
import { buttonElement } from '../button/button-element.ts';
import { iconButtonElement } from '../icon-button/icon-button-element.ts';
import { signOutIcon } from '../icons.ts';
import { messages as authMessages } from '../auth/auth.messages.ts';
import { mountSignIn } from '../auth/sign-in.ts';
import type { PostInfo, User } from '../../common/types.ts';
import { webAssetUrl } from '../../common/web-asset.ts';

interface AuthPanelProps {
  user: User | null;
  /** the users this reader hid, by id */
  hiddenUsers: Record<string, unknown>;
  isCommentsDisabled: boolean;
  postInfo: PostInfo;
  onBlockedUsersShow?: () => void;
  onBlockedUsersHide?: () => void;
}

/** @param root  an empty element; its attributes and children are this component's */
export function mountAuthPanel(root: HTMLElement, initial: AuthPanelProps) {
  let props = initial;
  let settingsShown = false;

  root.className = 'auth-panel';
  root.setAttribute('data-nosnippet', 'true');

  const say = (name: keyof typeof messages) => intl.formatMessage(messages[name]);

  const userColumn = element('div', { class: 'auth-panel-column' });

  const avatar = avatarElement({ size: 20 });
  const userName = document.createTextNode('');
  const profileButton = element(
    'button',
    { class: 'auth-panel-user-button', title: intl.formatMessage(authMessages.openProfile) },
    [element('div', { class: 'auth-panel-user-avatar' }, [avatar.img]), userName],
  );
  profileButton.addEventListener('click', () => {
    // the page embedding the widget receives this message, so it names nobody: the profile frame
    // asks this frame who the reader is
    rememberProfileOpener(profileButton);
    postMessageToParent({ profile: { token: issueReaderToken() } });
  });
  const signOut = iconButtonElement();
  signOut.title = intl.formatMessage(authMessages.signout);
  signOut.append(signOutIcon('14'));
  signOut.addEventListener('click', () => signout());
  const userBox = element('div', { class: 'auth-panel-user' }, [
    profileButton,
    ' ',
    element('div', { class: 'auth-panel-user-button auth-panel-user-logout-button' }, [signOut]),
  ]);

  let signIn: { host: HTMLElement; form: ReturnType<typeof mountSignIn> } | null = null;

  const newPage = element(
    'a',
    {
      class: 'auth-panel-text-link',
      // the instance's address, path included: one served under a path keeps it in the link
      href: `${webAssetUrl('comments.html')}${window.location.search}`,
      target: '_blank',
      rel: 'noreferrer',
    },
    [say('newPage')],
  );
  const thirdParty = element('div', { class: 'auth-panel-column' }, [say('thirdPartyCookies'), ' ', newPage]);

  const cookies = element('div', { class: 'auth-panel-column' }, [say('enableCookies')]);

  const switches = element('div', { class: 'auth-panel-column auth-panel-column_separated' });
  const settings = linkButton(() => {
    if (settingsShown) {
      props.onBlockedUsersHide?.();
    } else {
      props.onBlockedUsersShow?.();
    }
    settingsShown = !settingsShown;
    render();
  });
  const settingsBox = element('span', {}, [settings]);
  const readOnly = linkButton(() => setCommentsReadOnlyState(!props.isCommentsDisabled));
  const readOnlyBox = element('span', {}, [readOnly]);
  const disabledNote = element('span', {}, [say('readOnly')]);

  render();

  function render() {
    const { user, postInfo, hiddenUsers, isCommentsDisabled } = props;
    const admin = Boolean(user?.admin);

    if (user) {
      avatar.update({ url: user.picture, size: 20, identicon: isUserAnonymous(user) });
      userName.data = user.name;
    }

    const wantsSignIn = !user && Boolean(postInfo.read_only);
    if (wantsSignIn && !signIn) {
      const host = element('div');
      signIn = { host, form: mountSignIn(host) };
    } else if (!wantsSignIn && signIn) {
      signIn.form.destroy();
      signIn = null;
    } else if (signIn) {
      signIn.form.update();
    }
    // the reader who signs out from the keyboard is not sent back to the top: the button goes, and the focus
    // goes on to the control that follows the panel, the sign-in button of the form once it is drawn
    const doc = root.ownerDocument;
    if (!user && userBox.contains(doc.activeElement)) {
      requestAnimationFrame(() => {
        if (focusLost(doc)) {
          Array.from(doc.querySelectorAll<HTMLElement>(FOCUSABLE))
            .find((el) => root.compareDocumentPosition(el) & Node.DOCUMENT_POSITION_FOLLOWING)
            ?.focus();
        }
      });
    }
    placeChildren(userColumn, user ? [userBox] : signIn ? [signIn.host] : []);

    const columns: Node[] = [userColumn];
    if (!IS_STORAGE_AVAILABLE && IS_THIRD_PARTY) {
      columns.push(thirdParty);
    }
    if (!IS_STORAGE_AVAILABLE && !IS_THIRD_PARTY) {
      columns.push(cookies);
    }
    columns.push(switches);
    placeChildren(root, columns);

    settings.textContent = say(settingsShown ? 'hideSettings' : 'showSettings');
    readOnly.textContent = say(isCommentsDisabled ? 'enableComments' : 'disableComments');

    const shown: Node[] = [];
    // a signed-in reader finds the users they hid in their profile, which reads them from the
    // browser's storage; an admin comes here for the blocked ones, and a reader who is not signed
    // in has no profile. A user that could not be stored is known to this page alone, and shown only here
    const inProfile = user && IS_STORAGE_AVAILABLE ? getHiddenUsers() : {};
    if (Object.keys(hiddenUsers).some((id) => !(id in inProfile)) || admin || settingsShown) {
      shown.push(settingsBox);
    }
    if (admin) {
      shown.push(readOnlyBox);
    }
    if (!admin && postInfo.read_only) {
      shown.push(disabledNote);
    }
    placeChildren(switches, shown);
  }

  return {
    update(next: AuthPanelProps) {
      props = next;
      render();
    },
    destroy() {
      signIn?.form.destroy();
      signIn = null;
    },
  };
}

/**
 * A button drawn as a link, working from the keyboard as a link does.
 */
function linkButton(onPress: () => void) {
  const button = buttonElement({ kind: 'link', className: 'auth-panel-admin-action' });
  button.setAttribute('role', 'link');
  button.tabIndex = 0;
  button.addEventListener('click', () => onPress());
  button.addEventListener('keypress', (evt) => {
    if (evt.key === ' ' || evt.key === 'Enter') {
      evt.preventDefault();
      onPress();
    }
  });
  return button;
}

const messages = defineMessages({
  thirdPartyCookies: {
    id: 'authPanel.disabled-cookies',
    defaultMessage: 'Enable third-party cookies to log in, or open comments in',
  },
  newPage: { id: 'authPanel.new-page', defaultMessage: 'a new page' },
  enableCookies: { id: 'authPanel.enable-cookies', defaultMessage: 'Allow cookies to log in and comment' },
  hideSettings: { id: 'authPanel.hide-settings', defaultMessage: 'Hide settings' },
  showSettings: { id: 'authPanel.show-settings', defaultMessage: 'Show settings' },
  enableComments: { id: 'authPanel.enable-comments', defaultMessage: 'Enable comments' },
  disableComments: { id: 'authPanel.disable-comments', defaultMessage: 'Disable comments' },
  readOnly: { id: 'authPanel.read-only', defaultMessage: 'Comments disabled' },
});
