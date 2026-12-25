// The settings page of the widget, with the hidden and blocked users, in plain TypeScript. The
// reader's own profile shows the hidden users with it too.
// mountSettings fills an element the caller owns; update() redraws it in place and destroy()
// makes its buttons inert. Each button calls the handler of the latest props.
//
// The lists are the ones the page opened with. A user shown again or unblocked stays in the list,
// dimmed, with the action that takes the change back, until the page is opened again. Blocking again
// gives the user back the block they had: until the time it would have ended, or permanently, which
// deletes their comments and which the question says. A row changes once the server has done it.
// With inline_confirm the question and a refusal of the server are shown in the user's row.

import { classes, element, focusLost, placeChildren } from '../../common/dom.ts';
import { defineMessages, intl } from '../../common/intl.ts';
import { inlineConfirm } from '../../common/settings.ts';
import { blockUser, hideUser, unblockUser, unhideUser } from '../../state/user.ts';
import { ttlToTime } from '../../utils/ttl-to-time.ts';
import type { BlockedUser, User } from '../../common/types.ts';
import { mountConfirmDialog } from '../confirm-dialog/confirm-dialog.ts';
import { isPermanentBlock, reblock } from './reblock.ts';

interface SettingsProps {
  /** the reader */
  user: User | null;
  blockedUsers: readonly BlockedUser[];
  hiddenUsers: Record<string, User>;
  onUnblockSomeone: () => void;
}

/** @param root  an empty element; its attributes and children are this component's */
export function mountSettings(root: HTMLElement, initial: SettingsProps) {
  let props = initial;
  let destroyed = false;
  const unblocked: Set<string> = new Set();
  const unhidden: Set<string> = new Set();
  const pending: Set<string> = new Set(); // users with a block or unblock request on its way
  const blockTimes: Map<string, string> = new Map(); // when each block ends, as the latest block request set it
  const failed: Set<string> = new Set(); // users whose latest request failed, which inline_confirm shows in the row
  // the question inline_confirm asks, one at a time, in the row of the user it is about
  let question: { user: BlockedUser; root: HTMLElement; dialog: ReturnType<typeof mountConfirmDialog> } | null = null;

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

  function say(name: keyof typeof messages, values?: Record<string, string>) {
    return intl.formatMessage(messages[name], values) as string;
  }

  function toggleHidden(user: User) {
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

  function toggleBlocked(user: BlockedUser) {
    if (pending.has(user.id)) {
      return;
    }
    if (unblocked.has(user.id)) {
      const { until } = reblock(blockTimes.get(user.id) ?? user.time);
      const message = until
        ? say('blockUserUntil', { userName: user.name, day: intl.formatDate(until), time: intl.formatTime(until) })
        : say('blockUserPermanently', { userName: user.name });
      confirmThen(user, message, () => blockAgain(user));
    } else {
      confirmThen(user, say('unblockUser', { userName: user.name }), () => {
        // the thread is loaded again when the settings close; a reload after a failed unblock does no harm, while
        // marking it on success would miss settings closed before the server answered
        props.onUnblockSomeone();
        send(user, unblockUser(user.id), () => unblocked.add(user.id));
      });
    }
  }

  function blockAgain(user: BlockedUser) {
    // counted from the answer, as the question may have waited for it
    const { ttl, until } = reblock(blockTimes.get(user.id) ?? user.time);
    send(user, blockUser(user.id, user.name, ttl), () => {
      unblocked.delete(user.id);
      // the end reblock gave, which the server reaches by the elapsed minutes; a ttl of a month or a day would
      // give a calendar month or day here
      blockTimes.set(user.id, until ? until.toISOString() : ttlToTime(ttl));
    });
  }

  /**
   * runs the action once the admin agrees to the question: in the user's row when the site sets inline_confirm,
   * since iOS Safari blocks window.confirm inside an iframe, and with window.confirm otherwise
   */
  function confirmThen(user: BlockedUser, message: string, action: () => void) {
    if (!inlineConfirm) {
      if (window.confirm(message)) {
        action();
      }
      return;
    }
    const answer = (agreed: boolean) => {
      dropQuestion();
      if (agreed) {
        action();
      }
      render();
      // the keyboard was on the question, and goes back to the action it was asked from
      if (focusLost(root.ownerDocument)) {
        blockedRows.find((row) => row.user === user)?.action.focus();
      }
    };
    dropQuestion();
    const box = element('div');
    const dialog = mountConfirmDialog(box, {
      message,
      onConfirm: () => answer(true),
      onCancel: () => answer(false),
    });
    question = { user, root: box, dialog };
    render();
    dialog.focus();
  }

  function dropQuestion() {
    question?.dialog.destroy();
    question = null;
  }

  /** changes the row once request succeeds; a failed one leaves the row as it was, and says so */
  function send(user: BlockedUser, request: Promise<void>, done: () => void) {
    pending.add(user.id);
    failed.delete(user.id);
    render();
    request.then(done, () => {
      // iOS Safari blocks window.alert inside an iframe as well; settings closed meanwhile have no row to say it in
      if (inlineConfirm && !destroyed) {
        failed.add(user.id);
      } else {
        window.alert(say('blockFailed', { userName: user.name }));
      }
    }).finally(() => {
      pending.delete(user.id);
      render();
    });
  }

  function hiddenRow(user: User) {
    const row = userRow(user);
    const action = actionButton(() => toggleHidden(user));
    row.node.append(row.username, action, row.idLine);
    return { user, node: row.node, username: row.username, action };
  }

  function blockedRow(user: BlockedUser) {
    const row = userRow(user);
    const periodText = document.createTextNode('');
    const period = element('span', {}, [' ', periodText]);
    const action = actionButton(() => toggleBlocked(user));
    const parts = [row.username, period, action, row.idLine];
    const error = element('p', { class: 'settings-error', role: 'alert' }, [
      say('blockFailed', { userName: user.name }),
    ]);
    return { user, node: row.node, parts, username: row.username, action, periodText, error };
  }

  function blockPeriod(time: Date) {
    if (isPermanentBlock(time)) {
      return say('permanently');
    }
    return say('blockTime', { day: intl.formatDate(time), time: intl.formatTime(time) });
  }

  /** A clickable span that works from the keyboard as well. */
  function actionButton(onPress: () => void) {
    const button = element('span', { class: 'settings-action', role: 'button', tabindex: 0 });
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
    root.className = 'settings';

    for (const { user: hidden, username, action } of hiddenRows) {
      const shown = unhidden.has(hidden.id);
      username.className = classes('settings-username', shown && 'settings-username_invisible');
      setText(username, hidden.name ? hidden.name : say('unknown'));
      setText(action, say(shown ? 'hide' : 'show'));
    }
    placeChildren(hiddenSection.node, [hiddenSection.title, hiddenRows.length ? hiddenList : hiddenEmpty]);

    const sections: Node[] = [hiddenSection.node];
    if (user && user.admin) {
      for (const { user: blocked, node, parts, username, action, periodText, error } of blockedRows) {
        const lifted = unblocked.has(blocked.id);
        username.className = classes('settings-username', lifted && 'settings-username_invisible');
        setText(username, blocked.name ? blocked.name : say('unknown'));
        const text = blockPeriod(new Date(blockTimes.get(blocked.id) ?? blocked.time));
        if (periodText.data !== text) {
          periodText.data = text;
        }
        setText(action, say(lifted ? 'block' : 'unblock'));
        placeChildren(node, [
          ...parts,
          ...(failed.has(blocked.id) ? [error] : []),
          ...(question?.user === blocked ? [question.root] : []),
        ]);
      }
      placeChildren(blockedSection.node, [blockedSection.title, blockedRows.length ? blockedList : blockedEmpty]);
      sections.push(blockedSection.node);
    }
    placeChildren(root, sections);
  }

  return {
    update(next: SettingsProps) {
      props = next;
      if (!destroyed) {
        render();
      }
    },
    destroy() {
      destroyed = true;
      dropQuestion();
    },
  };
}

/**
 * Sets the text of an element only when it changes, so a selection inside it survives a render
 * that leaves it as it was.
 */
function setText(element: HTMLElement, text: string) {
  if (element.textContent !== text) {
    element.textContent = text;
  }
}

/** A list item with the user's name and id, the parts both lists share. */
function userRow(user: { id: string }) {
  const node = element('li', { class: 'settings-list-item' });
  const username = element('span', { class: 'settings-username', title: user.id });
  // a record written by something else may lack the id
  const id = element('span', {}, [user.id ?? '']);
  const idLine = element('div', {}, [element('span', { class: 'settings-user-id' }, ['id: ', id])]);
  return { node, username, idLine };
}

/** @param label  what the region is called */
function section(label: string, heading: string) {
  const node = element('div', { class: 'settings-section', role: 'region', 'aria-label': label });
  const title = element('h3', {}, [heading]);
  return { node, title };
}

function dimmed(text: string) {
  return element('h4', { class: 'settings-dimmed' }, [text]);
}

function list(rows: Array<{ node: HTMLElement }>) {
  const ul = element('ul', { class: 'settings-list' });
  // one at a time: a site's list of blocked users has no length limit, and spread into one call
  // a long one would exceed the number of arguments a call can take
  for (const row of rows) {
    ul.append(row.node);
  }
  return ul;
}

const messages = defineMessages({
  blockUserUntil: {
    id: 'settings.block-user-until',
    defaultMessage: 'Do you want to block {userName} again until {day} at {time}?',
  },
  blockUserPermanently: {
    id: 'settings.block-user-permanently',
    defaultMessage:
      'Do you want to block {userName} permanently? A permanent block deletes all of their comments on this site.',
  },
  blockFailed: { id: 'settings.block-failed', defaultMessage: 'The change for {userName} failed, try again.' },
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
