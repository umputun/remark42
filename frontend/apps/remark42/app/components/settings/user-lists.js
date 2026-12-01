// The settings page of the widget, with the hidden and blocked users, in plain JavaScript.
// mountSettings fills an element the caller owns; update() redraws it in place and destroy()
// makes its buttons inert. Each button calls the handler of the latest props.
//
// The lists are the ones the page opened with. A user shown again or unblocked stays in the list,
// dimmed, with the action that takes the change back, until the page is opened again.

import { classes, element, placeChildren } from '../../common/dom.js';
import { defineMessages, intl } from '../../common/intl.ts';
import { blockUser, hideUser, unblockUser, unhideUser } from '../../state/user.ts';
import styles from './settings.module.css';

/** @typedef {import('../../common/types.ts').User} User */
/** @typedef {import('../../common/types.ts').BlockedUser} BlockedUser */

/**
 * @typedef {object} SettingsProps
 * @property {User | null} user  the reader
 * @property {readonly BlockedUser[]} blockedUsers
 * @property {Record<string, User>} hiddenUsers
 * @property {() => void} onUnblockSomeone
 */

/**
 * @param {HTMLElement} root  an empty element; its attributes and children are this component's
 * @param {SettingsProps} initial
 */
export function mountSettings(root, initial) {
  let props = initial;
  let destroyed = false;
  /** @type {Set<string>} */
  const unblocked = new Set();
  /** @type {Set<string>} */
  const unhidden = new Set();

  root.className = '';
  root.setAttribute('data-nosnippet', 'true');

  // a row for each user, a user named twice included, as a record written by something else may
  const hiddenRows = Object.values({ ...initial.hiddenUsers }).map(hiddenRow);
  const blockedRows = initial.blockedUsers.map(blockedRow);

  const hiddenSection = section(say('hiddenUsers'), say('hiddenUsersHeader'));
  const hiddenEmpty = dimmed(say('noHiddenUsers'));
  const hiddenList = list(hiddenRows);

  const blockedSection = section(say('blockedUsers'), say('blockedUsersHeader'));
  const blockedEmpty = dimmed(say('noBlockedUsers'));
  const blockedList = list(blockedRows);

  render();

  /** @param {keyof typeof messages} name @param {Record<string, string>} [values] */
  function say(name, values) {
    return /** @type {string} */ (intl.formatMessage(messages[name], values));
  }

  /** @param {User} user */
  function toggleHidden(user) {
    if (unhidden.has(user.id)) {
      unhidden.delete(user.id);
      hideUser(user);
    } else {
      unhidden.add(user.id);
      unhideUser(user.id);
      props.onUnblockSomeone();
    }
    render();
  }

  /** @param {BlockedUser} user */
  function toggleBlocked(user) {
    if (unblocked.has(user.id)) {
      if (!window.confirm(say('blockUser', { userName: user.name }))) {
        return;
      }
      unblocked.delete(user.id);
      render();
      blockUser(user.id, user.name, 'permanently');
    } else {
      if (!window.confirm(say('unblockUser', { userName: user.name }))) {
        return;
      }
      unblocked.add(user.id);
      render();
      unblockUser(user.id);
      props.onUnblockSomeone();
    }
  }

  /** @param {User} user */
  function hiddenRow(user) {
    const row = userRow(user);
    const action = actionButton(() => toggleHidden(user));
    row.node.append(row.username, action, row.idLine);
    return { user, node: row.node, username: row.username, action };
  }

  /** @param {BlockedUser} user */
  function blockedRow(user) {
    const row = userRow(user);
    const periodText = document.createTextNode('');
    const period = element('span', {}, [' ', periodText]);
    const action = actionButton(() => toggleBlocked(user));
    row.node.append(row.username, period, action, row.idLine);
    return { user, node: row.node, username: row.username, action, periodText };
  }

  /** @param {Date} time */
  function blockPeriod(time) {
    // a block more than 50 years away is taken to be permanent
    if (time.getFullYear() - new Date().getFullYear() >= 50) {
      return say('permanently');
    }
    return say('blockTime', { day: intl.formatDate(time), time: intl.formatTime(time) });
  }

  /**
   * A clickable span that works from the keyboard as well.
   *
   * @param {() => void} onPress
   */
  function actionButton(onPress) {
    const button = element('span', { class: styles.action, role: 'button', tabindex: 0 });
    const press = () => {
      if (!destroyed) {
        onPress();
      }
    };
    button.addEventListener('click', press);
    button.addEventListener('keypress', (event) => {
      if (event.key === ' ' || event.key === 'Enter') {
        event.preventDefault();
        press();
      }
    });
    return button;
  }

  function render() {
    const { user } = props;
    root.className = styles.root;

    for (const { user: hidden, username, action } of hiddenRows) {
      const shown = unhidden.has(hidden.id);
      username.className = classes(styles.username, shown && styles.invisible);
      setText(username, hidden.name ? hidden.name : say('unknown'));
      setText(action, say(shown ? 'hide' : 'show'));
    }
    placeChildren(hiddenSection.node, [hiddenSection.title, hiddenRows.length ? hiddenList : hiddenEmpty]);

    /** @type {Node[]} */
    const sections = [hiddenSection.node];
    if (user && user.admin) {
      for (const { user: blocked, username, action, periodText } of blockedRows) {
        const lifted = unblocked.has(blocked.id);
        username.className = classes(styles.username, lifted && styles.invisible);
        setText(username, blocked.name ? blocked.name : say('unknown'));
        const text = blockPeriod(new Date(blocked.time));
        if (periodText.data !== text) {
          periodText.data = text;
        }
        setText(action, say(lifted ? 'block' : 'unblock'));
      }
      placeChildren(blockedSection.node, [blockedSection.title, blockedRows.length ? blockedList : blockedEmpty]);
      sections.push(blockedSection.node);
    }
    placeChildren(root, sections);
  }

  return {
    /** @param {SettingsProps} next */
    update(next) {
      props = next;
      if (!destroyed) {
        render();
      }
    },
    destroy() {
      destroyed = true;
    },
  };
}

/**
 * Sets the text of an element only when it changes, so a selection inside it survives a render
 * that leaves it as it was.
 *
 * @param {HTMLElement} element
 * @param {string} text
 */
function setText(element, text) {
  if (element.textContent !== text) {
    element.textContent = text;
  }
}

/**
 * A list item with the user's name and id, the parts both lists share.
 *
 * @param {{ id: string }} user
 */
function userRow(user) {
  const node = element('li', { class: styles.listItem });
  const username = element('span', { class: styles.username, title: user.id });
  // a record written by something else may lack the id
  const id = element('span', {}, [user.id ?? '']);
  const idLine = element('div', {}, [element('span', { class: styles.userId }, ['id: ', id])]);
  return { node, username, idLine };
}

/**
 * @param {string} label  what the region is called
 * @param {string} heading
 */
function section(label, heading) {
  const node = element('div', { class: styles.section, role: 'region', 'aria-label': label });
  const title = element('h3', {}, [heading]);
  return { node, title };
}

/** @param {string} text */
function dimmed(text) {
  return element('h4', { class: styles.dimmed }, [text]);
}

/** @param {Array<{ node: HTMLElement }>} rows */
function list(rows) {
  const ul = element('ul', { class: styles.list });
  // one at a time: a site's list of blocked users has no length limit, and spread into one call
  // a long one would exceed the number of arguments a call can take
  for (const row of rows) {
    ul.append(row.node);
  }
  return ul;
}

const messages = defineMessages({
  blockUser: { id: 'settings.block-user', defaultMessage: 'Do you want to block {userName}?' },
  unblockUser: { id: 'settings.unblock-user', defaultMessage: 'Do you want to unblock {userName}?' },
  hiddenUsers: { id: 'settings.hidden-users-title', defaultMessage: 'Hidden users' },
  blockedUsers: { id: 'settings.blocked-users-title', defaultMessage: 'Blocked users' },
  hiddenUsersHeader: { id: 'settings.hidden-user-header', defaultMessage: 'Hidden users:' },
  noHiddenUsers: { id: 'settings.no-hidden-users', defaultMessage: 'There are no hidden users.' },
  unknown: { id: 'settings.unknown', defaultMessage: 'unknown' },
  show: { id: 'settings.show', defaultMessage: 'show' },
  hide: { id: 'settings.hide', defaultMessage: 'hide' },
  blockedUsersHeader: { id: 'settings.blocked-users-header', defaultMessage: 'Blocked users:' },
  noBlockedUsers: { id: 'settings.no-blocked-users', defaultMessage: 'There are no blocked users.' },
  block: { id: 'settings.block', defaultMessage: 'block' },
  unblock: { id: 'settings.unblock', defaultMessage: 'unblock' },
  permanently: { id: 'settings.permanently', defaultMessage: 'permanently' },
  blockTime: { id: 'settings.block-time', defaultMessage: 'until {day} at {time}' },
});
