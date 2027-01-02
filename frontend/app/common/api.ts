import { siteId, url } from './settings.ts';
import { API_BASE, BASE_URL } from './constants.ts';
import type {
  BlockDuration,
  BlockedUser,
  Comment,
  Config,
  EmailSubVerificationStatus,
  Image,
  Sorting,
  Tree,
  User,
} from './types.ts';
import { adminFetcher, apiFetcher, authFetcher } from './fetcher.ts';
import { clearSessionCookies, currentSession } from './session.ts';

/* API methods */

export const getConfig = (): Promise<Config> => apiFetcher.get('/config');

/**
 * Requests the thread as a tree. `limit` asks for whole top-level threads up to that many comments,
 * `offsetId` for the ones after the given top-level comment; without either the whole thread comes.
 */
export const getPostComments = (sort: Sorting, { limit, offsetId }: { limit?: number; offsetId?: string } = {}) =>
  apiFetcher.get<Tree>('/find', {
    url,
    sort,
    format: 'tree',
    limit: limit || undefined,
    offset_id: offsetId || undefined,
  });

/**
 * Requests one comment of this thread; the server answers 400 for an id this thread does not hold. The id comes from
 * the address of the page, and a proxy may decode the path, so one that would name another path is not asked about
 */
export const getComment = (id: Comment['id']): Promise<Comment> =>
  /[/\\]|^\.+$/.test(id) ? Promise.reject() : apiFetcher.get(`/id/${encodeURIComponent(id)}`, { url });

export const getUserComments = (
  userId: User['id'],
  config: { limit: number; skip?: number } = { limit: 10, skip: 0 },
): Promise<{ comments: Comment[]; count: number }> => apiFetcher.get('/comments', { user: userId, ...config });

export const putCommentVote = ({
  id,
  vote,
}: {
  id: Comment['id'];
  vote: number;
}): Promise<Pick<Comment, 'id' | 'score'> & Partial<Pick<Comment, 'vote'>>> =>
  apiFetcher.put(`/vote/${encodeURIComponent(id)}`, { url, vote });

export const addComment = ({
  title,
  text,
  pid,
}: {
  title: string;
  text: string;
  pid?: Comment['id'];
}): Promise<Comment> =>
  apiFetcher.post(
    '/comment',
    {},
    {
      title,
      text,
      locator: { site: siteId, url },
      ...(pid ? { pid } : {}),
    },
  );

export const updateComment = ({ text, id }: { text: string; id: Comment['id'] }): Promise<Comment> =>
  apiFetcher.put(`/comment/${encodeURIComponent(id)}`, { url }, { text });

export const removeMyComment = (id: Comment['id']): Promise<void> =>
  apiFetcher.put(`/comment/${encodeURIComponent(id)}`, { url }, { delete: true });

export const getPreview = (text: string): Promise<string> => apiFetcher.post('/preview', {}, { text });

export async function getUser(): Promise<User | null> {
  // probe auth state via /auth/status (always 200, no console 401)
  const session = currentSession();
  const status = await authFetcher.get<{ status: string }>('/status').catch(() => null);
  if (status === null) {
    // probe failed (network blip, transient 5xx) - leave cookies alone, treat as unknown
    return null;
  }
  if (status.status !== 'logged in') {
    // explicit "not logged in" - clear stale cookies, preserving cleanup-on-probe behaviour previously triggered by /user 401
    clearSessionCookies(false, session);
    return null;
  }
  return getSignedInUser().catch(() => null);
}

/**
 * The current user as the API knows it, without the `/auth/status` probe `getUser` makes first.
 * Rejects when nobody is signed in
 */
export const getSignedInUser = (): Promise<User> => apiFetcher.get<User>('/user');

export const uploadImage = (image: File): Promise<Image> => {
  const data = new FormData();
  data.append('file', image);

  return apiFetcher.post<{ id: string }>('/picture', {}, data).then((resp) => ({
    name: image.name,
    size: image.size,
    type: image.type,
    url: `${BASE_URL + API_BASE}/picture/${resp.id}`,
  }));
};

/* Subscription methods */

/**
 * Start process of telegram subscription to updates
 */
export const telegramSubscribe = (): Promise<{
  bot: string;
  token: string;
}> => apiFetcher.get('/telegram/subscribe');

/**
 * Start process of telegram subscription to updates
 * Example of error response: {"code":0,"details":"can't set telegram for user","error":"request is not verified yet"}
 * Example of success response: {"updated":true}
 */
export const telegramCurrentSubscribtion = ({
  token,
}: {
  token: string;
}): Promise<{
  updated: boolean;
}> => apiFetcher.get('/telegram/subscribe', { tkn: token });

/**
 * Start process of telegram subscription to updates
 * Example of success response: {"deleted":true}
 */
export const telegramUnsubcribe = (): Promise<{ deleted: boolean }> => apiFetcher.delete('/telegram');

/**
 * Start process of email subscription to updates
 * @param emailAddress email for subscription
 */
export const emailVerificationForSubscribe = (emailAddress: string): Promise<EmailSubVerificationStatus> =>
  apiFetcher.post('/email/subscribe', {}, { address: emailAddress, autoConfirm: true });

/**
 * Confirmation of email subscription to updates
 * @param token confirmation token from email
 */
export const emailConfirmationForSubscribe = (token: string) => apiFetcher.post('/email/confirm', {}, { token });

/**
 * The address the signed-in user is subscribed with, empty when there is none
 */
export const getEmailSubscription = (): Promise<{ user: User; address: string }> => apiFetcher.get('/email');

/**
 * Decline current subscription to updates
 */
export const unsubscribeFromEmailUpdates = () => apiFetcher.delete('/email');

/**
 * The website of a user, empty when they have none or are blocked
 */
export const getUserWebsite = (userId: User['id']): Promise<{ website: string }> =>
  apiFetcher.get('/website', { user: userId });

/**
 * Sets the current user's website; an empty string removes it.
 * The server accepts only http(s) URLs of a public host and returns the normalized value.
 */
export const setMyWebsite = (website: string): Promise<{ website: string }> =>
  apiFetcher.put('/website', {}, { website });

/* GDPR Methods */

export const deleteMe = (): Promise<{ user_id: string; link: string }> => apiFetcher.post('/deleteme');

/* Admin Methods */
// TODO: move these methods to separate chunk as well as all admin interface features
export const approveDeleteMe = (token: string): Promise<void> => adminFetcher.get('/deleteme', { token });

export const pinComment = (id: Comment['id']): Promise<void> =>
  adminFetcher.put(`/pin/${encodeURIComponent(id)}`, { url, pin: 1 });

export const unpinComment = (id: Comment['id']): Promise<void> =>
  adminFetcher.put(`/pin/${encodeURIComponent(id)}`, { url, pin: 0 });

export const setVerifiedStatus = (id: User['id']): Promise<void> =>
  adminFetcher.put(`/verify/${encodeURIComponent(id)}`, { verified: 1 });

export const removeVerifiedStatus = (id: User['id']): Promise<void> =>
  adminFetcher.put(`/verify/${encodeURIComponent(id)}`, { verified: 0 });

export const removeUserWebsite = (id: User['id']): Promise<void> =>
  adminFetcher.delete(`/website/${encodeURIComponent(id)}`);

export const removeComment = (id: Comment['id']): Promise<void> =>
  adminFetcher.delete(`/comment/${encodeURIComponent(id)}`, { url });

export const blockUser = (
  id: User['id'],
  ttl: BlockDuration,
): Promise<{
  block: boolean;
  site_id: string;
  user_id: string;
}> => adminFetcher.put(`/user/${encodeURIComponent(id)}`, { block: 1, ttl: ttl === 'permanently' ? undefined : ttl });

export const unblockUser = (
  id: User['id'],
): Promise<{
  block: boolean;
  site_id: string;
  user_id: string;
}> => adminFetcher.put(`/user/${encodeURIComponent(id)}`, { block: 0 });

export const getBlocked = (): Promise<BlockedUser[] | null> => adminFetcher.get('/blocked');

export const disableComments = (): Promise<void> => adminFetcher.put('/readonly', { url, ro: 1 });

export const enableComments = (): Promise<void> => adminFetcher.put('/readonly', { url, ro: 0 });

export const approveComment = ({
  approved,
  id,
  text,
}: {
  approved: number;
  id: Comment['id'];
  text: string;
}): Promise<{ id: string; approved: boolean }> =>
  adminFetcher.put(`/comment/${encodeURIComponent(id)}/approve`, { url, approved }, { text });
