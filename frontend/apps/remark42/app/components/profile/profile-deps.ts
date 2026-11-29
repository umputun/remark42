import type { IntlShape } from 'common/intl';
import { getUserComments, putCommentVote } from 'common/api';
import { StaticStore } from 'common/static-store';
import type { StoreDispatch } from 'store';
import { patchComment } from 'store/comments/actions';
import { requestDeletion } from 'utils/email';

import type { mountProfile } from './profile-element.js';

/** What the plain profile needs, from the locale and the store's dispatch. */
export function profileDeps(intl: IntlShape, dispatch: StoreDispatch): Parameters<typeof mountProfile>[1] {
  return {
    intl,
    // each call goes through the module at the moment it is made, so a call replaced after the
    // profile mounted is the one it makes
    getUserComments: (id, page) => getUserComments(id, page),
    requestDeletion: () => requestDeletion(),
    votes: {
      intl,
      putVote: (id, vote) => putCommentVote({ id, vote }),
      patch: (patch) => dispatch(patchComment(patch) as never),
      positiveScore: () => Boolean(StaticStore.config.positive_score),
    },
  };
}
