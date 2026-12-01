// The Telegram sign-in step in plain TypeScript: how to start the bot, the QR code on a wide
// screen, the error and the Check button. The nodes sit side by side in the caller's element,
// as the preact TelegramLink's fragment did; nodes() lists them in order after each update.

import { classes, element } from '../../common/dom.ts';
import { API_BASE, BASE_URL } from '../../common/constants.config.ts';
import { intl } from '../../common/intl.ts';
import { buttonElement } from '../button/button-element.ts';
import { messages } from './telegram.messages.ts';
import styles from './telegram-link.module.css';

// the paragraph is assembled from separate messages, and Japanese and Chinese put no spaces
// between words, so joining their fragments with one would put spaces mid-sentence
const SPACELESS_LOCALES = new Set(['ja', 'zh', 'zh-tw']);

interface TelegramLinkProps {
  bot: string;
  token: string;
  /** the Check button was pressed */
  onSubmit: (evt: Event) => void;
  errorMessage?: string | null;
}

export function telegramLink(initial: TelegramLinkProps) {
  let props = initial;

  const say = (name: keyof typeof messages) => intl.formatMessage(messages[name]);
  const gap = SPACELESS_LOCALES.has(intl.locale) ? '' : ' ';

  const link = element('a', { target: '_blank', rel: 'noopener noreferrer', href: '' }, [say('telegramLink')]);
  // the hint at the QR code, which only a wide screen shows
  const qrNote = document.createTextNode('');
  const paragraph = element('p', { class: classes('telegram', styles.telegram) }, [
    `${say('telegramMessage1')}${gap}`,
    link,
    qrNote,
    `${gap}${say('telegramMessage2')}`,
    element('br'),
    say('telegramMessage3'),
  ]);

  const qr = element('img', {
    src: '',
    height: 200,
    width: 200,
    class: classes('telegram-qr', styles.telegramQR),
    alt: say('telegramQR'),
  });

  const error = element('div', { class: classes('auth-error', styles.error) });

  const check = buttonElement({
    kind: 'primary',
    size: 'large',
    className: classes('auth-submit', styles.button),
  });
  check.textContent = say('telegramCheck');
  check.addEventListener('click', (evt) => props.onSubmit(evt));

  let nodes: Node[] = [];
  render();

  function render() {
    const address = `https://t.me/${props.bot}/?start=${props.token}`;
    const wide = window.screen.width >= 768;

    link.href = address;
    qrNote.data = wide ? `${gap}${say('telegramOptionalQR')}` : '';
    // only on a screen that shows it: an image loads its source even while it is off the page, and
    // the server makes a PNG for each request
    const source = `${BASE_URL}${API_BASE}/qr/telegram?url=${address}`;
    if (wide && qr.getAttribute('src') !== source) {
      qr.src = source;
    }
    error.textContent = props.errorMessage ?? '';

    nodes = [paragraph];
    if (wide) {
      nodes.push(qr);
    }
    if (props.errorMessage) {
      nodes.push(error);
    }
    nodes.push(check);
  }

  return {
    /** the nodes to place, in order */
    nodes: () => nodes,
    update(next: TelegramLinkProps) {
      props = next;
      render();
    },
  };
}
