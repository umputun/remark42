// The user's website in the profile, a link for anyone and, on the reader's own profile when the server allows
// websites, a form to add, change or remove it. mountProfileWebsite fills an element the caller owns, and update()
// redraws it in place.

import { element, placeChildren, setUnavailable } from '../../common/dom.ts';
import { defineMessages, intl } from '../../common/intl.ts';
import { getMyWebsite, setMyWebsite } from '../../common/api.ts';
import { buttonElement } from '../auth/components/button-element.ts';
import { inputElement } from '../input/input-element.ts';
import { displayWebsite, safeWebsite } from './website-url.ts';

export interface ProfileWebsiteProps {
  /** website from the comment that opened the profile */
  website?: string;
  /** the profile belongs to the signed-in user, who can edit the website */
  isCurrent: boolean;
}

/** @param root  an empty element; its attributes and children are this component's */
export function mountProfileWebsite(root: HTMLElement, initial: ProfileWebsiteProps) {
  let props = initial;
  let value = props.website;
  let enabled = false;
  let asked = false;
  let editing = false;
  let invalid = false;
  let saving = false;

  const say = (name: keyof typeof messages) => intl.formatMessage(messages[name]);

  const link = element('a', {
    class: 'profile-website',
    target: '_blank',
    rel: 'nofollow ugc noopener noreferrer',
  });
  const toggle = buttonElement({ kind: 'link', size: 'xs', className: 'profile-website-toggle' });
  toggle.addEventListener('click', () => {
    input.value = value ?? '';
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
  const error = element('p', { role: 'alert', class: 'profile-website-error' }, [say('invalid')]);
  const save = buttonElement({ kind: 'hollow', size: 'xs' });
  save.type = 'submit';
  save.textContent = say('save');
  const cancel = buttonElement({ kind: 'link', size: 'xs' });
  cancel.type = 'button';
  cancel.textContent = say('cancel');
  cancel.addEventListener('click', () => {
    editing = false;
    render();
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

  async function store(next: string) {
    if (saving) {
      return;
    }
    saving = true;
    invalid = false;
    render();
    try {
      const res = await setMyWebsite(next.trim());
      value = res.website || undefined;
      editing = false;
    } catch {
      invalid = true;
    } finally {
      saving = false;
      render();
    }
  }

  function askOwnWebsite() {
    if (asked || !props.isCurrent) {
      return;
    }
    asked = true;
    // the own website comes from the server, so it also shows before the user has comments;
    // a rejection means the feature is disabled and nothing is rendered for editing
    getMyWebsite()
      .then((res) => {
        value = res.website || undefined;
        enabled = true;
      })
      .catch(() => {
        enabled = false;
      })
      .finally(render);
  }

  function render() {
    const href = safeWebsite(value);
    const parts: Node[] = [];
    if (href) {
      link.href = href;
      link.title = href;
      link.textContent = displayWebsite(href);
      parts.push(link);
    }
    if (props.isCurrent && enabled) {
      if (editing) {
        input.toggleAttribute('aria-invalid', invalid);
        // the pressed button keeps the focus while the website is saved
        setUnavailable(save, saving);
        setUnavailable(remove, saving);
        placeChildren(actions, href ? [save, cancel, remove] : [save, cancel]);
        placeChildren(form, invalid ? [input, error, actions] : [input, actions]);
        placeChildren(root, [form]);
        return;
      }
      toggle.textContent = say(href ? 'edit' : 'add');
      parts.push(toggle);
    }
    placeChildren(root, parts);
  }

  function update(next: ProfileWebsiteProps) {
    if (next.website !== props.website && !props.isCurrent) {
      value = next.website;
    }
    props = next;
    askOwnWebsite();
    render();
  }

  askOwnWebsite();
  render();

  return { update };
}

const messages = defineMessages({
  add: { id: 'profile.website-add', defaultMessage: 'Add your website' },
  edit: { id: 'profile.website-edit', defaultMessage: 'Edit website' },
  remove: { id: 'profile.website-remove', defaultMessage: 'Remove website' },
  save: { id: 'profile.website-save', defaultMessage: 'Save' },
  cancel: { id: 'profile.website-cancel', defaultMessage: 'Cancel' },
  label: { id: 'profile.website-label', defaultMessage: 'Website' },
  placeholder: { id: 'profile.website-placeholder', defaultMessage: 'https://example.com' },
  invalid: { id: 'profile.website-invalid', defaultMessage: 'Enter a valid web address starting with http or https' },
});
