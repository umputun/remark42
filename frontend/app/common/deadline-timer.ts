// The wait for a moment that a part of the widget must not miss.

/**
 * the longest a wait goes without comparing the moment with the clock. One timer set for the whole wait
 * would not count the time a computer spends asleep, and a delay past 2^31-1 ms fires at once
 */
const CHECK_INTERVAL = 1000;

/** Calls onPassed, never at once, when the moment it was given last passes. */
export function deadlineTimer(onPassed: () => void) {
  let watched: number | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;

  function wait(moment: number) {
    timer = setTimeout(
      () => (Date.now() < moment ? wait(moment) : onPassed()),
      Math.min(moment - Date.now(), CHECK_INTERVAL),
    );
  }

  return {
    /** @param moment  in milliseconds since the epoch; undefined or Infinity for none */
    watch(moment: number | undefined) {
      if (moment === watched) {
        return;
      }
      watched = moment;
      clearTimeout(timer);
      if (moment !== undefined && Number.isFinite(moment)) {
        wait(moment);
      }
    },
    stop: () => clearTimeout(timer),
  };
}
