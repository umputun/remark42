import { classes, element, type AttributeValue } from '../../common/dom.ts';
import styles from './input.module.css';

interface InputLook {
  className?: string;
  /** text when not given */
  type?: string;
}

/**
 * A field with these attributes. `value` is set as the property, so it is not written into the
 * markup.
 */
export function inputElement(look: InputLook, attributes: Record<string, AttributeValue> = {}) {
  return element('input', { class: classes(look.className, styles.input), type: look.type ?? 'text', ...attributes });
}
