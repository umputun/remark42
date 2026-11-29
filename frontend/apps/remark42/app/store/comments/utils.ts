import type { Sorting } from 'common/types';
import { LS_SORT_KEY } from '../../common/constants.ts';
import { defaultSort } from '../../common/settings.ts';
import { getItem } from '../../common/local-storage.ts';

export function getInitialSort(): Sorting {
  const sort = getItem(LS_SORT_KEY) as Sorting;

  if (!sort) {
    return defaultSort;
  }

  return sort;
}
