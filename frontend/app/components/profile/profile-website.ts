// The user's website in the profile, on a site that sets show_user_website: a link for anyone, a form to add, change
// or remove it on the reader's own profile, and for an admin a button that removes it. mountProfileWebsite asks for
// the website, fills an element the caller owns, and update() redraws it in place.

import { element, FOCUSABLE, focusLost, placeChildren, setAttributes, setUnavailable } from '../../common/dom.ts';
import { defineMessages, intl } from '../../common/intl.ts';
import { getUserWebsite, removeUserWebsite, setMyWebsite } from '../../common/api.ts';
import { extractErrorMessageFromResponse, RequestError } from '../../utils/errorUtils.ts';
import { buttonElement } from '../auth/components/button-element.ts';
import { questions } from '../confirm-dialog/questions.ts';
import { inputElement } from '../input/input-element.ts';
import { displayWebsite, safeWebsite } from './website-url.ts';

export interface ProfileWebsiteProps {
  /** whose profile it is */
  userId: string;
  /** the profile is the reader's own, who can change the website */
  isCurrent: boolean;
  /** the reader is an admin, who can remove the website of anyone */
  isAdmin: boolean;
}

/** @param root  an empty element; its attributes and children are this component's */
export function mountProfileWebsite(root: HTMLElement, initial: ProfileWebsiteProps) {
  let props = initial;
  let value = '';
  // the website came, so the form changes what is stored and not what failed to load
  let loaded = false;
  let editing = false;
  let saving = false;
  let error = '';
  // the address was refused, not the request that carried it
  let invalid = false;
  // the browser is no longer signed in as the owner, and the form stays for its address to be copied
  let readerLeft = false;

  const say = (name: keyof typeof messages) => intl.formatMessage(messages[name]);

  const link = element('a', {
    class: 'profile-website',
    target: '_blank',
    rel: 'nofollow ugc noopener noreferrer',
  });
  const toggle = buttonElement({ kind: 'link', size: 'xs', className: 'profile-website-toggle' });
  toggle.addEventListener('click', () => {
    input.value = value;
    error = '';
    invalid = false;
    editing = true;
    render();
    input.focus();
  });

  // type="text": the browser's url validation would reject «example.com», which the server accepts
  const input = inputElement({ className: 'profile-website-input' }, {
    inputmode: 'url',
    autocomplete: 'url',
    'aria-label': say('label'),
    placeholder: say('placeholder'),
    maxlength: 200,
  });
  const errorText = element('p', { role: 'alert', class: 'profile-website-error' });
  const save = buttonElement({ kind: 'hollow', size: 'xs' });
  save.type = 'submit';
  save.textContent = say('save');
  const cancel = buttonElement({ kind: 'link', size: 'xs' });
  cancel.type = 'button';
  cancel.textContent = say('cancel');
  cancel.addEventListener('click', () => {
    if (saving) {
      return;
    }
    editing = false;
    render();
    keepFocus();
  });
  const remove = buttonElement({ kind: 'link', size: 'xs' });
  remove.type = 'button';
  remove.textContent = say('remove');
  remove.addEventListener('click', () => store(''));
  const actions = element('div', { class: 'profile-website-actions' });
  const form = element('form', { class: 'profile-website-form' });
  form.addEventListener('submit', (evt) => {
    evt.preventDefault();
    store(input.value);
  });

  const moderate = buttonElement({ kind: 'link', size: 'xs', className: 'profile-website-toggle' });
  moderate.textContent = say('remove');
  moderate.addEventListener('click', () => {
    if (!saving) {
      question.ask(say('removeQuestion'), () => change(() => removeUserWebsite(props.userId).then(() => '')));
    }
  });
  const question = questions(root, render, () => keepFocus(moderate));

  function store(next: string) {
    change(() => setMyWebsite(next.trim()).then((res) => res.website));
  }

  /** runs the request, which gives the website as stored after it, and shows that, or why it failed */
  async function change(request: () => Promise<string>) {
    if (saving || readerLeft) {
      return;
    }
    saving = true;
    error = '';
    invalid = false;
    render();
    try {
      value = await request();
      editing = false;
    } catch (err) {
      // the server answers 400 to an address it does not take
      invalid = editing && err instanceof RequestError && err.status === 400;
      error = invalid ? say('invalid') : extractErrorMessageFromResponse(err, intl);
    }
    saving = false;
    render();
    keepFocus();
  }

  /**
   * the pressed button may be gone: the focus goes to `control` while it is on the page, else to what took the
   * button's place, or to the first control of the profile
   */
  function keepFocus(control?: HTMLElement) {
    if (focusLost(document)) {
      const next = control?.isConnected
        ? control
        : root.querySelector<HTMLElement>(FOCUSABLE) ?? document.querySelector<HTMLElement>(FOCUSABLE);
      next?.focus();
    }
  }

  function render() {
    const href = safeWebsite(value);
    errorText.textContent = error;
    // the pressed button keeps the focus while the request is on its way
    [save, remove, moderate].forEach((button) => setUnavailable(button, saving || readerLeft));
    setUnavailable(cancel, saving);
    // what is typed now would be lost once the answer closes the form
    input.readOnly = saving || readerLeft;

    if (props.isCurrent && editing) {
      setAttributes(input, { 'aria-invalid': invalid ? 'true' : null });
      placeChildren(actions, href ? [save, cancel, remove] : [save, cancel]);
      placeChildren(form, error ? [input, errorText, actions] : [input, actions]);
      placeChildren(root, [form]);
      return;
    }

    const parts: Node[] = [];
    if (href) {
      link.href = href;
      link.title = href;
      link.textContent = displayWebsite(href);
      parts.push(link);
    }
    if (props.isCurrent && loaded && !readerLeft) {
      toggle.textContent = say(href ? 'edit' : 'add');
      parts.push(toggle);
    } else if (props.isAdmin && href) {
      parts.push(question.place() ?? moderate);
      if (error) {
        parts.push(errorText);
      }
    }
    placeChildren(root, parts);
  }

  getUserWebsite(props.userId).then(({ website }) => {
    value = website;
    loaded = true;
    render();
  }, () => {
    // the profile is of use without the website, and offers no form that would write over one it does not know
  });

  return {
    update(next: ProfileWebsiteProps) {
      props = next;
      render();
    },
    /** The browser is no longer signed in as the reader. Says whether an address they have not saved stays on screen */
    keepAddress(): boolean {
      if (!editing || input.value.trim() === value) {
        return false;
      }
      readerLeft = true;
      error = extractErrorMessageFromResponse(new RequestError(401), intl);
      render();
      return true;
    },
  };
}

const messages = defineMessages({
  add: { id: 'profile.website-add', defaultMessage: 'Add your website' },
  edit: { id: 'profile.website-edit', defaultMessage: 'Edit website' },
  remove: { id: 'profile.website-remove', defaultMessage: 'Remove website' },
  removeQuestion: { id: 'profile.website-remove-question', defaultMessage: "Remove this user's website?" },
  save: { id: 'profile.website-save', defaultMessage: 'Save' },
  cancel: { id: 'profile.website-cancel', defaultMessage: 'Cancel' },
  label: { id: 'profile.website-label', defaultMessage: 'Website' },
  placeholder: { id: 'profile.website-placeholder', defaultMessage: 'https://example.com' },
  invalid: { id: 'profile.website-invalid', defaultMessage: 'Enter a website address such as https://example.com' },
});
