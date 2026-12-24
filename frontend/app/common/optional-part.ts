// A part that is on the page only some of the time, for the widget's plain TypeScript components.

import { element } from './dom.ts';

/**
 * Keeps a part while it is wanted. It gets an element of its own when it is first wanted and is drawn
 * into it by `mount`; while it stays it is brought up to date by `refresh`; and once it is not wanted
 * it is destroyed, so that the next time it starts afresh.
 *
 * `place` does all of that at once. A part that measures what it draws has to be on the page first:
 * for such a part put `element` on the page and call `draw` after.
 *
 * @param refresh  left out for a part that is not redrawn with the component it is in
 * @param tag  of the element the part is drawn into
 */
export function optionalPart<P extends { destroy(): void }>(
  mount: (root: HTMLElement) => P,
  refresh?: (part: P) => void,
  tag: keyof HTMLElementTagNameMap = 'div',
) {
  let root: HTMLElement | null = null;
  let part: P | null = null;

  const optional = {
    /** @returns the part's element, drawn and up to date, or null when the part is not wanted */
    place(wanted: boolean): HTMLElement | null {
      const placed = optional.element(wanted);
      optional.draw();
      return placed;
    },
    /** @returns the element to put on the page, or null when the part is not wanted */
    element(wanted: boolean): HTMLElement | null {
      if (!wanted) {
        optional.destroy();
        return null;
      }
      root ??= element(tag);
      return root;
    },
    /** draws a wanted part into its element, or brings it up to date */
    draw() {
      if (part) {
        refresh?.(part);
      } else if (root) {
        part = mount(root);
      }
    },
    /** the part while it is drawn */
    part: () => part,
    /** the part's element while the part is wanted */
    root: () => root,
    destroy() {
      part?.destroy();
      part = null;
      root = null;
    },
  };
  return optional;
}
