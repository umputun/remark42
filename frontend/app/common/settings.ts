import { parseQuery } from '../utils/parse-query.ts';
import { resolveLocale } from '../utils/getLocale.ts';
import { DEFAULT_SORT, THEMES } from './constants.ts';
import { parseMaxShownComments } from './max-shown-comments.ts';
import { parseSorting } from './sorting.ts';

function includes<T extends U, U>(coll: ReadonlyArray<T>, el: U): el is T {
  return coll.includes(el as T);
}

export const rawParams = parseQuery();
export const defaultSort = parseSorting(rawParams.default_sort) ?? DEFAULT_SORT;
/**
 * How many top-level comments the site set to show before the Show more button, on every device;
 * undefined when it set none, and the root then picks a default for the device
 */
export const maxShownComments = parseMaxShownComments(rawParams.max_shown_comments);
export const isEmailSubscription = rawParams.show_email_subscription !== 'false';
export const isTelegramSubscription = rawParams.show_telegram_subscription !== 'false';
/** whether a reader without a subscription is offered one under the comment they have just posted */
export const isSubscriptionOffer = rawParams.show_subscription_offer !== 'false';
export const isRssSubscription = rawParams.show_rss_subscription === undefined ||
  rawParams.show_rss_subscription !== 'false';
export const theme = (rawParams.theme = includes(THEMES, rawParams.theme) ? rawParams.theme : THEMES[0]);
export const siteId = rawParams.site_id || 'remark';
export const pageTitle = rawParams.page_title;
export const url = rawParams.url;
export const token = rawParams.token;
/** the standard tag of the locale the host page set, with the earlier `ua` and `bp` resolved */
export const locale = resolveLocale(rawParams.locale);
/** whether profiles show the user's website, and let readers set their own */
export const isUserWebsite = rawParams.show_user_website === 'true';
export const noFooter = rawParams.no_footer === 'true';
export const inlineConfirm = rawParams.inline_confirm === 'true';
