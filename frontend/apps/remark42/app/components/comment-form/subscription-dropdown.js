// The dropdown both subscriptions sit in: disabled, saying why, for a reader who is not registered,
// and holding a form that is made each time it opens and destroyed when it closes.

import { isUserAnonymous } from '../../utils/isUserAnonymous.ts';
import { dropdownElement } from '../dropdown/dropdown-element.js';

/** @typedef {import('../../common/types.ts').User} User */

/**
 * @template {{ update(user: User | null): void, destroy(): void }} F
 * @param {HTMLElement} root  an empty div; its attributes and children are this component's
 * @param {User | null} initial  the reader; only a registered one can subscribe
 * @param {{ title: string, buttonTitle: string, onlyRegistered: string }} labels
 * @param {(items: HTMLDivElement, user: User | null, control: import('../dropdown/dropdown-element.js').DropdownControl) => F} openForm
 *   builds the form into the element given, each time the dropdown opens
 */
export function subscriptionDropdown(root, initial, labels, openForm) {
  let user = initial;
  /** @type {F | null} */
  let form = null;

  const dropdown = dropdownElement(root, dropdownProps(), (items, control) => {
    form = openForm(items, user, control);
    return {
      destroy() {
        form?.destroy();
        form = null;
      },
    };
  });

  function dropdownProps() {
    const anonymous = isUserAnonymous(user);
    return {
      title: labels.title,
      disabled: anonymous,
      buttonTitle: anonymous ? labels.onlyRegistered : labels.buttonTitle,
    };
  }

  return {
    /** @param {User | null} next */
    update(next) {
      user = next;
      dropdown.update(dropdownProps());
      form?.update(user);
    },
    destroy() {
      dropdown.destroy();
    },
  };
}
