/**
 * @jest-environment jsdom
 * @jest-environment-options {"url": "https://remark42.example.com/web/iframe.html"}
 */

/**
 * A widget framed by another host over https, which the backend serves from the embedded session
 * unless the frame sends remark42's own session for the same account. Every other fetcher suite runs
 * on an http page that is not framed, where the embedded session never applies
 */
jest.mock('./settings', () => ({
  siteId: 'remark',
}));
jest.mock('./constants', () => ({
  ...jest.requireActual('./constants'),
  BASE_URL: 'https://remark42.example.com',
  IS_THIRD_PARTY: true,
}));

import {
  apiFetcher,
  JWT_HEADER,
  JWT_COOKIE_NAME,
  XSRF_COOKIE,
  XSRF_HEADER,
  EMBEDDED_XSRF_COOKIE,
  dropSession,
} from './fetcher';
import { PARTITIONED_COOKIE_HEADER } from './fetcher-core';
import * as cookies from './cookies';

function mockFetch(headers: Record<string, string> = {}) {
  window.fetch = jest.fn().mockImplementation(() => ({
    status: 200,
    headers: new Headers(headers),
    async json() {
      return {};
    },
    async text() {
      return '{}';
    },
  }));
}

const lastHeaders = () => {
  const { calls } = (window.fetch as jest.Mock).mock;
  return calls[calls.length - 1][1].headers;
};

describe('embedded session', () => {
  const jar: Record<string, string> = {};

  beforeEach(() => {
    Object.keys(jar).forEach((k) => delete jar[k]);
    jest.spyOn(cookies, 'getCookie').mockImplementation((name) => jar[name]);
  });

  afterEach(() => {
    jest.restoreAllMocks();
  });

  it('sends the embedded xsrf token and no JWT header while its xsrf cookie is there', async () => {
    // a token in memory from before the frame moved over, and the site's own pair beside it
    mockFetch({ [JWT_HEADER]: 'site.jwt.token' });
    await apiFetcher.get('/anything');
    Object.assign(jar, { [XSRF_COOKIE]: 'site-id', [EMBEDDED_XSRF_COOKIE]: 'embedded-id' });

    mockFetch();
    await apiFetcher.get('/anything');
    expect(lastHeaders()[PARTITIONED_COOKIE_HEADER]).toBe('1');
    expect(lastHeaders()).not.toHaveProperty(JWT_HEADER);
    expect(lastHeaders()[XSRF_HEADER]).toBe('embedded-id');

    // the backend expired the embedded pair: the frame is on the site's session
    delete jar[EMBEDDED_XSRF_COOKIE];
    mockFetch();
    await apiFetcher.get('/anything');
    expect(lastHeaders()[XSRF_HEADER]).toBe('site-id');
    dropSession();
  });

  it.each([
    [
      'the embedded session',
      { [EMBEDDED_XSRF_COOKIE]: 'embedded-id', [XSRF_COOKIE]: 'site-id' },
      [[EMBEDDED_XSRF_COOKIE, false]],
    ],
    [
      'the ordinary session',
      { [XSRF_COOKIE]: 'site-id' },
      [
        [JWT_COOKIE_NAME, false],
        [XSRF_COOKIE, false],
      ],
    ],
  ])('clears only the xsrf cookie of %s on a 401', async (_, cookieSet, cleared) => {
    const clear = jest.spyOn(cookies, 'clearAuthCookie').mockImplementation(jest.fn());
    Object.assign(jar, cookieSet);
    window.fetch = jest.fn().mockImplementation(() => {
      // the response that refuses the embedded session expires its pair before script sees it
      delete jar[EMBEDDED_XSRF_COOKIE];
      return { status: 401, headers: new Headers(), json: async () => ({}), text: async () => '{}' };
    });

    await expect(apiFetcher.get('/anything')).rejects.toBeTruthy();
    expect(clear.mock.calls).toEqual(cleared);
  });

  it.each([
    ['on the embedded session', { [EMBEDDED_XSRF_COOKIE]: 'embedded-id', [XSRF_COOKIE]: 'site-id' }],
    ['on the ordinary one', { [XSRF_COOKIE]: 'site-id' }],
  ])('clears the xsrf cookies of both sessions %s', (_, cookieSet) => {
    const clear = jest.spyOn(cookies, 'clearAuthCookie').mockImplementation(jest.fn());
    Object.assign(jar, cookieSet);

    dropSession(true);
    expect(clear.mock.calls).toEqual([
      [EMBEDDED_XSRF_COOKIE, true],
      [JWT_COOKIE_NAME, true],
      [XSRF_COOKIE, true],
    ]);
  });
});
