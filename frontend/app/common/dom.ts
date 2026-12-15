// Small helpers for the widget's components written in plain TypeScript.

export const SVG_NS = 'http://www.w3.org/2000/svg';

export type AttributeValue = string | number | boolean | null | undefined;

/**
 * Sets the attributes in the order given. `value` and `checked` set the properties, so a field
 * shows the value without carrying it as an attribute. true writes an empty attribute, and false,
 * null and undefined remove it.
 */
export function setAttributes(node: Element, attributes: Record<string, AttributeValue>) {
  for (const [name, value] of Object.entries(attributes)) {
    if (name === 'value' || name === 'checked') {
      // deno-lint-ignore no-explicit-any -- the field takes the value as given, whatever its type
      (node as any)[name] = value;
    } else if (value === undefined || value === null || value === false) {
      node.removeAttribute(name);
    } else {
      node.setAttribute(name, value === true ? '' : String(value));
    }
  }
}

/** An HTML element with these attributes, holding these children; a string child is a text node. */
export function element<K extends keyof HTMLElementTagNameMap>(
  tag: K,
  attributes?: Record<string, AttributeValue>,
  children?: Array<Node | string>,
): HTMLElementTagNameMap[K];
export function element(
  tag: string,
  attributes?: Record<string, AttributeValue>,
  children?: Array<Node | string>,
): HTMLElement;
export function element(
  tag: string,
  attributes: Record<string, AttributeValue> = {},
  children: Array<Node | string> = [],
): HTMLElement {
  const node = document.createElement(tag);
  setAttributes(node, attributes);
  node.append(...children);
  return node;
}

/** the controls of the widget the focus can be moved to */
export const FOCUSABLE =
  'button:not(:disabled), a[href], select:not(:disabled), textarea:not(:disabled), input:not(:disabled)';

/**
 * whether this document has the focus and no element in it holds it: the control that had it was taken off the
 * page or disabled. The frame's document reports its body as active while the reader is on the host page too, so
 * that alone says nothing
 */
export function focusLost(doc: Document) {
  return doc.hasFocus() && (doc.activeElement === null || doc.activeElement === doc.body);
}

/**
 * moves the focus to the first control in the element, or, for an element with none, such as the comment of an
 * author the reader hid, to the element itself
 */
export function focusInto(el: HTMLElement) {
  const control = el.querySelector<HTMLElement>(FOCUSABLE);
  if (control) {
    control.focus();
    return;
  }
  el.tabIndex = -1;
  el.focus();
}

/**
 * Marks a button that cannot act right now, while it keeps the focus. A disabled button loses the focus to the
 * page, and a reader who pressed it from the keyboard starts again from the top; this one stays where it is, says
 * it is unavailable, and its handler checks `isUnavailable` and ignores the press
 */
export function setUnavailable(button: HTMLElement, off: boolean) {
  if (off) {
    button.setAttribute('aria-disabled', 'true');
  } else {
    button.removeAttribute('aria-disabled');
  }
}

/** whether setUnavailable marked the button as unable to act */
export function isUnavailable(button: HTMLElement) {
  return button.getAttribute('aria-disabled') === 'true';
}

/** The class names that are set, joined with spaces, in the order given. */
export function classes(...names: Array<string | false | null | undefined>) {
  return names.filter(Boolean).join(' ');
}

/**
 * An SVG element with these attributes, holding these children. An attribute whose value is
 * undefined is left out.
 */
export function svgElement(
  name: string,
  attributes: Record<string, string | undefined>,
  children: SVGElement[] = [],
): SVGElement {
  const element = document.createElementNS(SVG_NS, name) as SVGElement;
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
 */
export function placeChildren(parent: Element, children: Node[]) {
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

/** @returns where each child of parent stands */
export function positions(parent: Element): Map<Node, number> {
  const position: Map<Node, number> = new Map();
  Array.from(parent.childNodes).forEach((node, i) => position.set(node, i));
  return position;
}

/**
 * Puts the nodes into parent in this order with the fewest moves that leave the child holding the
 * focus where it is, when that child was already in parent. The move is an insertBefore, which
 * takes the node out of the page first, and a focused element taken out loses its focus and caret.
 *
 * @param position  where the nodes stood; one missing is out of place
 */
export function arrange(parent: Element, order: Node[], position: Map<Node, number>) {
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

  let after: Node | null = null;
  for (let i = order.length - 1; i >= 0; i--) {
    if (!stay.has(i)) {
      parent.insertBefore(order[i], after);
    }
    after = order[i];
  }
}

/** The indexes of the longest strictly increasing run of values, skipping negative ones. */
function longestIncreasing(values: number[]): Set<number> {
  /** index of the smallest tail of a run of each length */
  const tails: number[] = [];
  const previous: number[] = new Array(values.length).fill(-1);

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

  const run: Set<number> = new Set();
  for (let i = tails.length > 0 ? tails[tails.length - 1] : -1; i >= 0; i = previous[i]) {
    run.add(i);
  }
  return run;
}
