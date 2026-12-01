import { classes, element } from '../../../common/dom.ts';

interface ButtonLook {
  kind?: 'transparent' | 'link' | 'hollow';
  size?: 'xs' | 'sm';
  className?: string;
  selected?: boolean;
}

// a link is a hollow button with rules of its own on top, so it carries both classes
const KIND = {
  hollow: 'action-button_hollow',
  link: 'action-button_hollow action-button_link',
  transparent: 'action-button_transparent',
};
const SIZE = { xs: 'action-button_xs', sm: 'action-button_sm' };

/** The class of a sign-in button: its kind, size, selected state and any extra class. */
export function buttonClassName({ kind, size, className, selected }: ButtonLook) {
  return classes(
    className,
    'action-button',
    kind && KIND[kind],
    size && SIZE[size],
    selected && 'action-button_selected',
  );
}

/**
 * A sign-in button with the class buttonClassName gives it. The caller sets its text,
 * handlers and disabled state, and appends a suffix in a `suffix` element of its own
 * (`suffixElement`).
 */
export function buttonElement(look: ButtonLook) {
  return element('button', { class: buttonClassName(look) });
}

/** The box a button's suffix goes in, after the button's own content. */
export function suffixElement(content: Node) {
  return element('div', { class: 'action-button-suffix' }, [content]);
}
