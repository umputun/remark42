import { afterEach, beforeEach, describe, it, mock } from 'node:test';
import assert from 'node:assert/strict';

import { deadlineTimer } from './deadline-timer.ts';

const NOW = Date.UTC(2026, 0, 1);

beforeEach(() => mock.timers.enable({ apis: ['Date', 'setTimeout'], now: NOW }));
afterEach(() => mock.timers.reset());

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

  it('waits out a moment further away than one timeout can hold', () => {
    let passed = 0;
    deadlineTimer(() => passed++).watch(NOW + 30 * 24 * 3600e3);
    mock.timers.tick(24 * 3600e3);
    assert.equal(passed, 0);
  });

  it('notices within a second a moment that passed while the computer slept', (t) => {
    // sleep moves the clock and leaves the timers where they were, so the two are mocked apart here
    mock.timers.reset();
    mock.timers.enable({ apis: ['setTimeout'] });
    let clock = NOW;
    t.mock.method(Date, 'now', () => clock);

    let passed = 0;
    deadlineTimer(() => passed++).watch(NOW + 60e3);
    clock += 3600e3;
    mock.timers.tick(1000);
    assert.equal(passed, 1);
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
