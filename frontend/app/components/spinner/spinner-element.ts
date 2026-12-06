import { classes, element } from '../../common/dom.ts';
import { intl } from '../../common/intl.ts';
import { messages } from '../auth/auth.messages.ts';

/** The loading spinner. */
export function spinnerElement(color?: 'white' | 'gray') {
  return element('div', {
    class: classes('spinner', color === 'gray' && 'spinner_dark'),
    role: 'presentation',
    'aria-label': intl.formatMessage(messages.loading),
    'data-testid': 'spinner',
  });
}
