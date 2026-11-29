import { getSignedInUser, getUser } from '../../common/api.ts';
import type { IntlShape } from '../../common/intl.ts';
import type { Theme } from '../../common/types.ts';
import { signin } from '../../state/user.ts';

import {
  anonymousSignin,
  emailSignin,
  getTelegramSigninParams,
  oauthSignin,
  verifyEmailSignin,
  verifyTelegramSignin,
} from './auth.api.ts';
import type { SignInApi, SignInDeps } from './sign-in.js';

const api: SignInApi = {
  anonymousSignin,
  emailSignin,
  verifyEmailSignin,
  oauthSignin,
  getTelegramSigninParams,
  verifyTelegramSignin,
  getSignedInUser,
  getUser,
};

/** What the plain sign-in form needs, for the locale and the theme. */
export function signInDeps(intl: IntlShape, theme: Theme): SignInDeps {
  return { intl, theme, signin, api };
}
