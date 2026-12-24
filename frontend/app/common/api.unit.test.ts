import { beforeEach, describe, it } from 'node:test';
import assert from 'node:assert/strict';

// first, so the modules after it find a browser to read as they load
import '../tests/browser-globals.ts';
import { getUser, getUserComments, removeUserWebsite } from './api.ts';

let cookieWrites: string[] = [];
Object.assign(globalThis, {
  document: {
    get cookie() {
      return '';
    },
    set cookie(value: string) {
      cookieWrites.push(value);
    },
  },
});

/** every request made, by its address, with its method */
let requests: Array<URL & { method?: string }> = [];
/** answers each endpoint from the map by its path; a function that throws stands for a request that failed */
function serve(routes: Record<string, () => unknown>) {
  globalThis.fetch = (async (input: string, init?: { method?: string }) => {
    const url: URL & { method?: string } = new URL(String(input));
    url.method = init?.method?.toUpperCase();
    requests.push(url);
    const route = Object.keys(routes).find((p) => url.pathname.endsWith(p));
    const body = route ? routes[route]() : {};
    return new Response(JSON.stringify(body), { headers: { 'Content-Type': 'application/json' } });
  }) as unknown as typeof fetch;
}
const asked = (path: string) => requests.filter((u) => u.pathname.endsWith(path)).length;

beforeEach(() => {
  requests = [];
  cookieWrites = [];
});

describe('getUser', () => {
  it('loads /user when /auth/status reports the reader signed in', async () => {
    const user = { id: '1', name: 'user' };
    serve({ '/auth/status': () => ({ status: 'logged in', user: 'user' }), '/api/v1/user': () => user });

    assert.deepEqual(await getUser(), user);
    assert.equal(asked('/api/v1/user'), 1);
    assert.equal(requests.find((u) => u.pathname.endsWith('/api/v1/user'))?.method, 'GET');
  });

  it('is null and clears the session cookies when /auth/status reports nobody signed in', async () => {
    serve({ '/auth/status': () => ({ status: 'not logged in' }) });

    assert.equal(await getUser(), null);
    assert.equal(asked('/api/v1/user'), 0);
    assert.deepEqual(
      cookieWrites.map((c) => c.split('=')[0]),
      ['JWT', 'XSRF-TOKEN'],
    );
  });

  it('is null and leaves the cookies alone when /auth/status fails', async () => {
    serve({
      '/auth/status': () => {
        throw new TypeError('Load failed');
      },
    });

    assert.equal(await getUser(), null);
    assert.equal(asked('/api/v1/user'), 0);
    assert.deepEqual(cookieWrites, []);
  });
});

describe('getUserComments', () => {
  it('asks for the first ten comments of the user by default', async () => {
    serve({ '/comments': () => ({ comments: [], count: 0 }) });
    await getUserComments('1');

    const [url] = requests;
    assert.equal(url.method, 'GET');
    assert.equal(url.pathname, '/api/v1/comments');
    assert.equal(url.searchParams.get('user'), '1');
    assert.equal(url.searchParams.get('skip'), '0');
    assert.equal(url.searchParams.get('limit'), '10');
  });

  it('asks for the page given', async () => {
    serve({ '/comments': () => ({ comments: [], count: 0 }) });
    await getUserComments('1', { skip: 10, limit: 20 });

    const [url] = requests;
    assert.equal(url.method, 'GET');
    assert.equal(url.searchParams.get('skip'), '10');
    assert.equal(url.searchParams.get('limit'), '20');
  });
});

describe('removeUserWebsite', () => {
  it('names a user whose id has characters of an address in it', async () => {
    serve({});

    await removeUserWebsite('custom_team/member?1');
    assert.deepEqual(requests.map((u) => [u.method, u.pathname]), [
      ['DELETE', '/api/v1/admin/website/custom_team%2Fmember%3F1'],
    ]);
  });
});
