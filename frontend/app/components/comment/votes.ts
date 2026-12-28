// The vote buttons and score of a comment, in plain TypeScript. mountVotes fills an element the
// caller owns and keeps it current: update() changes the nodes in place, so a button keeps its
// hover state and transition across a vote, and destroy() stops the timers and any late answer.

import { putCommentVote } from '../../common/api.ts';
import { defineMessages, intl } from '../../common/intl.ts';
import { classes, element, isUnavailable, placeChildren, setUnavailable } from '../../common/dom.ts';
import { StaticStore } from '../../common/static-store.ts';
import { patchComment } from '../../state/comments.ts';
import { extractErrorMessageFromResponse } from '../../utils/errorUtils.ts';
import { announce } from '../../utils/announce.ts';
import { arrowIcon } from '../icons.ts';
import { isDownvoteOff } from './vote-rules.ts';

// how long the new score shows as pending after the server confirmed it, and how long an error
// stays up when the pointer does not leave it first
const SETTLE_MS = 200;
const ERROR_MS = 10000;

interface VotesProps {
  id: string;
  /** the reader's own vote */
  vote: 0 | -1 | 1;
  /** the score */
  votes: number;
  controversy: number | undefined;
  disabled?: boolean;
}

/** @param root  an empty element; its class and children are this component's */
export function mountVotes(root: HTMLElement, initial: VotesProps) {
  let props = initial;
  let loading: { vote: number; votes: number } | null = null;
  let error: string | undefined;
  let destroyed = false;
  let settleTimer: ReturnType<typeof setTimeout> | undefined;
  let errorTimer: ReturnType<typeof setTimeout> | undefined;

  const down = voteButton(-1, undefined, intl.formatMessage(messages.downvote));
  const up = voteButton(1, 'comment-votes-up-icon', intl.formatMessage(messages.upvote));
  const score = element('div');
  const tooltipRoot = element('div', { class: 'tooltip-root' }, [score]);

  const errorText = element('div', { class: 'comment-votes-error' });
  const tooltip = element(
    'div',
    {
      role: 'tooltip',
      class: 'tooltip tooltip_permanent tooltip_top-left',
    },
    [errorText],
  );
  tooltip.addEventListener('mouseleave', hideError);

  // a button that cannot vote now keeps the focus, so it ignores the press itself
  down.addEventListener('click', () => isUnavailable(down) || vote(-1));
  up.addEventListener('click', () => isUnavailable(up) || vote(1));

  render();

  async function vote(increment: -1 | 1) {
    const { id, vote: was, votes } = props;

    loading = { vote: was + increment, votes: votes + increment };
    render();
    try {
      const answer = await putCommentVote({ id, vote: increment });
      // another tab can have voted since this one loaded, so the vote in the answer wins. A server older than
      // the widget sends none
      patchComment({ vote: (was + increment) as 0 | -1 | 1, ...answer });
      if (destroyed) {
        return;
      }
      error = undefined;
      clearTimeout(settleTimer);
      settleTimer = setTimeout(() => {
        loading = null;
        render();
      }, SETTLE_MS);
    } catch (err) {
      if (destroyed) {
        return;
      }
      error = extractErrorMessageFromResponse(err, intl);
      // the tooltip shows it beside the score; a screen reader hears it from the widget's live region
      announce(error);
      loading = null;
      clearTimeout(errorTimer);
      errorTimer = setTimeout(hideError, ERROR_MS);
    }
    render();
  }

  function hideError() {
    error = undefined;
    render();
  }

  function render() {
    if (destroyed) {
      return;
    }
    const { vote: own, votes, controversy, disabled } = props;
    const value = loading?.votes ?? votes;

    root.className = classes('comment-votes', disabled && 'comment-votes_disabled');

    down.className = classes('comment-votes-button', 'comment-votes-down', own === -1 && 'comment-votes-down_active');
    setUnavailable(
      down,
      isDownvoteOff({
        busy: loading !== null,
        own,
        score: value,
        positiveScore: Boolean(StaticStore.config.positive_score),
      }),
    );
    up.className = classes('comment-votes-button', 'comment-votes-up', own === 1 && 'comment-votes-up_active');
    setUnavailable(up, loading !== null || own === 1);

    score.title = controversy
      ? intl.formatMessage(messages.controversy, { value: controversy.toFixed(2) })
      : intl.formatMessage(messages.score);
    score.className = classes(
      'comment-votes-score',
      votes < 0 && 'comment-votes-score_negative',
      votes > 0 && 'comment-votes-score_positive',
    );
    score.textContent = String(value);

    if (error) {
      errorText.textContent = error;
    }
    placeChildren(tooltipRoot, error ? [tooltip, score] : [score]);
    placeChildren(root, disabled ? [tooltipRoot] : [down, tooltipRoot, up]);
  }

  return {
    update(next: VotesProps) {
      props = next;
      render();
    },
    destroy() {
      destroyed = true;
      clearTimeout(settleTimer);
      clearTimeout(errorTimer);
    },
  };
}

function voteButton(value: -1 | 1, iconClass: string | undefined, title: string) {
  return element('button', { 'data-value': String(value), title }, [arrowIcon(14, { class: iconClass })]);
}

export const messages = defineMessages({
  score: {
    id: 'vote.score',
    defaultMessage: 'Score',
  },
  upvote: {
    id: 'vote.upvote',
    defaultMessage: 'Vote up',
  },
  downvote: {
    id: 'vote.downvote',
    defaultMessage: 'Vote down',
  },
  controversy: {
    id: 'vote.controversy',
    defaultMessage: 'Controversy: {value}',
  },
});
