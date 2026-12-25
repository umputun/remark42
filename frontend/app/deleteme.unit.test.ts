import { beforeEach, describe, it, mock } from 'node:test';
import assert from 'node:assert/strict';

// first, so the modules after it find a browser to read as they load
import './tests/browser-globals.ts';

/** what the page shows: a title and a text, each an element here */
let shown: string[] = [];
let shownOnce: () => void;
/** the page's own start, which it leaves to the browser while the document loads */
let init: () => Promise<void>;
Object.assign(globalThis, {
  document: {
    cookie: '',
    readyState: 'loading',
    addEventListener: (_event: string, listener: typeof init) => (init = listener),
    getElementById: () => ({
      replaceChildren: (...children: Array<{ textContent: string }>) => {
        shown = children.map((child) => child.textContent);
        shownOnce();
      },
    }),
    createElement: () => ({ textContent: '' }),
  },
});
await import('./deleteme.ts');

/** opens the page as an admin whose request to delete the user is answered so */
async function open(removal: () => Promise<Response>) {
  const done = new Promise<void>((resolve) => (shownOnce = resolve));
  globalThis.fetch = (url) => {
    const { pathname } = new URL(String(url));
    if (pathname.endsWith('/auth/status')) return Promise.resolve(Response.json({ status: 'logged in' }));
    if (pathname.endsWith('/user')) return Promise.resolve(Response.json({ id: 'admin', admin: true }));
    assert.equal(pathname, '/api/v1/admin/deleteme');
    return removal();
  };
  await init();
  await done;
  return shown;
}

describe('the page that deletes a user', () => {
  beforeEach(() => {
    mock.method(console, 'error', () => undefined);
  });

  it('shows what the server deleted', async () => {
    const [title, text] = await open(() => Promise.resolve(Response.json({ user_id: 'github_1' })));

    assert.equal(title, 'User deleted successfully');
    assert.deepEqual(JSON.parse(text), { user_id: 'github_1' });
  });

  it("shows the server's own text of a refusal, whether its status has a message or not", async () => {
    for (const status of [400, 403]) {
      const refusal = Response.json({ code: 0, error: 'token is expired' }, { status });

      assert.deepEqual(await open(() => Promise.resolve(refusal)), ['Something went wrong', 'token is expired']);
    }
  });

  it('shows the message of the failure when the server gave no text', async () => {
    assert.deepEqual(await open(() => Promise.resolve(new Response('null', { status: 502 }))), [
      'Something went wrong',
      'Something went wrong. Please try again a bit later.',
    ]);
    assert.deepEqual(await open(() => Promise.reject(new TypeError('Load failed'))), [
      'Something went wrong',
      'Failed to fetch. Please check your internet connection or try again a bit later',
    ]);
  });
});
