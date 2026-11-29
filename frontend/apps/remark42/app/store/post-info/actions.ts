import type { StoreAction } from '../index';
import { disableComments, enableComments } from 'common/api';
import { unsetCommentMode } from '../comments/actions';
import { setPostInfo } from './set-post-info.ts';

export { setPostInfo };

/** set state of post: readonly or not */
export function setCommentsReadOnlyState(read_only: boolean): StoreAction<Promise<void>> {
  return async (dispatch, getState) => {
    const { info } = getState();

    await (read_only ? disableComments() : enableComments());
    dispatch(unsetCommentMode());
    dispatch(setPostInfo({ ...info, read_only }));
  };
}
