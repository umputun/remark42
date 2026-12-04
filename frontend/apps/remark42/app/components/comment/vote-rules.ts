/** What decides whether a comment's downvote can be pressed. */
export type DownvoteState = {
  /** a vote is on its way to the server */
  busy: boolean;
  /** the reader's own vote */
  own: -1 | 0 | 1;
  /** the score as shown */
  score: number;
  /** the instance keeps scores at zero or above (POSITIVE_SCORE) */
  positiveScore: boolean;
};

/**
 * Whether the downvote is off. A reader cannot vote down twice. Under a positive-only score no vote
 * takes a comment below zero: the server refuses a downvote on a comment at zero or under it, so the
 * widget offers one above zero only, which is also how a reader takes an upvote back.
 */
export function isDownvoteOff({ busy, own, score, positiveScore }: DownvoteState): boolean {
  return busy || own === -1 || (positiveScore && score <= 0);
}
