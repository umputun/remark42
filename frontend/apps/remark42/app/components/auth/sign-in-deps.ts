import type { StoreDispatch } from 'store';
import type { IntlShape } from 'common/intl';
import * as commonApi from 'common/api';
import type { Theme, User } from 'common/types';
import { signin } from 'store/user/actions';

import * as authApi from './auth.api';
import type { SignInApi, SignInDeps } from './sign-in.js';

// each call goes through the module at the moment it is made, so a call replaced after the form
// mounted is the one it makes
const api: SignInApi = {
  anonymousSignin: (username) => authApi.anonymousSignin(username),
  emailSignin: (email, username) => authApi.emailSignin(email, username),
  verifyEmailSignin: (token) => authApi.verifyEmailSignin(token),
  oauthSignin: (url) => authApi.oauthSignin(url),
  getTelegramSigninParams: () => authApi.getTelegramSigninParams(),
  verifyTelegramSignin: (token) => authApi.verifyTelegramSignin(token),
  getSignedInUser: () => commonApi.getSignedInUser(),
  getUser: () => commonApi.getUser(),
};

/** What the plain sign-in form needs, from the locale, the theme and the store's dispatch. */
export function signInDeps(intl: IntlShape, theme: Theme, dispatch: StoreDispatch): SignInDeps {
  return { intl, theme, signin: (user: User) => dispatch(signin(user)), api };
}
