import { classes, element } from '../../common/dom.ts';
import styles from './icon-button.module.css';

/**
 * A button holding an icon, drawn as the preact IconButton draws it. The caller sets the title,
 * the icon and the handler.
 */
export function iconButtonElement(className?: string) {
  return element('button', { class: classes('icon-button', className, styles.root) });
}
