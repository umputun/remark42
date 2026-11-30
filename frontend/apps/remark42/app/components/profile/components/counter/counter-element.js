import { classes, element } from '../../../../common/dom.js';
import styles from './counter.module.css';

/**
 * The count of a profile's comments, drawn as the preact Counter drew it. The class is kept outside
 * the CSS modules so the browser suite can read the count: the production bundle hashes the module
 * names.
 *
 * @param {number} count
 */
export function counterElement(count) {
  return element('div', { class: classes('comments-counter', styles.container), 'data-testid': 'comments-counter' }, [
    String(count),
  ]);
}
