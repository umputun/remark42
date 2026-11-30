// The "Sort by" control above the comments, in plain JavaScript.

import { intl } from '../common/intl.ts';
import { defineMessages } from '../common/intl-message.ts';
import { updateSorting } from '../state/comments.ts';
import { selectElement } from './select/select-element.js';

/** the orders in the order they are offered */
const SORTS = /** @type {const} */ ([
  ['-score', 'best'],
  ['+score', 'worst'],
  ['-time', 'newest'],
  ['+time', 'oldest'],
  ['-active', 'recentlyUpdated'],
  ['+active', 'leastRecentlyUpdated'],
  ['-controversy', 'mostControversial'],
  ['+controversy', 'leastControversial'],
]);

/** @typedef {import('../common/types.ts').Sorting | undefined} Sorting */

/**
 * @param {HTMLElement} root  an empty element; its class and children are this component's
 * @param {Sorting} initial  the order the comments are in
 */
export function mountSortPicker(root, initial) {
  let sort = initial;

  const items = SORTS.map(([value, name]) => ({ value, label: intl.formatMessage(messages[name]) }));
  const sortBy = intl.formatMessage(messages.sortBy);

  root.className = 'sort-picker';
  const select = selectElement(selectProps());
  root.append(sortBy, ' ', select.root);

  function selectProps() {
    return {
      items,
      selected: items.find((item) => item.value === sort) ?? items[0],
      attributes: { 'aria-label': sortBy },
      onChange: (/** @type {string} */ value) => {
        const known = SORTS.find(([sort]) => sort === value);
        if (known) {
          updateSorting(known[0]);
        }
      },
    };
  }

  return {
    /** @param {Sorting} next */
    update(next) {
      sort = next;
      select.update(selectProps());
    },
  };
}

const messages = defineMessages({
  sortBy: {
    id: 'sort-by',
    defaultMessage: 'Sort by',
  },
  best: {
    id: 'commentsSort.best',
    defaultMessage: 'Best',
  },
  worst: {
    id: 'commentsSort.worst',
    defaultMessage: 'Worst',
  },
  newest: {
    id: 'commentsSort.newest',
    defaultMessage: 'Newest',
  },
  oldest: {
    id: 'commentsSort.oldest',
    defaultMessage: 'Oldest',
  },
  recentlyUpdated: {
    id: 'commentsSort.recently-updated',
    defaultMessage: 'Recently updated',
  },
  leastRecentlyUpdated: {
    id: 'commentsSort.least-recently-updated',
    defaultMessage: 'Least recently updated',
  },
  mostControversial: {
    id: 'commentsSort.most-controversial',
    defaultMessage: 'Most controversial',
  },
  leastControversial: {
    id: 'commentsSort.least-controversial',
    defaultMessage: 'Least controversial',
  },
});
