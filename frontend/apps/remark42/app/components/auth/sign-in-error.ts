import type { IntlShape } from '../../common/intl-message.ts';
import { asApiError, extractErrorMessageFromResponse } from '../../utils/errorUtils.ts';
import { messages } from './auth.messages.ts';

/**
 * The text the sign-in form shows for why the last attempt failed. `reason` is the name of one of
 * the form's own token messages, or whatever the attempt threw.
 *
 * An error body with no code the catalogue knows, which is how the auth endpoints explain most
 * refusals, is shown as the server wrote it. Anything else is rendered as the rest of the widget
 * renders a failed request: from its code, in the reader's language. The text a `RequestError`
 * carries is the catalogue's English default, so it is never shown as it is.
 */
export function signInErrorText(reason: unknown, intl: IntlShape): string {
  if (reason === 'expiredToken' || reason === 'invalidToken') {
    return intl.formatMessage(messages[reason]);
  }

  const body = reason instanceof Error ? undefined : asApiError(reason);

  if (body) {
    return body.error;
  }

  return extractErrorMessageFromResponse(reason, intl);
}
