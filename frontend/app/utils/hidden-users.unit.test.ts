import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

// first, so the modules after it find a browser to read as they load
import '../tests/browser-globals.ts';
import { LS_HIDDEN_USERS_KEY } from '../common/constants.ts';
import type { User } from '../common/types.ts';
import { hideUser, unhideUser } from '../state/user.ts';
import { getHiddenUsers, isHidden, parseHiddenUsers } from './hidden-users.ts';

/**
 * The record is keyed by user id and the caller indexes it directly, so anything of another shape
 * reaching it would be spread over the comment list. The key is readable and writable by anything
 * else on the page, which is why the shape is checked instead of trusted.
 */
describe('parseHiddenUsers', () => {
  const someone = { id: 'github_1', name: 'someone' } as User;

  it('returns the users that were stored', () => {
    assert.deepEqual(parseHiddenUsers({ github_1: someone }), { github_1: someone });
    assert.deepEqual(parseHiddenUsers({}), {});
  });

  // an array is an object as far as typeof is concerned, and indexing one by user id would yield
  // undefined for every reader, so it is rejected instead of passed on
  it('rejects a list, which would index as nothing hidden for anyone', () => {
    assert.deepEqual(parseHiddenUsers([]), {});
    assert.deepEqual(parseHiddenUsers(['github_1']), {});
    assert.deepEqual(parseHiddenUsers([someone]), {});
  });

  it('rejects a null, which typeof also calls an object', () => {
    assert.deepEqual(parseHiddenUsers(null), {});
  });

  it('rejects the scalars JSON allows', () => {
    for (const stored of ['string', 42, true]) {
      assert.deepEqual(parseHiddenUsers(stored), {});
    }
  });

  it('leaves out an entry that is no user, which the lists would throw on', () => {
    assert.deepEqual(parseHiddenUsers({ a: null, github_1: someone, b: 'github_2' }), { github_1: someone });
  });
});

describe('getHiddenUsers', () => {
  it('reads what the browser holds, and nobody when the key was never written', () => {
    assert.deepEqual(getHiddenUsers(), {});

    localStorage.setItem(LS_HIDDEN_USERS_KEY, '{"github_1":{"id":"github_1"}}');
    assert.deepEqual(getHiddenUsers(), { github_1: { id: 'github_1' } });
  });

  it('gives back the users the reader hid, less one they show again', () => {
    localStorage.setItem(LS_HIDDEN_USERS_KEY, '{"github_1":{"id":"github_1"}}');

    hideUser({ id: 'github_2', name: 'other' } as User);
    assert.deepEqual(getHiddenUsers(), { github_1: { id: 'github_1' }, github_2: { id: 'github_2', name: 'other' } });

    unhideUser('github_1');
    assert.deepEqual(getHiddenUsers(), { github_2: { id: 'github_2', name: 'other' } });
  });

  it('is nobody, and reports, when the value is not JSON', (t) => {
    const errors = t.mock.method(console, 'error', () => {});
    localStorage.setItem(LS_HIDDEN_USERS_KEY, '"{:"""');

    assert.deepEqual(getHiddenUsers(), {});
    assert.equal(errors.mock.callCount(), 1);
  });
});

it('hides the comments of the users in the record, own keys only', () => {
  const by = (id: string) => ({ user: { id, name: id } as User });
  const hidden = { a: by('a').user };

  assert.equal(isHidden(hidden, by('a')), true);
  assert.equal(isHidden(hidden, by('b')), false);
  assert.equal(isHidden(hidden, by('toString')), false);
});
