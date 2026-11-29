import '@testing-library/jest-dom';
import { fireEvent, screen } from '@testing-library/dom';

import { render } from 'tests/utils';
import { createIntl } from 'common/intl';
import en from 'locales/en.json';
import ja from 'locales/ja.json';

import { telegramLink } from './telegram-link-element.js';

const handleSubmitSpy = jest.fn();

/** the Telegram step's nodes, side by side in the container, or in a form inside it */
function drawLink(props: Parameters<typeof telegramLink>[0], { inForm = false } = {}) {
  return render((root, { intl }) => {
    const parent = inForm ? root.appendChild(document.createElement('form')) : root;
    parent.append(...telegramLink(props, intl).nodes());
  });
}

const defaultProps = {
  bot: 'remark42_bot',
  token: '718b5a43fb18136beb273e9261dd895578d00f63',
  onSubmit: handleSubmitSpy,
};

describe('the Telegram step', () => {
  let widthBackup: number;
  beforeAll(() => {
    widthBackup = window.screen.width;
  });
  afterAll(() => {
    Object.defineProperties(window.screen, {
      width: {
        writable: true,
        value: widthBackup!,
      },
    });
  });
  it.each([
    ['ja', ja, ''],
    ['en', en, ' '],
    // loadLocale matches catalogue names exactly, so an unconventional casing loads English;
    // the separator has to follow the catalogue that loaded rather than the requested name
    ['zh-TW', en, ' '],
  ])('joins the paragraph fragments correctly for %s', (locale, messages, gap) => {
    const m = messages as Record<string, string>;
    const container = document.createElement('div');
    container.append(...telegramLink(defaultProps, createIntl(locale, m)).nodes());
    const text = container.querySelector('p')?.textContent ?? '';
    const parts = [m['auth.telegram-message-1'], m['auth.telegram-link']];
    if (window.screen.width >= 768) {
      parts.push(m['auth.telegram-optional-qr']);
    }
    parts.push(m['auth.telegram-message-2']);
    expect(text).toBe(parts.join(gap) + m['auth.telegram-message-3']);
  });

  it('should render text', () => {
    drawLink(defaultProps);
    expect(screen.getByText(/Open Telegram/)).toBeInTheDocument();
    expect(screen.getByText(/using this link/)).toBeInTheDocument();
    expect(screen.getByText(/and click “Start” there./)).toBeInTheDocument();
    expect(screen.getByText(/Afterwards, click “Check” below./)).toBeInTheDocument();
  });
  it('should show QR code on desktop', () => {
    Object.defineProperties(window.screen, {
      width: {
        writable: true,
        value: 1000,
      },
    });
    drawLink(defaultProps);
    expect(screen.getByText(/or by scanning the QR code/)).toBeInTheDocument();
    expect(screen.getByAltText(/Telegram QR-code/)).toBeInTheDocument();
  });

  it('should show contain correct QR src', () => {
    Object.defineProperties(window.screen, {
      width: {
        writable: true,
        value: 1000,
      },
    });
    drawLink(defaultProps);
    expect(screen.getByAltText(/Telegram QR-code/)).toHaveAttribute(
      'src',
      `http://test.com/api/v1/qr/telegram?url=https://t.me/${defaultProps.bot}/?start=${defaultProps.token}`
    );
  });
  it('should NOT show QR code on mobile', () => {
    Object.defineProperties(window.screen, {
      width: {
        writable: true,
        value: 500,
      },
    });
    drawLink(defaultProps);
    expect(screen.queryByAltText(/Telegram QR-code/)).not.toBeInTheDocument();
  });

  it('does not submit the form it is placed in when Check is pressed', () => {
    const onFormSubmit = jest.fn((e: Event) => e.preventDefault());
    const { container } = drawLink(defaultProps, { inForm: true });
    container.querySelector('form')!.addEventListener('submit', onFormSubmit);

    fireEvent.click(screen.getByRole('button', { name: 'Check' }));

    expect(handleSubmitSpy).toHaveBeenCalled();
    expect(onFormSubmit).not.toHaveBeenCalled();
  });

  it('should show error if any', () => {
    drawLink({ ...defaultProps, errorMessage: 'Foo Error' });
    expect(screen.getByText('Foo Error')).toBeInTheDocument();
  });
});
