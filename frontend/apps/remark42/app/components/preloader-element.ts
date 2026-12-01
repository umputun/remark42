import { classes, element } from '../common/dom.ts';
import { intl } from '../common/intl.ts';
import { messages } from './auth/auth.messages.ts';

/**
 * The loading dots, drawn as the preact Preloader draws them, with the label the spinner has. They
 * are an indeterminate progress bar, a role that takes a name and is announced with it; a plain
 * div may not be named, so assistive technology can skip the label.
 */
export function preloaderElement(className?: string) {
  return element('div', {
    class: classes('preloader', className),
    role: 'progressbar',
    'aria-label': intl.formatMessage(messages.loading),
    'data-testid': 'preloader',
  });
}
