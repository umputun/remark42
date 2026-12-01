import { element } from '../../common/dom.js';
import styles from './__item/dropdown-item.module.css';

/**
 * One row of a dropdown, drawn as the preact DropdownItem draws it, holding the given nodes.
 *
 * @param {Node[]} children
 */
export function dropdownItemElement(children) {
  return element('div', { class: styles.root }, children);
}
