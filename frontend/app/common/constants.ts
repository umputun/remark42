import type { Sorting, Theme } from './types.ts';

export { API_BASE, BASE_URL, COMMENT_NODE_CLASSNAME_PREFIX, NODE_ID } from './constants.config.ts';
export const MAX_SHOWN_ROOT_COMMENTS = 10;

export const DEFAULT_SORT: Sorting = '-active';

/** locastorage key for collapsed comments */
export const LS_COLLAPSE_KEY = '__remarkCollapsed';

/** locastorage key for comment form value */
export const LS_SAVED_COMMENT_VALUE = '__remark_comment_value';

/** locastorage key for hidden users */
export const LS_HIDDEN_USERS_KEY = '__remarkHiddenUsers';

/** localstorage key for the newest comment's time each page had when its thread last loaded */
export const LS_LAST_VISIT_KEY = '__remarkLastVisit';

/** localstorage key under which sort preference resides */
export const LS_SORT_KEY = '__remarkSort';

/** localstorage key for email of logged in user */
export const LS_EMAIL_KEY = '__remarkEmail';

/** localstorage key for the sites where the reader pressed "Don't ask again" on the subscription offer */
export const LS_NO_SUBSCRIPTION_OFFER_KEY = '__remarkNoSubscriptionOffer';

export const THEMES: Theme[] = ['light', 'dark'];
export const IS_MOBILE = /Android|webOS|iPhone|iPad|iPod|Opera Mini|Windows Phone/i.test(navigator.userAgent);

/**
 * Defines if browser storage features (cookies, localsrotage)
 * are available or blocked via browser preferences. A full storage is available: what it holds can be read
 */
export const IS_STORAGE_AVAILABLE: boolean = (() => {
  try {
    localStorage.setItem('localstorage_availability_test', '');
    localStorage.removeItem('localstorage_availability_test');
  } catch {
    try {
      // a storage that is refused throws here too, and one with no room at all, as in old private modes, is empty
      return localStorage.length > 0;
    } catch {
      return false;
    }
  }
  return true;
})();

/**
 * Defines whether iframe loaded in cross-origin environment
 * Useful for checking if some privacy restriction may be applied
 */
export const IS_THIRD_PARTY: boolean = (() => {
  try {
    return window.parent.location.host !== window.location.host;
  } catch {
    return true;
  }
})();

/** clock difference against the server beyond which the reading is treated as unusable */
export const MAX_CLOCK_SKEW_MS = 24 * 60 * 60 * 1000;
