import { afterEach, beforeEach, describe, it, mock } from 'node:test';
import assert from 'node:assert/strict';

import { StaticStore } from '../../common/static-store.ts';
import type { User } from '../../common/types.ts';
import { deadlineTimer, editDeadlineFor, lockingReplies } from './edit-deadline.ts';

const NOW = Date.UTC(2026, 0, 1);
const user = (id: string, admin = false) => ({ id, admin }) as User;
const written = (secondsAgo: number, author = 'me') => ({
  user: user(author),
  time: new Date(NOW - secondsAgo * 1000).toISOString(),
});

beforeEach(() => {
  mock.timers.enable({ apis: ['Date', 'setTimeout'], now: NOW });
  StaticStore.config.edit_duration = 300;
  StaticStore.config.admin_edit = false;
  StaticStore.serverClientTimeDiffMs = undefined;
});
afterEach(() => mock.timers.reset());

describe('lockingReplies', () => {
  it('counts the replies readers see, and neither a deleted nor a held one', () => {
    assert.equal(lockingReplies([{}, { delete: true }, { pendingApproval: true }, undefined]), 1);
    assert.equal(lockingReplies([]), 0);
  });
});

describe('editDeadlineFor', () => {
  it("ends the window of the reader's own comment its length after the comment was written", () => {
    assert.equal(editDeadlineFor(written(100), user('me')), NOW + 200e3);
  });

  it('gives none to a guest and to the reader of a comment by someone else', () => {
    assert.equal(editDeadlineFor(written(100), null), undefined);
    assert.equal(editDeadlineFor(written(100), user('other')), undefined);
  });

  it('gives none once the window is over', () => {
    assert.equal(editDeadlineFor(written(300), user('me')), undefined);
  });

  it('moves with the clock of a reader whose device is ahead of the server', () => {
    StaticStore.serverClientTimeDiffMs = 60e3;
    assert.equal(editDeadlineFor(written(300), user('me')), NOW + 60e3);
  });

  it('never ends for an admin of a site that lets admins edit, and otherwise ends as for anyone', () => {
    assert.equal(editDeadlineFor(written(100), user('me', true)), NOW + 200e3);
    StaticStore.config.admin_edit = true;
    assert.equal(editDeadlineFor(written(900), user('me', true)), Infinity);
  });

  it('gives none with a zero window, however the clocks differ', () => {
    StaticStore.config.edit_duration = 0;
    StaticStore.serverClientTimeDiffMs = 60e3;
    assert.equal(editDeadlineFor(written(0), user('me')), undefined);
  });
});

describe('deadlineTimer', () => {
  it('reports the deadline given last, once', () => {
    let passed = 0;
    const timer = deadlineTimer(() => passed++);
    timer.watch(NOW + 1000);
    timer.watch(NOW + 3000);
    mock.timers.tick(2999);
    assert.equal(passed, 0);
    mock.timers.tick(1);
    assert.equal(passed, 1);
  });

  it('waits out a window longer than one timeout can hold in steps', () => {
    const delays: unknown[] = [];
    mock.method(globalThis, 'setTimeout', (_: () => void, delay: number) => delays.push(delay));
    deadlineTimer(() => {}).watch(NOW + 30 * 24 * 3600e3);
    assert.deepEqual(delays, [2 ** 31 - 1]);
    mock.restoreAll();
  });

  it('is silent once stopped, and with no deadline or one that never comes', () => {
    let passed = 0;
    const timer = deadlineTimer(() => passed++);
    timer.watch(Infinity);
    timer.watch(NOW + 1000);
    timer.watch(undefined);
    timer.watch(NOW + 2000);
    timer.stop();
    mock.timers.tick(5000);
    assert.equal(passed, 0);
  });
});
