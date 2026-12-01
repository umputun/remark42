import { classes, element } from '../../common/dom.ts';
import { intl } from '../../common/intl.ts';
import { messages } from '../auth/auth.messages.ts';
import styles from './spinner.module.css';

/** The loading spinner, drawn as the preact Spinner draws it. */
export function spinnerElement(color?: 'white' | 'gray') {
  return element('div', {
    class: classes('spinner', styles.root, color === 'gray' && styles.dark),
    role: 'presentation',
    'aria-label': intl.formatMessage(messages.loading),
    'data-testid': 'spinner',
  });
}
