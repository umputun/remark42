import { classes, element } from '../../common/dom.js';
import { intl } from '../../common/intl.ts';
import { messages } from '../auth/auth.messages.ts';
import styles from './spinner.module.css';

/**
 * The loading spinner, drawn as the preact Spinner draws it.
 *
 * @param {'white' | 'gray'} [color]
 */
export function spinnerElement(color) {
  return element('div', {
    class: classes('spinner', styles.root, color === 'gray' && styles.dark),
    role: 'presentation',
    'aria-label': intl.formatMessage(messages.loading),
    'data-testid': 'spinner',
  });
}
