import { describe, it } from 'node:test';
import assert from 'node:assert/strict';

import { isDownvoteOff } from './vote-rules.ts';

const idle = { busy: false, own: 0, score: 0, positiveScore: false } as const;

describe('isDownvoteOff', () => {
  it('offers the downvote at any score when scores may go below zero', () => {
    for (const score of [-3, 0, 2]) {
      assert.equal(isDownvoteOff({ ...idle, score }), false, `score ${score}`);
    }
  });

  it('takes it away at zero under a positive-only score', () => {
    assert.equal(isDownvoteOff({ ...idle, positiveScore: true, score: 0 }), true);
  });

  it('takes it away under zero too, where the server refuses it as well', () => {
    assert.equal(isDownvoteOff({ ...idle, positiveScore: true, score: -1 }), true);
  });

  it('offers it above zero under a positive-only score', () => {
    for (const score of [1, 7]) {
      assert.equal(isDownvoteOff({ ...idle, positiveScore: true, score }), false, `score ${score}`);
    }
  });

  it('lets a reader take an upvote back at a score of one', () => {
    assert.equal(isDownvoteOff({ ...idle, positiveScore: true, own: 1, score: 1 }), false);
  });

  it('is off for a reader who voted down already', () => {
    assert.equal(isDownvoteOff({ ...idle, own: -1, score: 5 }), true);
  });

  it('is off while a vote is on its way', () => {
    assert.equal(isDownvoteOff({ ...idle, busy: true, score: 5 }), true);
  });
});
