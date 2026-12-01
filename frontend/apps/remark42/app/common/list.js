// A list of parts kept in step with a list of keys, for the widget's plain JavaScript components.

import { arrange, element, positions } from './dom.js';

/**
 * Keeps a part per key in parent, in the order of the keys. A key seen for the first time gets an
 * element of its own, put on the page before `mount` draws the part into it; a part whose key stays
 * is brought up to date with `refresh`; and a part whose key leaves is destroyed and its element
 * removed. The elements are brought into order as `arrange` in `dom.js` moves them: the fewest moves
 * that leave the element holding the focus where it is.
 *
 * @template {{ destroy(): void }} P
 * @param {Element} parent  holds these elements and nothing else
 * @param {keyof HTMLElementTagNameMap} tag  of the element each part is drawn into
 * @param {(node: HTMLElement, key: string) => P} mount
 * @param {(part: P, key: string) => void} refresh
 */
export function keyedParts(parent, tag, mount, refresh) {
  /** @type {Map<string, { node: HTMLElement, part: P }>} */
  const parts = new Map();

  return {
    /** @param {readonly string[]} keys  each once */
    update(keys) {
      // where the elements stand before any is made: a new one goes on the page at once, and has to
      // count as out of place, or the run the others keep could be its own
      const before = positions(parent);
      const wanted = new Set(keys);
      for (const [key, { node, part }] of parts) {
        if (!wanted.has(key)) {
          part.destroy();
          node.remove();
          parts.delete(key);
        }
      }
      for (const key of keys) {
        const kept = parts.get(key);
        if (kept) {
          refresh(kept.part, key);
        } else {
          const node = parent.appendChild(element(tag));
          parts.set(key, { node, part: mount(node, key) });
        }
      }
      arrange(
        parent,
        keys.map((key) => /** @type {{ node: HTMLElement }} */ (parts.get(key)).node),
        before
      );
    },
    /** destroys every part and takes its element away */
    destroy() {
      for (const { node, part } of parts.values()) {
        part.destroy();
        node.remove();
      }
      parts.clear();
    },
  };
}
