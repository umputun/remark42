/**
 * every order the sort picker offers, in the order it offers them, also the values `default_sort`
 * accepts and the only ones the widget sends to `/find`
 */
export const SORTINGS = [
  '-score',
  '+score',
  '-time',
  '+time',
  '-active',
  '+active',
  '-controversy',
  '+controversy',
] as const;

export type Sorting = (typeof SORTINGS)[number];

/** returns the value if it is one of the sort orders, undefined for anything else */
export function parseSorting(value: unknown): Sorting | undefined {
  return SORTINGS.find((s) => s === value);
}
