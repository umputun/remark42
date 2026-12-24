import assert from 'node:assert/strict';
import { beforeEach, describe, it } from 'node:test';

// first, so the modules after it find a browser to read as they load
import '../tests/browser-globals.ts';
import { getSignedInUser } from '../common/api.ts';
import { forgetToken } from '../common/fetcher.ts';
import { takeSignin, takeSigninFirst } from './waiting-signins.ts';

const page = { cookie: '' };
Object.assign(globalThis, { document: page });

/** the reader the cookies are signed in as; a token sent in a header is read ahead of them */
let inCookies = 'before';
const tokenOf = (id: string) => `e30.${btoa(JSON.stringify({ user: { id } }))}.sig`;
globalThis.fetch = (async (_: string, init: RequestInit) => {
  const token = new Headers(init.headers).get('X-JWT');
  const id = token ? JSON.parse(atob(token.split('.')[1])).user.id : inCookies;
  return new Response(JSON.stringify({ id }), {
    headers: { 'Content-Type': 'application/json', 'X-JWT': tokenOf(id) },
  });
}) as unknown as typeof fetch;

describe('a sign-in made on another page of the browser', () => {
  // this frame holds the token of the reader before when another page signs somebody else in
  beforeEach(async () => {
    forgetToken();
    page.cookie = '';
    inCookies = 'before';
    assert.equal((await getSignedInUser()).id, 'before');
    inCookies = 'after';
  });

  it('is looked up on the cookies, not on the token kept from the reader before', async () => {
    page.cookie = 'XSRF-TOKEN=after';

    await takeSignin();

    assert.equal((await getSignedInUser()).id, 'after');
  });

  it('leaves the token to a frame whose cookies are not to be had, which is its only session', async () => {
    await takeSignin();

    assert.equal((await getSignedInUser()).id, 'before');
  });

  it('is taken only where a step waiting for it says so', async () => {
    assert.equal(await takeSignin(), false);
    const stopFirst = takeSigninFirst(async () => false);
    assert.equal(await takeSignin(), false);
    const stopSecond = takeSigninFirst(async () => true);
    assert.equal(await takeSignin(), true);
    stopSecond();
    assert.equal(await takeSignin(), false);
    stopFirst();
  });

  it('is given to the waiting step on the cookies already', async () => {
    page.cookie = 'XSRF-TOKEN=after';
    let seen = '';
    const stop = takeSigninFirst(async () => {
      seen = (await getSignedInUser()).id;
      return true;
    });

    await takeSignin();
    stop();

    assert.equal(seen, 'after');
  });
});
