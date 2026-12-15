import assert from 'node:assert/strict';
import { afterEach, describe, it } from 'node:test';

// first, so the modules after it find a browser to read as they load
import '../tests/browser-globals.ts';
import type { BlockedUser, Comment, User } from '../common/types.ts';
import { LS_SORT_KEY } from '../common/constants.ts';
import { defaultSort } from '../common/settings.ts';
import { insertComment } from './comments-data.ts';
import { change, createState, setRedraw, state } from './state.ts';
import type { ReadState } from './state.ts';
import { addBlocked } from './user-data.ts';

const reader = { id: 'github_1', name: 'reader' } as User;

describe('a change of the state', () => {
  afterEach(() => {
    setRedraw(() => undefined);
    change((s) => {
      s.user = null;
    });
  });

  it('draws the widget once, after the change is made', () => {
    const drawn: Array<User | null> = [];
    setRedraw(() => drawn.push(state.user));

    change((s) => {
      s.user = reader;
    });

    assert.deepEqual(drawn, [reader]);
  });

  it('draws once for a change of several fields', () => {
    let draws = 0;
    setRedraw(() => draws++);

    change((s) => {
      s.user = reader;
      s.theme = 'dark';
      s.comments.isFetching = true;
    });

    assert.equal(draws, 1);
    change((s) => {
      s.theme = 'light';
      s.comments.isFetching = false;
    });
  });

  it('draws nothing once the widget is gone', () => {
    let draws = 0;
    setRedraw(() => draws++);
    setRedraw(() => undefined);

    change((s) => {
      s.user = reader;
    });

    assert.equal(draws, 0);
    assert.equal(state.user, reader);
  });

  // the error is the one the change threw, also when the draw would throw too: nothing is drawn then
  it('passes on what the change throws and draws nothing', () => {
    let draws = 0;
    setRedraw(() => {
      draws++;
      throw new Error('the draw');
    });

    assert.throws(
      () =>
        change(() => {
          throw new Error('the change');
        }),
      /the change/,
    );

    assert.equal(draws, 0);
  });

  // the compiler runs over this file with the rest: a line below that starts to compile fails the
  // type check, and that is the test. At run time the lines change a state of their own
  it('is the only place where the type lets a field, a list or a map of the state be assigned', () => {
    const read: ReadState = createState();
    const comment = { id: 'c1', pid: '' } as Comment;
    const blocked = { id: 'github_2', name: 'blocked', time: '' } as BlockedUser;

    // @ts-expect-error a field of the state is assigned inside change() only
    read.user = reader;
    // @ts-expect-error and so is a field of its comments
    read.comments.isFetching = true;
    // @ts-expect-error and the comments as a whole
    read.comments = createState().comments;
    // @ts-expect-error a comment is put into the map there
    read.comments.allComments.c1 = comment;
    // @ts-expect-error a list is not added to
    read.comments.topComments.push('c1');
    // @ts-expect-error nor is the list of blocked users
    read.bannedUsers.push(blocked);
    // @ts-expect-error a fold is not set
    read.collapsedThreads.c1 = true;
    // @ts-expect-error a user is not hidden
    read.hiddenUsers.github_2 = reader;
    // @ts-expect-error the functions that change the comments do not take the state as it is read
    insertComment(read.comments, comment);
    // @ts-expect-error nor do the ones that change the lists of users
    addBlocked(read, blocked);
    // the type stops at the records: this compiles, and replacing records whole is the rule against it
    read.info.read_only = true;

    assert.equal(read.user, reader);
  });
});

describe('the sort a new state starts with', () => {
  afterEach(() => localStorage.removeItem(LS_SORT_KEY));

  it('is the stored one when the picker offers it', () => {
    localStorage.setItem(LS_SORT_KEY, '+time');
    assert.equal(createState().comments.sort, '+time');
  });

  it('is the default when storage holds an order the picker does not offer', () => {
    localStorage.setItem(LS_SORT_KEY, 'bogus');
    assert.equal(createState().comments.sort, defaultSort);
  });
});
