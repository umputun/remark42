// What the widget says to a screen reader without moving the focus: a polite live region the root
// keeps on the page for as long as the widget lives, and announce(), which any part calls with a
// sentence once something it drew changed out of the reader's sight.

/** how long the region stays empty before the next sentence goes in */
const GAP_MS = 100;

let region: HTMLElement | null = null;
let timer: ReturnType<typeof setTimeout> | undefined;

/** @param node  the live region, already on the page; null when the widget goes */
export function setAnnouncer(node: HTMLElement | null) {
  clearTimeout(timer);
  region = node;
}

/**
 * Has the sentence read out after whatever the reader hears now. The region is emptied first and
 * filled a moment later: a region whose text is set to the words it already holds is not read
 * again, and the same failure twice is two things to hear
 */
export function announce(text: string) {
  const node = region;
  if (!node) {
    return;
  }
  clearTimeout(timer);
  node.textContent = '';
  timer = setTimeout(() => {
    node.textContent = text;
  }, GAP_MS);
}
