import type { BlockDuration } from '../../common/types.ts';

/** a block more than 50 years away is taken to be permanent, as the server makes a permanent one 100 years long */
export function isPermanentBlock(until: Date, now: Date = new Date()): boolean {
  return until.getFullYear() - now.getFullYear() >= 50;
}

/**
 * How a user unblocked in the settings is blocked again: until the block they had would have ended, at least for a
 * minute when it has ended meanwhile, or permanently when that block was permanent. A permanent block deletes the
 * user's comments, so it is never what a temporary block turns into by being lifted and given back.
 * @param time  when the block the user had ends, as the server sent it
 * @returns how long to block for, and when that block ends
 */
export function reblock(time: string, now: Date = new Date()): { ttl: BlockDuration; until: Date } {
  const until = new Date(time);
  const minutes = Math.ceil((until.getTime() - now.getTime()) / 60_000);
  if (Number.isNaN(minutes) || isPermanentBlock(until, now)) {
    const end = new Date(now);
    end.setUTCFullYear(end.getUTCFullYear() + 100);
    return { ttl: 'permanently', until: end };
  }
  if (minutes < 1) {
    return { ttl: '1m', until: new Date(now.getTime() + 60_000) };
  }
  return { ttl: `${minutes}m`, until };
}
