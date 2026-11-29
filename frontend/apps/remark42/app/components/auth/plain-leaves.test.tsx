import { createIntl } from 'common/intl';
import en from 'locales/en.json';
import { avatarElement } from 'components/avatar/avatar-element.js';
import { inputElement } from 'components/input/input-element.js';
import { telegramLink } from 'components/telegram/telegram-link-element.js';
import { textareaElement } from 'components/textarea-element.js';

import { BASE_URL } from 'common/constants.config';

import { oauthList } from './components/oauth-list.js';

const screenWidth = window.screen.width;

afterEach(() => {
  Object.defineProperty(window.screen, 'width', { value: screenWidth, configurable: true });
});

function html(...nodes: Node[]) {
  const box = document.createElement('div');
  box.append(...nodes);
  return box.innerHTML;
}

describe('the plain leaves', () => {
  it('a field holds its value as the property, as the preact Input does', () => {
    const input = inputElement({}, { value: 'typed' });

    expect(input.value).toBe('typed');
    expect(input.hasAttribute('value')).toBe(false);
  });

  it('the avatar changes the same image', () => {
    const avatar = avatarElement({ size: 20 });
    const { img } = avatar;

    avatar.update({ url: 'https://example.com/a.png', size: 20, identicon: true });

    expect(avatar.img).toBe(img);
    expect(img.outerHTML).toBe(
      avatarElement({ url: 'https://example.com/a.png', size: 20, identicon: true }).img.outerHTML
    );
  });

  it('the textarea carries its id as the test id', () => {
    const { textarea } = textareaElement({ id: 'text' });

    expect(textarea.id).toBe('text');
    expect(textarea.getAttribute('data-testid')).toBe('text');
  });

  it('a controlled textarea leaves the height to setValue, and an uncontrolled one measures on input', () => {
    const onInput = jest.fn();
    const controlled = textareaElement({}, { onInput, controlled: true });
    const free = textareaElement({}, { onInput });

    controlled.textarea.dispatchEvent(new Event('input'));
    free.textarea.dispatchEvent(new Event('input'));

    expect(controlled.textarea.style.height).toBe('');
    expect(free.textarea.style.height).toBe('0px');
    expect(onInput).toHaveBeenCalledTimes(2);

    controlled.setValue('text');
    expect(controlled.textarea.value).toBe('text');
    expect(controlled.textarea.style.height).toBe('0px');
  });

  it.each([
    ['en', 'Open Telegram using this link or by scanning the QR code and click'],
    // the paragraph is put together from separate messages, and Japanese puts no spaces between them
    ['ja', 'Open Telegramusing this linkor by scanning the QR codeand click'],
  ])('the Telegram step in %s joins its parts as the language does', (locale, start) => {
    Object.defineProperty(window.screen, 'width', { value: 1024, configurable: true });
    const nodes = telegramLink(
      { bot: 'remark_bot', token: 'tok', onSubmit: jest.fn() },
      createIntl(locale, en)
    ).nodes();

    expect(nodes[0].textContent).toContain(start);
  });

  it('the Telegram step shows the QR code on a wide screen and an error when there is one', () => {
    Object.defineProperty(window.screen, 'width', { value: 1024, configurable: true });
    const props = { bot: 'remark_bot', token: 'tok', onSubmit: jest.fn(), errorMessage: 'not confirmed' };
    const markup = html(...telegramLink(props, createIntl('en', en)).nodes());

    expect(markup).toContain('/qr/telegram?url=https://t.me/remark_bot/?start=tok');
    expect(markup).toContain('not confirmed');
  });

  it('the Telegram step loads no QR code on a narrow screen', () => {
    Object.defineProperty(window.screen, 'width', { value: 360, configurable: true });
    const sources = jest.spyOn(HTMLImageElement.prototype, 'src', 'set');

    telegramLink({ bot: 'b', token: 't', onSubmit: jest.fn() }, createIntl('en', en)).update({
      bot: 'b',
      token: 'u',
      onSubmit: jest.fn(),
    });

    expect(sources.mock.calls.filter(([src]) => String(src).includes('/qr/telegram'))).toEqual([]);
    sources.mockRestore();
  });

  it('the OAuth list keeps its class names, loads its icons from the server and links to the login', () => {
    const { root } = oauthList(['google'], { intl: createIntl('en', en), theme: 'light', onOauthClick: jest.fn() });

    expect(root.getAttribute('class')).toContain('oauth');
    expect(root.querySelector('li')?.getAttribute('class')).toContain('oauth-item');
    expect(root.querySelector('a')?.getAttribute('class')).toContain('oauth-button');
    expect(root.querySelector('img')?.getAttribute('class')).toContain('oauth-icon');
    expect(root.querySelector('img')?.getAttribute('src')).toBe('http://test.com/web/google.svg');
    expect(root.querySelector('a')?.getAttribute('href')).toBe(
      `${BASE_URL}/auth/google/login?from=http%3A%2F%2Flocalhost%2F%3FselfClose&site=remark`
    );
  });

  // a source set again, even to the same value, makes the browser load the image afresh, so an icon
  // or avatar redrawn while it loads is not shown
  it.each([
    [
      'the OAuth list',
      () => {
        const deps = { intl: createIntl('en', en), theme: 'light' as const, onOauthClick: jest.fn() };
        const list = oauthList(['google', 'dev'], deps);
        return { root: list.root, again: () => list.update({ ...deps }) };
      },
    ],
    [
      'the avatar',
      () => {
        const avatar = avatarElement({ url: 'https://example.com/a.png', size: 20 });
        return { root: avatar.img, again: () => avatar.update({ url: 'https://example.com/a.png', size: 20 }) };
      },
    ],
  ])('%s keeps its image sources across an update that does not change them', async (_, make) => {
    const { root, again } = make();
    const writes: MutationRecord[] = [];
    const watch = new MutationObserver((records) => writes.push(...records));
    watch.observe(root, { attributes: true, attributeFilter: ['src'], subtree: true });

    again();
    writes.push(...watch.takeRecords());
    watch.disconnect();

    expect(writes).toEqual([]);
  });

  // the step sits inside the comment form, so a submit button there would also post the draft
  it('the Telegram step does not submit the form it is placed in when Check is pressed', () => {
    const onSubmit = jest.fn();
    const onFormSubmit = jest.fn((evt: Event) => evt.preventDefault());
    const form = document.createElement('form');
    form.addEventListener('submit', onFormSubmit);
    form.append(...telegramLink({ bot: 'b', token: 't', onSubmit }, createIntl('en', en)).nodes());
    document.body.append(form);

    (form.querySelector('.auth-submit') as HTMLButtonElement).click();

    expect(onSubmit).toHaveBeenCalledTimes(1);
    expect(onFormSubmit).not.toHaveBeenCalled();
    form.remove();
  });

  it('the Telegram step sends a press of Check to the latest handler, keeping its nodes', () => {
    const first = jest.fn();
    const latest = jest.fn();
    const step = telegramLink({ bot: 'b', token: 't', onSubmit: first }, createIntl('en', en));
    const before = step.nodes();

    step.update({ bot: 'b', token: 't', onSubmit: latest });
    (step.nodes()[step.nodes().length - 1] as HTMLButtonElement).click();

    expect(step.nodes()).toHaveLength(before.length);
    step.nodes().forEach((node, i) => expect(node).toBe(before[i]));
    expect(latest).toHaveBeenCalledTimes(1);
    expect(first).not.toHaveBeenCalled();
  });
});
