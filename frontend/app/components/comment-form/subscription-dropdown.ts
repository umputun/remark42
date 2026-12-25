// The dropdown both subscriptions sit in: disabled, saying why, for a reader who is not registered,
// and holding a form that is made each time it opens and destroyed when it closes.

import { isUserAnonymous } from '../../utils/isUserAnonymous.ts';
import { type DropdownControl, dropdownElement } from '../dropdown/dropdown-element.ts';
import type { User } from '../../common/types.ts';

/**
 * @param root  an empty div; its attributes and children are this component's
 * @param initial  the reader; only a registered one can subscribe
 * @param openForm  builds the form into the element given, each time the dropdown opens
 */
export function subscriptionDropdown<F extends { update(user: User | null): void; destroy(): void }>(
  root: HTMLElement,
  initial: User | null,
  labels: { title: string; buttonTitle: string; onlyRegistered: string },
  openForm: (items: HTMLDivElement, user: User | null, control: DropdownControl) => F,
) {
  let user = initial;
  let title = labels.title;
  let form: F | null = null;
  let close = () => {};

  const dropdown = dropdownElement(root, dropdownProps(), (items, control) => {
    form = openForm(items, user, control);
    close = control.close;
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
      title,
      disabled: anonymous,
      buttonTitle: anonymous ? labels.onlyRegistered : labels.buttonTitle,
    };
  }

  return {
    /** @param nextTitle  the control's text, as the sentence around it words it */
    update(next: User | null, nextTitle: string = title) {
      // an open form holds the address, the step or the link of its reader, so it goes with them
      if (next?.id !== user?.id) {
        close();
      }
      user = next;
      title = nextTitle;
      dropdown.update(dropdownProps());
      form?.update(user);
    },
    destroy() {
      dropdown.destroy();
    },
  };
}
