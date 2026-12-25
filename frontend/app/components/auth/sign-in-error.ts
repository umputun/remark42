import type { IntlShape } from '../../common/intl.ts';
import { extractErrorMessageFromResponse, RequestError } from '../../utils/errorUtils.ts';
import { messages } from './auth.messages.ts';

/**
 * The text the sign-in form shows for why the last attempt failed. `reason` is the name of one of
 * the form's own token messages, or whatever the attempt threw.
 *
 * A refusal the catalogue has no message for, which is how the auth endpoints explain most of them,
 * is shown as the server wrote it. Anything else is rendered as the rest of the widget renders a
 * failed request: from its code, in the reader's language.
 */
export function signInErrorText(reason: unknown, intl: IntlShape): string {
  if (reason === 'expiredToken' || reason === 'invalidToken') {
    return intl.formatMessage(messages[reason]);
  }

  if (reason instanceof RequestError && reason.code === 0 && reason.body) {
    return reason.body.error;
  }

  return extractErrorMessageFromResponse(reason, intl);
}
