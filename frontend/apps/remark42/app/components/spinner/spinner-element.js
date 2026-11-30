import { classes } from '../../common/dom.js';
import { intl } from '../../common/intl.ts';
import { messages } from '../auth/auth.messages.ts';
import styles from './spinner.module.css';

/**
 * The loading spinner, drawn as the preact Spinner draws it.
 *
 * @param {'white' | 'gray'} [color]
 */
export function spinnerElement(color) {
  const spinner = document.createElement('div');
  spinner.className = classes('spinner', styles.root, color === 'gray' && styles.dark);
  spinner.setAttribute('role', 'presentation');
  spinner.setAttribute('aria-label', intl.formatMessage(messages.loading));
  spinner.dataset.testid = 'spinner';
  return spinner;
}
