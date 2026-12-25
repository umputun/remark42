import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import type { BlockedUser, User } from '../common/types.ts';

import { addBlocked, addHidden, removeBlocked, removeHidden, setSubscribed } from './user-data.ts';

function person(id: string): User {
  return { id, name: id } as User;
}

function blocked(id: string): BlockedUser {
  return { id, name: id, time: '' } as BlockedUser;
}

/** the part of the state these functions change */
function lists(part: { user?: User | null; bannedUsers?: BlockedUser[]; hiddenUsers?: Record<string, User> } = {}) {
  return { user: null, bannedUsers: [], hiddenUsers: {}, ...part };
}

describe('the reader', () => {
  it('records the subscription without disturbing the rest of the user', () => {
    const s = lists({ user: person('github_1') });

    setSubscribed(s, 'github_1', 'email', true);

    assert.equal(s.user?.email_subscription, true);
    assert.equal(s.user?.id, 'github_1');
  });

  it('marks a Telegram subscription on the reader, leaving the email one alone', () => {
    const s = lists({ user: { ...person('github_1'), email_subscription: true } });

    setSubscribed(s, 'github_1', 'telegram', true);
    assert.equal(s.user?.telegram_subscription, true);
    assert.equal(s.user?.email_subscription, true);

    setSubscribed(s, 'github_1', 'email', false);
    assert.equal(s.user?.email_subscription, false);
    assert.equal(s.user?.telegram_subscription, true);
  });

  // the parts draw again by identity, so an answer that changes nothing keeps the reader's object
  it('keeps the reader when the subscription is as it was', () => {
    const someone = { ...person('github_1'), telegram_subscription: true };
    const s = lists({ user: someone });

    setSubscribed(s, 'github_1', 'telegram', true);
    setSubscribed(s, 'github_1', 'email', false);

    assert.equal(s.user, someone);
  });

  // a subscription arriving for nobody is not an empty user: writing one would sign the reader in
  it('ignores a subscription when nobody is signed in', () => {
    const s = lists();

    setSubscribed(s, 'github_1', 'email', true);

    assert.equal(s.user, null);
  });

  // the answer to a request can arrive after another account has signed in
  it('ignores a subscription of another reader', () => {
    const someone = person('email_2');
    const s = lists({ user: someone });

    setSubscribed(s, 'github_1', 'email', true);
    setSubscribed(s, undefined, 'telegram', true);

    assert.equal(s.user, someone);
  });

  // a new object, not the old one edited: the parts draw again by identity
  it('leaves the previous user untouched', () => {
    const someone = person('github_1');
    const s = lists({ user: someone });

    setSubscribed(s, 'github_1', 'email', true);

    assert.notEqual(s.user, someone);
    assert.equal(someone.email_subscription, undefined);
  });
});

describe('blocked users', () => {
  it('puts a newly banned user at the front', () => {
    const s = lists({ bannedUsers: [blocked('a')] });

    addBlocked(s, blocked('b'));

    assert.deepEqual(
      s.bannedUsers.map((u) => u.id),
      ['b', 'a'],
    );
  });

  // the same reference, not merely an equal list: the panels re-render on identity
  it('does not list an already banned user twice', () => {
    const list = [blocked('a')];
    const s = lists({ bannedUsers: list });

    addBlocked(s, blocked('a'));

    assert.equal(s.bannedUsers, list);
  });

  it('removes an unbanned user', () => {
    const s = lists({ bannedUsers: [blocked('a'), blocked('b'), blocked('c')] });

    removeBlocked(s, 'b');

    assert.deepEqual(
      s.bannedUsers.map((u) => u.id),
      ['a', 'c'],
    );
  });

  it('keeps the same list when unbanning someone who was not banned', () => {
    const list = [blocked('a')];
    const s = lists({ bannedUsers: list });

    removeBlocked(s, 'zzz');

    assert.equal(s.bannedUsers, list);
  });

  it('leaves the previous list untouched', () => {
    const list = [blocked('a')];

    addBlocked(lists({ bannedUsers: list }), blocked('b'));
    removeBlocked(lists({ bannedUsers: list }), 'a');
    assert.deepEqual(
      list.map((u) => u.id),
      ['a'],
    );
  });
});

describe('hidden users', () => {
  it('hides a user under their own id', () => {
    const s = lists();

    addHidden(s, person('github_1'));

    assert.deepEqual(Object.keys(s.hiddenUsers), ['github_1']);
  });

  it('keeps the others hidden', () => {
    const s = lists({ hiddenUsers: { a: person('a') } });

    addHidden(s, person('b'));

    assert.deepEqual(Object.keys(s.hiddenUsers).sort(), ['a', 'b']);
  });

  it('reveals a hidden user', () => {
    const s = lists({ hiddenUsers: { a: person('a'), b: person('b') } });

    removeHidden(s, 'a');

    assert.deepEqual(Object.keys(s.hiddenUsers), ['b']);
  });

  it('keeps the same record when revealing someone who was not hidden', () => {
    const record = { a: person('a') };
    const s = lists({ hiddenUsers: record });

    removeHidden(s, 'zzz');

    assert.equal(s.hiddenUsers, record);
  });

  // the ids are user ids, so they are whatever an auth provider hands over, and the record is a
  // plain object: `record[id]` would find Object.prototype's own members for a user id like
  // "toString" and take the widget down a branch that copies and deletes nothing
  it('is not fooled by a user id that names something on Object.prototype', () => {
    const record = { a: person('a') };
    const s = lists({ hiddenUsers: record });

    removeHidden(s, 'toString');
    assert.equal(s.hiddenUsers, record);
    removeHidden(s, 'constructor');
    assert.equal(s.hiddenUsers, record);
  });

  it('leaves the previous record untouched', () => {
    const record = { a: person('a') };

    addHidden(lists({ hiddenUsers: record }), person('b'));
    removeHidden(lists({ hiddenUsers: record }), 'a');
    assert.deepEqual(Object.keys(record), ['a']);
  });
});
