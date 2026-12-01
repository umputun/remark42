import { classes, element } from '../../../common/dom.ts';
import styles from './button.module.css';

interface ButtonLook {
  kind?: 'transparent' | 'link' | 'hollow';
  size?: 'xs' | 'sm';
  className?: string;
  selected?: boolean;
}

/** The class the preact Button in this directory gives a button. */
export function buttonClassName({ kind, size, className, selected }: ButtonLook) {
  return classes(className, styles.button, kind && styles[kind], size && styles[size], selected && styles.selected);
}

/**
 * A button styled as the preact Button in this directory draws it. The caller sets its text,
 * handlers and disabled state, and appends a suffix in a `suffix` element of its own
 * (`suffixElement`).
 */
export function buttonElement(look: ButtonLook) {
  return element('button', { class: buttonClassName(look) });
}

/** The box the preact Button puts its suffix in, after the button's own content. */
export function suffixElement(content: Node) {
  return element('div', { class: styles.suffix }, [content]);
}
