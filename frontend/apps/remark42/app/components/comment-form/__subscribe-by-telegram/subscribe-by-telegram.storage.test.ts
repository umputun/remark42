import { user } from '__stubs__/user';
import { render } from 'tests/utils';

import { drawTelegram, telegramArgs } from 'tests/subscriptions';

afterEach(() => {
  jest.restoreAllMocks();
});

// a frame whose storage the browser blocks throws on reading sessionStorage at all
it('draws the closed Telegram button where the browser blocks storage in the frame', () => {
  jest.spyOn(window, 'sessionStorage', 'get').mockImplementation(() => {
    throw new DOMException('The operation is insecure.', 'SecurityError');
  });

  const view = render(drawTelegram, { user, theme: 'light' });
  const { props, deps } = telegramArgs(view);
  view.part.update(props, deps);

  expect(view.getByTitle('Subscribe by Telegram')).toBeTruthy();
});
