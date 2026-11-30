import { classes, element } from '../../common/dom.js';
import styles from './input.module.css';

/**
 * @typedef {object} InputLook
 * @property {string} [className]
 * @property {string} [type]  text when not given
 */

/**
 * A field with these attributes. `value` is set as the property, so it is not written into the
 * markup.
 *
 * @param {InputLook} look
 * @param {Record<string, import('../../common/dom.js').AttributeValue>} [attributes]
 */
export function inputElement(look, attributes = {}) {
  return element('input', { class: classes(look.className, styles.input), type: look.type ?? 'text', ...attributes });
}
