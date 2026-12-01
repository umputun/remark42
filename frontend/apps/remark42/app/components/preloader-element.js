import { classes } from '../common/dom.js';
import { messages } from './auth/auth.messages.ts';

/**
 * The loading dots, drawn as the preact Preloader draws them, with the label the spinner has. They
 * are an indeterminate progress bar, a role that takes a name and is announced with it; a plain
 * div may not be named, so assistive technology can skip the label.
 *
 * @param {import('../common/intl-message.ts').IntlShape} intl
 * @param {string} [className]
 */
export function preloaderElement(intl, className) {
  const preloader = document.createElement('div');
  preloader.className = classes('preloader', className);
  preloader.setAttribute('role', 'progressbar');
  preloader.setAttribute('aria-label', intl.formatMessage(messages.loading));
  preloader.dataset.testid = 'preloader';
  return preloader;
}
