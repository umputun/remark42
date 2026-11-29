import * as api from 'common/api';
import type { Comment, Sorting } from 'common/types';
import { CommentMode } from 'common/types';

import type { StoreAction, StoreState } from '../index';
import { createThreadLoading, setComments } from './loading.ts';
import type { COMMENT_MODE_SET_ACTION, COMMENT_PATCH_ACTION, COMMENTS_EDIT_ACTION } from './types';
import { COMMENT_MODE_SET, COMMENTS_APPEND, COMMENTS_EDIT, COMMENTS_SET_SORT, COMMENT_PATCH } from './types';
import { setItem } from 'common/local-storage';
import { LS_SORT_KEY } from 'common/constants';

/** appends comment to tree */
export const addComment =
  (text: string, title: string, pid?: Comment['id']): StoreAction<Promise<void>> =>
  async (dispatch) => {
    const comment = await api.addComment({ text, title, pid });
    dispatch({ type: COMMENTS_APPEND, pid: pid || null, comment });
  };

function editComments(comment: Comment): COMMENTS_EDIT_ACTION {
  return { type: COMMENTS_EDIT, comment };
}

export function patchComment(patch: Pick<Comment, 'id'> & Partial<Comment>): COMMENT_PATCH_ACTION {
  return { type: COMMENT_PATCH, patch };
}

/** edits comment in tree */
export const updateComment =
  (id: Comment['id'], text: string): StoreAction<Promise<void>> =>
  async (dispatch) => {
    const comment = await api.updateComment({ id, text });
    dispatch(editComments(comment));
  };

/** edits comment in tree */
export const setPinState =
  (id: Comment['id'], value: boolean): StoreAction<Promise<void>> =>
  async (dispatch, getState) => {
    if (value) {
      await api.pinComment(id);
    } else {
      await api.unpinComment(id);
    }
    let comment = getState().comments.allComments[id];
    comment = { ...comment, pin: value, edit: { summary: '', time: new Date().toISOString() } };
    dispatch(editComments(comment));
  };

/** edits comment in tree */
export const removeComment =
  (id: Comment['id']): StoreAction<Promise<void>> =>
  async (dispatch, getState) => {
    const user = getState().user;
    if (!user) return;
    if (user.admin) {
      await api.removeComment(id);
    } else {
      await api.removeMyComment(id);
    }
    let comment = getState().comments.allComments[id];
    comment = { ...comment, delete: true, edit: { summary: '', time: new Date().toISOString() } };
    dispatch(editComments(comment));
  };

/**
 * how many comments the widget asks for at a time. The server answers with whole top-level threads,
 * so a page can hold more, and a top-level comment with a long reply chain comes whole. At 100 a
 * typical thread loads in one request, and the first response of a long flat one is around 85 KB
 */
export const COMMENTS_PAGE_SIZE = 100;

const loading = createThreadLoading({
  getPostComments: (sort, params) => api.getPostComments(sort, params),
  pageSize: COMMENTS_PAGE_SIZE,
});

/**
 * fetches the first page of comments from server; a preloader takes the place of the list until
 * they arrive. With `keepLoaded`, the part of the thread that is loaded already
 */
export const fetchComments = loading.fetchComments;

/** fetches the loaded part of the thread again and keeps it on screen until the new tree replaces it */
export const reloadComments = loading.reloadComments;

/** loads the threads after the loaded ones: a page of them, or with `rest` all that are left */
export const loadMoreComments = loading.loadMoreComments;

export { setComments };

/** sets mode for comment, either reply or edit */
export const setCommentMode =
  (mode: StoreState['comments']['activeComment']): StoreAction =>
  (dispatch) => {
    if (mode !== null && mode.state === CommentMode.None) {
      mode = null;
    }
    dispatch(unsetCommentMode(mode));
  };

/** unsets comment mode */
export function unsetCommentMode(mode: StoreState['comments']['activeComment'] = null) {
  return {
    type: COMMENT_MODE_SET,
    mode,
  } as COMMENT_MODE_SET_ACTION;
}

export function updateSorting(sort: Sorting): StoreAction {
  return async (dispatch, getState) => {
    const { sort: prevSort } = getState().comments;
    dispatch({ type: COMMENTS_SET_SORT, payload: sort });

    try {
      await dispatch(fetchComments());
      setItem(LS_SORT_KEY, sort);
    } catch (e) {
      dispatch({ type: COMMENTS_SET_SORT, payload: prevSort });
    }
  };
}
