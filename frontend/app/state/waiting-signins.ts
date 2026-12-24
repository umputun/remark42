// The sign-in steps of this frame that wait for the browser to be signed in on another page, and how
// the frame takes such a sign-in when it is told of one

import { forgetToken, readXsrfToken, XSRF_COOKIE } from '../common/fetcher.ts';

const waitingSignins = new Set<() => Promise<boolean>>();

/**
 * Has `take` run when another page tells of a sign-in, before this frame shows that reader as one who
 * signed in elsewhere, which closes the form they are writing in. `take` says whether it signed them
 * in here, which leaves nothing to show. Returns what ends it
 */
export function takeSigninFirst(take: () => Promise<boolean>): () => void {
  waitingSignins.add(take);
  return () => {
    waitingSignins.delete(take);
  };
}

/** has this frame take a sign-in made on another page as its own, and says whether a step waited for it */
export async function takeSignin(): Promise<boolean> {
  // the backend reads a token sent in a header ahead of the cookie, so one kept from the reader
  // before would answer for them. Without the cookie that token is all the session this frame has
  if (readXsrfToken(XSRF_COOKIE)) forgetToken();
  return (await Promise.all([...waitingSignins].map((take) => take()))).includes(true);
}
