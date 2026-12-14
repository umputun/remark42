// Whether a site set the button fills of the dark theme itself. The dark theme's own teal is too
// light under white text, so its buttons take it darker; a fill a site chose, in custom_properties,
// custom_properties_dark or its custom.css, is used as it is. The stylesheets of the buttons read
// the marks set here on the root of the widget's document.

/** the dark theme's own fills, as custom-properties.css declares them */
export const DARK_FILLS: Readonly<Record<string, string>> = {
  '--primary-color': '0, 153, 153',
  '--primary-brighter-color': '0, 170, 170',
};

/** a value as the stylesheets wrote it, or as a site passed it, with its spacing evened out */
export function normalizeFill(value: string): string {
  return value.trim().replace(/\s*,\s*/g, ', ').replace(/\s+/g, ' ');
}

/** the names a site passed in custom_properties or custom_properties_dark, which iframe.html reads from the frame's name */
export function passedNames(frameName: string): Set<string> {
  try {
    const passed = JSON.parse(frameName) as { __colors__?: object; __dark_colors__?: object };
    return new Set([...Object.keys(passed.__colors__ ?? {}), ...Object.keys(passed.__dark_colors__ ?? {})]);
  } catch {
    return new Set();
  }
}

/**
 * The fills a site set: one it passed, whatever its value, and one whose value on the root or on
 * the widget's node differs from the dark theme's own, as a rule of custom.css on the root, the
 * body or the node makes it. The buttons take the node's value, and the darkened default is worked
 * out on the root, so a value of either that is not the default is the site's
 *
 * @param values  each element's value of each fill, as getComputedStyle gives it
 */
export function siteFills(values: Array<(name: string) => string>, passed: Set<string>): Set<string> {
  const set = new Set<string>();
  for (const [name, own] of Object.entries(DARK_FILLS)) {
    const differs = values.some((read) => {
      const value = normalizeFill(read(name));
      return value !== '' && value !== own;
    });
    if (passed.has(name) || differs) {
      set.add(name);
    }
  }
  return set;
}

/**
 * Marks each fill the site set: `data-primary-color` and `data-primary-brighter-color` on the
 * root, which the buttons' stylesheets read. Read again on every change of theme and once the
 * stylesheets have loaded, as a value of custom.css applies only then
 *
 * @param node  the widget's node, which the buttons are inside
 */
export function markSiteFills(root: HTMLElement, node: Element, passed: Set<string>) {
  const read = (el: Element) => {
    const style = getComputedStyle(el);
    return (name: string) => style.getPropertyValue(name);
  };
  const set = siteFills([read(root), read(node)], passed);
  for (const name of Object.keys(DARK_FILLS)) {
    root.toggleAttribute(`data${name.slice(1)}`, set.has(name));
  }
}
