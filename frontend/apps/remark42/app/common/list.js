// A list of DOM nodes kept in step with a list of items, for the widget's plain JavaScript
// components.

import { arrange, positions } from './dom.js';

/**
 * Keeps the children of parent in step with a list of items, one node per key. A node is built
 * once for its key and kept while the key stays; the nodes whose keys leave are removed; and the
 * rest are brought into order as `arrange` in `dom.js` moves them: the fewest moves that leave the
 * node holding the focus where it is.
 *
 * @template T
 * @param {Element} parent  holds this list's nodes and nothing else
 * @param {(item: T) => string} keyOf
 * @param {(item: T) => Element} create  builds the node for an item seen for the first time
 * @param {(node: Element, item: T) => void} [refresh]  brings a kept node up to date with its item
 */
export function keyedList(parent, keyOf, create, refresh) {
  /** @type {Map<string, Element>} */
  let nodes = new Map();

  return {
    /** @param {T[]} items  each with its own key */
    update(items) {
      // where the nodes stand before any is made: a node made below may be put on the page at once,
      // and has to count as out of place, or the run the others keep could be its own
      const before = positions(parent);
      /** @type {Map<string, Element>} */
      const next = new Map();
      for (const item of items) {
        const key = keyOf(item);
        if (next.has(key)) {
          throw new Error(`keyedList: the key ${key} appears twice`);
        }
        let node = nodes.get(key);
        if (node) {
          refresh?.(node, item);
        } else {
          node = create(item);
        }
        next.set(key, node);
      }
      for (const [key, node] of nodes) {
        if (!next.has(key)) {
          node.remove();
        }
      }
      nodes = next;
      arrange(parent, Array.from(next.values()), before);
    },
    /** @param {string} key */
    node(key) {
      return nodes.get(key);
    },
  };
}
