import { classes, element } from '../../common/dom.ts';

const KIND = { primary: 'form-button_primary', secondary: 'form-button_secondary', link: 'form-button_link' };
const SIZE = { middle: 'form-button_middle', large: 'form-button_large' };

interface ButtonLook {
  kind?: 'primary' | 'secondary' | 'link';
  size?: 'middle' | 'large';
  mix?: string | string[];
  className?: string;
  /** button when not given */
  type?: 'button' | 'submit' | 'reset';
}

/** The class of a widget button: its kind, size and any extra classes. */
export function buttonClassName({ kind, size, mix, className }: ButtonLook) {
  return classes(
    'form-button',
    kind && KIND[kind],
    size && SIZE[size],
    ...(Array.isArray(mix) ? mix : [mix]),
    className,
  );
}

/**
 * A widget button with the class buttonClassName gives it. The caller sets the text,
 * handlers and any further attributes.
 */
export function buttonElement(look: ButtonLook) {
  return element('button', { class: buttonClassName(look), type: look.type ?? 'button' });
}
