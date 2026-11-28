import fetchMock from 'jest-fetch-mock';

import type { Comment } from 'common/types';

const comment = {
  id: 'c1',
  text: '<p>שלום עולם</p>',
  user: { name: 'Dana' },
  locator: { url: 'https://example.com/post/', site: 'remark' },
  title: 'A post',
  delete: false,
} as unknown as Comment;

/** the entry reads remark_config and the document on import, so every case loads a fresh copy */
async function loadEntry(locale: string) {
  window.remark_config = { host: 'http://test.com', site_id: 'remark', locale };
  document.head.innerHTML = '';
  document.body.innerHTML = '<div class="remark42__last-comments"></div>';
  await jest.isolateModulesAsync(async () => {
    await import('./last-comments.js');
  });
}

async function articles(): Promise<NodeListOf<HTMLElement>> {
  let found = document.querySelectorAll<HTMLElement>('.remark42__last-comments article');
  for (let i = 0; i < 50 && found.length === 0; i++) {
    await new Promise((resolve) => setTimeout(resolve, 0));
    found = document.querySelectorAll<HTMLElement>('.remark42__last-comments article');
  }
  return found;
}

describe('the last comments entry', () => {
  afterEach(() => {
    fetchMock.resetMocks();
  });

  it('draws the feed without waiting for any other request', async () => {
    // the feed answers, and every other request is held forever: a list that waits for a message
    // catalogue, or anything else, never draws
    fetchMock.mockResponse((request) =>
      request.url.includes('/api/v1/last/') ? Promise.resolve(JSON.stringify([comment])) : new Promise(() => {})
    );

    await loadEntry('he');

    expect(await articles()).toHaveLength(1);
  });

  it('asks the server for the feed and for nothing else', async () => {
    fetchMock.mockResponse(JSON.stringify([comment]));

    await loadEntry('he');
    await articles();

    const urls = fetchMock.mock.calls.map(([input]) => (typeof input === 'string' ? input : (input as Request).url));
    expect(urls).toHaveLength(1);
    expect(urls[0]).toContain('/api/v1/last/');
  });

  it('takes the direction from the locale alone', async () => {
    fetchMock.mockResponse(JSON.stringify([comment]));

    await loadEntry('he');
    await articles();

    expect(document.querySelector<HTMLElement>('.remark42__last-comments > div')?.dir).toBe('rtl');
  });
});
