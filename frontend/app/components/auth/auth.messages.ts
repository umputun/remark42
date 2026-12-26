import { defineMessages } from '../../common/intl.ts';

export const messages = defineMessages<string>({
  signin: {
    id: 'auth.signin',
    defaultMessage: 'Sign in',
  },
  or: {
    id: 'auth.or',
    defaultMessage: 'or',
  },
  // the names of the two forms: a tab each, or the heading of the only one
  nameOnly: {
    id: 'auth.name-only',
    defaultMessage: 'Name only',
  },
  // the email subscription's own word
  email: {
    id: 'subscribeByEmail.email',
    defaultMessage: 'Email',
  },
  username: {
    id: 'auth.username',
    defaultMessage: 'Name',
  },
  usernameRestriction: {
    id: 'auth.symbols-restriction',
    defaultMessage:
      'Name must be 3 to 64 characters long and may only contain letters, numbers, underscores, dots, hyphens and spaces',
  },
  emailUsernameRestriction: {
    id: 'auth.email-symbols-restriction',
    defaultMessage:
      'Name must be 3 to 64 characters long and may only contain letters, numbers, underscores, hyphens and spaces',
  },
  emailAddress: {
    id: 'auth.email-address',
    defaultMessage: 'Email address',
  },
  token: {
    id: 'token.pasteOrLink',
    defaultMessage: 'Paste the token from the email, or click the link in it',
  },
  expiredToken: {
    id: 'token.expired',
    defaultMessage: 'Token is expired',
  },
  invalidToken: {
    id: 'token.invalid',
    defaultMessage: 'Token is invalid',
  },
  oauthSource: {
    id: 'auth.oauth-source',
    defaultMessage: 'Sign in with a social network',
  },
  oauthTitle: {
    id: 'auth.oauth-button',
    defaultMessage: 'Sign in with {provider}',
  },
  back: {
    id: 'auth.back',
    defaultMessage: 'Back',
  },
  // the email subscription's own word for its close button, which says what this one does too
  close: {
    id: 'subscribeByEmail.close',
    defaultMessage: 'Close',
  },
  loading: {
    id: 'auth.loading',
    defaultMessage: 'Loading...',
  },
  staySignedIn: {
    id: 'auth.stay-signed-in',
    defaultMessage: 'Stay signed in on this device',
  },
  submit: {
    id: 'auth.submit',
    defaultMessage: 'Confirm',
  },
  openProfile: {
    id: 'auth.open-profile',
    defaultMessage: 'Open your profile',
  },
  signout: {
    id: 'auth.signout',
    defaultMessage: 'Sign out',
  },
  noProviders: {
    id: 'auth.no-providers',
    defaultMessage: 'No sign-in method available. Perhaps the site owner forgot to enable it?',
  },
});
