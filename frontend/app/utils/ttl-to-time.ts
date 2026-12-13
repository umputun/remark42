import type { BlockDuration } from '../common/types.ts';

/** When a block for this long ends, from now. */
export function ttlToTime(ttl: BlockDuration): string {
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
    default: {
      const minutes = /^(\d+)m$/.exec(ttl);
      if (!minutes) {
        throw new Error('unknown block ttl');
      }
      // elapsed time, as the server counts it, which a change of the clock in between does not move
      date.setTime(date.getTime() + Number(minutes[1]) * 60_000);
    }
  }
  return date.toISOString();
}
