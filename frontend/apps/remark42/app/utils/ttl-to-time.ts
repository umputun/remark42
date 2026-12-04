import type { BlockTTL } from '../common/types.ts';

/** When a block for this long ends, from now. */
export function ttlToTime(ttl: BlockTTL): string {
  const date = new Date();
  switch (ttl) {
    case 'permanently':
      date.setFullYear(date.getFullYear() + 100);
      break;
    case '43200m':
      date.setMonth(date.getMonth() + 1);
      break;
    case '10080m':
      date.setDate(date.getDate() + 7);
      break;
    case '1440m':
      date.setDate(date.getDate() + 1);
      break;
    default:
      throw new Error('unknown block ttl');
  }
  return date.toISOString();
}
