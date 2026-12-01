import { classes, element } from '../../common/dom.ts';
import styles from './button.module.css';

const KIND = { primary: styles.kindPrimary, secondary: styles.kindSecondary, link: styles.kindLink };
const SIZE = { middle: styles.sizeMiddle, large: styles.sizeLarge };

interface ButtonLook {
  kind?: 'primary' | 'secondary' | 'link';
  size?: 'middle' | 'large';
  mix?: string | string[];
  className?: string;
  /** button when not given */
  type?: 'button' | 'submit' | 'reset';
}

/** The class the preact Button in this directory gives a button. */
export function buttonClassName({ kind, size, mix, className }: ButtonLook) {
  return classes(styles.root, kind && KIND[kind], size && SIZE[size], ...(Array.isArray(mix) ? mix : [mix]), className);
}

/**
 * A button drawn as the preact Button in this directory draws it. The caller sets the text,
 * handlers and any further attributes.
 */
export function buttonElement(look: ButtonLook) {
  return element('button', { class: buttonClassName(look), type: look.type ?? 'button' });
}
