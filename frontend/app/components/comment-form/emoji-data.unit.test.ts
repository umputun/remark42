import { afterEach, beforeEach, mock, test } from 'node:test';
import assert from 'node:assert/strict';

/**
 * The widget document of an instance mounted under a path, so a request built from the origin
 * alone, or from the configured host, would not match.
 */
const DOCUMENT = 'https://remark.example.com/comments/web/iframe.html?site_id=remark';

let fresh = 0;

/** a fresh module each time, as the table is kept for the life of the document */
async function freshLoader() {
  fresh += 1;
  const module: typeof import('./emoji-data.ts') = await import(`./emoji-data.ts?fresh=${fresh}`);
  return module.loadEmoji;
}

const fetchMock = mock.fn<typeof fetch>();

beforeEach(() => {
  fetchMock.mock.resetCalls();
  Object.assign(globalThis, { window: { location: { href: DOCUMENT } }, fetch: fetchMock });
});

afterEach(() => {
  Reflect.deleteProperty(globalThis, 'window');
});

function answer(body: string, status = 200) {
  return Promise.resolve(new Response(body, { status }));
}

test('asks for the table next to the document it runs in', async () => {
  fetchMock.mock.mockImplementationOnce(() => answer(JSON.stringify({ smile: '😄' })));
  const loadEmoji = await freshLoader();

  assert.deepEqual(await loadEmoji(), { smile: '😄' });
  assert.equal(fetchMock.mock.callCount(), 1);
  assert.equal(fetchMock.mock.calls[0].arguments[0], 'https://remark.example.com/comments/web/emoji.json');
});

test('fetches the table once however often it is asked for', async () => {
  fetchMock.mock.mockImplementationOnce(() => answer(JSON.stringify({ smile: '😄' })));
  const loadEmoji = await freshLoader();

  const [first, second] = await Promise.all([loadEmoji(), loadEmoji()]);
  await loadEmoji();

  assert.equal(second, first);
  assert.equal(fetchMock.mock.callCount(), 1);
});

test('rejects when the server does not have the table', async () => {
  fetchMock.mock.mockImplementationOnce(() => answer('not found', 404));
  const loadEmoji = await freshLoader();

  await assert.rejects(loadEmoji(), /404/);
});

test('asks again after a failed load', async () => {
  fetchMock.mock.mockImplementationOnce(() => Promise.reject(new Error('offline')), 0);
  fetchMock.mock.mockImplementationOnce(() => answer(JSON.stringify({ smile: '😄' })), 1);
  const loadEmoji = await freshLoader();

  await assert.rejects(loadEmoji(), /offline/);
  assert.deepEqual(await loadEmoji(), { smile: '😄' });
  assert.equal(fetchMock.mock.callCount(), 2);
});
