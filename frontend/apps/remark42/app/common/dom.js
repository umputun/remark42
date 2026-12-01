// Small helpers for the widget's components written in plain JavaScript.

export const SVG_NS = 'http://www.w3.org/2000/svg';

/**
 * @typedef {string | number | boolean | null | undefined} AttributeValue
 */

/**
 * Sets the attributes in the order given. `value` and `checked` set the properties, so a field
 * shows the value without carrying it as an attribute. true writes an empty attribute, and false,
 * null and undefined remove it.
 *
 * @param {Element} node
 * @param {Record<string, AttributeValue>} attributes
 */
export function setAttributes(node, attributes) {
  for (const [name, value] of Object.entries(attributes)) {
    if (name === 'value' || name === 'checked') {
      /** @type {any} */ (node)[name] = value;
    } else if (value === undefined || value === null || value === false) {
      node.removeAttribute(name);
    } else {
      node.setAttribute(name, value === true ? '' : String(value));
    }
  }
}

/**
 * An HTML element with these attributes, holding these children; a string child is a text node.
 *
 * @template {string} K
 * @param {K} tag
 * @param {Record<string, AttributeValue>} [attributes]
 * @param {Array<Node | string>} [children]
 * @returns {K extends keyof HTMLElementTagNameMap ? HTMLElementTagNameMap[K] : HTMLElement}
 */
export function element(tag, attributes = {}, children = []) {
  const node = document.createElement(tag);
  setAttributes(node, attributes);
  node.append(...children);
  return /** @type {any} */ (node);
}

/**
 * The class names that are set, joined with spaces, in the order given.
 *
 * @param {Array<string | false | null | undefined>} names
 */
export function classes(...names) {
  return names.filter(Boolean).join(' ');
}

/**
 * An SVG element with these attributes, holding these children. An attribute whose value is
 * undefined is left out: a class a CSS module does not define comes through as undefined.
 *
 * @param {string} name
 * @param {Record<string, string | undefined>} attributes
 * @param {SVGElement[]} [children]
 * @returns {SVGElement}
 */
export function svgElement(name, attributes, children = []) {
  const element = /** @type {SVGElement} */ (document.createElementNS(SVG_NS, name));
  for (const [attribute, value] of Object.entries(attributes)) {
    if (value !== undefined) {
      element.setAttribute(attribute, value);
    }
  }
  element.append(...children);
  return element;
}

/**
 * Makes the children of parent exactly these nodes, in this order. Nodes that leave are removed
 * first, and the rest are put in place front to back, each moved only when out of place, so a node
 * that stays where it was keeps its focus and selection. When that would move the child holding the
 * focus, the rest is left to `arrange`, which moves the others round it.
 *
 * @param {Element} parent
 * @param {Node[]} children
 */
export function placeChildren(parent, children) {
  const wanted = new Set(children);
  for (const node of Array.from(parent.childNodes)) {
    if (!wanted.has(node)) {
      node.remove();
    }
  }
  const active = parent.ownerDocument.activeElement;
  for (let i = 0; i < children.length; i++) {
    const child = children[i];
    if (parent.childNodes[i] === child) {
      continue;
    }
    if (active && child.contains(active)) {
      arrange(parent, children, positions(parent));
      return;
    }
    parent.insertBefore(child, parent.childNodes[i] ?? null);
  }
}

/**
 * @param {Element} parent
 * @returns {Map<Node, number>} where each child of parent stands
 */
export function positions(parent) {
  /** @type {Map<Node, number>} */
  const position = new Map();
  Array.from(parent.childNodes).forEach((node, i) => position.set(node, i));
  return position;
}

/**
 * Puts the nodes into parent in this order with the fewest moves that leave the child holding the
 * focus where it is, when that child was already in parent. The move is an insertBefore, which
 * takes the node out of the page first, and a focused element taken out loses its focus and caret.
 *
 * @param {Element} parent
 * @param {Node[]} order
 * @param {Map<Node, number>} position  where the nodes stood; one missing is out of place
 */
export function arrange(parent, order, position) {
  if (order.length === parent.childNodes.length && order.every((node, i) => parent.childNodes[i] === node)) {
    return;
  }
  const values = order.map((node) => position.get(node) ?? -1);
  const active = parent.ownerDocument.activeElement;
  const focused = active ? order.findIndex((node) => node.contains(active)) : -1;
  if (focused >= 0 && values[focused] >= 0) {
    // a node out of order with the focused one cannot stay with it, so the longest run left
    // always takes the focused one in
    const at = values[focused];
    values.forEach((value, i) => {
      if ((i < focused && value > at) || (i > focused && value < at)) {
        values[i] = -1;
      }
    });
  }
  const stay = longestIncreasing(values);

  /** @type {Node | null} */
  let after = null;
  for (let i = order.length - 1; i >= 0; i--) {
    if (!stay.has(i)) {
      parent.insertBefore(order[i], after);
    }
    after = order[i];
  }
}

/**
 * The indexes of the longest strictly increasing run of values, skipping negative ones.
 *
 * @param {number[]} values
 * @returns {Set<number>}
 */
function longestIncreasing(values) {
  /** @type {number[]} index of the smallest tail of a run of each length */
  const tails = [];
  /** @type {number[]} */
  const previous = new Array(values.length).fill(-1);

  values.forEach((value, i) => {
    if (value < 0) {
      return;
    }
    let low = 0;
    let high = tails.length;
    while (low < high) {
      const middle = (low + high) >> 1;
      if (values[tails[middle]] < value) {
        low = middle + 1;
      } else {
        high = middle;
      }
    }
    previous[i] = low > 0 ? tails[low - 1] : -1;
    tails[low] = i;
  });

  /** @type {Set<number>} */
  const run = new Set();
  for (let i = tails.length > 0 ? tails[tails.length - 1] : -1; i >= 0; i = previous[i]) {
    run.add(i);
  }
  return run;
}
