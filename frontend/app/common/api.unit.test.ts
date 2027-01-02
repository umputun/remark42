import { beforeEach, describe, it } from 'node:test';
import assert from 'node:assert/strict';

// first, so the modules after it find a browser to read as they load
import '../tests/browser-globals.ts';
import {
  approveComment,
  blockUser,
  getComment,
  getUser,
  getUserComments,
  pinComment,
  putCommentVote,
  removeComment,
  removeMyComment,
  removeUserWebsite,
  removeVerifiedStatus,
  setVerifiedStatus,
  unblockUser,
  unpinComment,
  updateComment,
} from './api.ts';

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

describe('getComment', () => {
  it('asks for an id as stored by the server or an import', async () => {
    serve({});
    const ids = ['7c0a1ea0-5b1b-4b3c-8b1c-1f5bb1b1a0a1', '1234', 'dsq:5.1_a', 'a..b', 'c?d'];

    for (const id of ids) {
      await getComment(id);
    }
    assert.deepEqual(requests.map((u) => u.pathname), ids.map((id) => `/api/v1/id/${encodeURIComponent(id)}`));
  });

  it('rejects without a request an id that is not one segment of a path', async () => {
    serve({});

    for (const id of ['../user', 'a/b', '..\\user', '.', '..']) {
      await assert.rejects(() => getComment(id), id);
    }
    assert.deepEqual(requests, []);
  });
});

describe('an id in the path of a request', () => {
  const id = 'custom_team/member?1';
  const inPath = 'custom_team%2Fmember%3F1';
  const calls: Array<[name: string, call: () => Promise<unknown>, method: string, path: string]> = [
    ['blockUser', () => blockUser(id, 'permanently'), 'PUT', `/admin/user/${inPath}`],
    ['unblockUser', () => unblockUser(id), 'PUT', `/admin/user/${inPath}`],
    ['setVerifiedStatus', () => setVerifiedStatus(id), 'PUT', `/admin/verify/${inPath}`],
    ['removeVerifiedStatus', () => removeVerifiedStatus(id), 'PUT', `/admin/verify/${inPath}`],
    ['removeUserWebsite', () => removeUserWebsite(id), 'DELETE', `/admin/website/${inPath}`],
    ['putCommentVote', () => putCommentVote({ id, vote: 1 }), 'PUT', `/vote/${inPath}`],
    ['updateComment', () => updateComment({ id, text: 'text' }), 'PUT', `/comment/${inPath}`],
    ['removeMyComment', () => removeMyComment(id), 'PUT', `/comment/${inPath}`],
    ['pinComment', () => pinComment(id), 'PUT', `/admin/pin/${inPath}`],
    ['unpinComment', () => unpinComment(id), 'PUT', `/admin/pin/${inPath}`],
    ['removeComment', () => removeComment(id), 'DELETE', `/admin/comment/${inPath}`],
    [
      'approveComment',
      () => approveComment({ id, approved: 1, text: 'text' }),
      'PUT',
      `/admin/comment/${inPath}/approve`,
    ],
  ];

  for (const [name, call, method, path] of calls) {
    it(`is one segment of the address in ${name}, whatever characters it has`, async () => {
      serve({});

      await call();
      assert.deepEqual(requests.map((u) => [u.method, u.pathname]), [[method, `/api/v1${path}`]]);
    });
  }
});
