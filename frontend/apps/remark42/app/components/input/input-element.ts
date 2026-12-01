import { type AttributeValue, classes, element } from '../../common/dom.ts';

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
  return element('input', { class: classes(look.className, 'input'), type: look.type ?? 'text', ...attributes });
}
