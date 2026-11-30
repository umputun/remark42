// The widget's icons, drawn as the preact icons drew them. Each draws a new copy, and the
// attributes a caller passes follow the size and shape ones.

import { SVG_NS, svgElement } from '../common/dom.js';

/**
 * An outlined icon of one path in a square of the given size.
 *
 * @param {number | string} size
 * @param {string} viewBox
 * @param {Record<string, string>} path  the attributes of the path
 * @param {Record<string, string | undefined>} attributes
 */
function outlined(size, viewBox, path, attributes) {
  return svgElement(
    'svg',
    { width: String(size), height: String(size), viewBox, fill: 'none', xmlns: SVG_NS, ...attributes },
    [svgElement('path', path)]
  );
}

/**
 * The arrow pointing down.
 *
 * @param {number} [size]
 * @param {Record<string, string | undefined>} [attributes]
 */
export function arrowIcon(size = 14, attributes = {}) {
  return outlined(
    size,
    '0 0 28 28',
    {
      d: 'M6 11.5L14.5 19L22 11',
      stroke: 'currentColor',
      'stroke-width': '4',
      'stroke-linecap': 'round',
      'stroke-linejoin': 'round',
    },
    attributes
  );
}

/**
 * The cross.
 *
 * @param {number | string} [size]
 * @param {Record<string, string | undefined>} [attributes]
 */
export function crossIcon(size = 14, attributes = {}) {
  return outlined(
    size,
    '0 0 14 14',
    {
      d: 'M2 2L12 12M12 2L2 12',
      stroke: 'currentColor',
      'stroke-width': '2',
      'stroke-linecap': 'round',
      'stroke-linejoin': 'round',
    },
    attributes
  );
}

/**
 * The sign-out arrow.
 *
 * @param {number | string} [size]
 * @param {Record<string, string | undefined>} [attributes]
 */
export function signOutIcon(size = 16, attributes = {}) {
  return outlined(
    size,
    '0 0 16 16',
    {
      stroke: 'currentColor',
      'stroke-linecap': 'round',
      'stroke-linejoin': 'round',
      'stroke-width': '1.5',
      d: 'M5.7 15H2.6A1.6 1.6 0 011 13.4V2.6A1.6 1.6 0 012.6 1h3M11.1 11.9L15 8l-3.9-3.9M15 8H5.7',
    },
    attributes
  );
}

/**
 * The verification badge, filled.
 *
 * @param {number} [size]
 * @param {Record<string, string | undefined>} [attributes]
 */
export function verificationIcon(size = 12, attributes = {}) {
  return svgElement(
    'svg',
    { xmlns: SVG_NS, width: String(size), height: String(size), viewBox: '0 0 16 16', ...attributes },
    [
      svgElement('path', {
        fill: 'currentColor',
        d: 'm5.823 14.822-1.28.206a.824.824 0 0 1-.9-.52l-.463-1.212a.824.824 0 0 0-.476-.476l-1.212-.462a.824.824 0 0 1-.52-.9l.206-1.281a.824.824 0 0 0-.175-.65L.185 8.52a.824.824 0 0 1 0-1.04l.818-1.006a.824.824 0 0 0 .175-.65L.972 4.542a.824.824 0 0 1 .52-.9l1.212-.463a.824.824 0 0 0 .476-.476l.462-1.212a.824.824 0 0 1 .9-.52l1.281.206a.824.824 0 0 0 .65-.175L7.48.185a.824.824 0 0 1 1.04 0l1.006.818a.824.824 0 0 0 .65.175l1.281-.206a.824.824 0 0 1 .9.52l.463 1.212c.084.22.257.392.476.476l1.212.462c.365.14.582.515.52.9l-.206 1.281a.824.824 0 0 0 .175.65l.818 1.007a.824.824 0 0 1 0 1.04l-.818 1.006a.824.824 0 0 0-.175.65l.206 1.281a.824.824 0 0 1-.52.9l-1.212.463a.824.824 0 0 0-.476.476l-.462 1.212a.824.824 0 0 1-.9.52l-1.281-.206a.824.824 0 0 0-.65.175l-1.007.818a.824.824 0 0 1-1.04 0l-1.006-.818a.824.824 0 0 0-.65-.175z',
      }),
      svgElement('path', {
        fill: 'none',
        stroke: '#fff',
        'stroke-width': '1.6',
        'stroke-linecap': 'round',
        'stroke-linejoin': 'round',
        d: 'M4.755 8.252 7 10.5l4.495-4.495',
      }),
    ]
  );
}
