import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, it } from 'node:test';

import { createIntl } from '../../common/intl-message.ts';
import { errorMessages, RequestError } from '../../utils/errorUtils.ts';

import { signInErrorText } from './sign-in-error.ts';

/**
 * The sign-in form explains a failure in the reader's language, from the shipped Russian
 * catalogue through the real formatter. A request error carries the catalogue's English text,
 * which is what the form used to show in every language.
 */
const catalogue: Record<string, string> = JSON.parse(
  readFileSync(
    join(import.meta.dirname, '..', '..', '..', '..', '..', '..', 'backend', 'app', 'webassets', 'assets', 'ru.json'),
    'utf8'
  )
);
const intl = createIntl('ru', catalogue);

describe('signInErrorText', () => {
  it("renders a refused request from its status, in the reader's language", () => {
    // as the fetcher rejects on a 429 from the sign-in endpoints
    const error = new RequestError(errorMessages[429].defaultMessage as string, 429, 429, { code: 0, error: 'x' });

    assert.equal(signInErrorText(error, intl), catalogue['errors.to-many-request']);
  });

  it('renders the codes the OAuth sign-in rejects with', () => {
    assert.equal(
      signInErrorText(new RequestError('The sign-in window was blocked', 'popup-blocked'), intl),
      catalogue['errors.popup-blocked']
    );
    assert.equal(
      signInErrorText(new RequestError('Failed to fetch', 'fetch-error'), intl),
      catalogue['errors.failed-fetch']
    );
  });

  it("renders the form's own token messages", () => {
    assert.equal(signInErrorText('expiredToken', intl), catalogue['token.expired']);
    assert.equal(signInErrorText('invalidToken', intl), catalogue['token.invalid']);
  });

  it('shows the text of an error body the catalogue has no code for as the server wrote it', () => {
    assert.equal(signInErrorText({ code: 0, error: 'invalid email address' }, intl), 'invalid email address');
  });

  it('renders anything else as the general message', () => {
    assert.equal(signInErrorText(new TypeError('Load failed'), intl), catalogue['errors.0']);
    assert.equal(signInErrorText(undefined, intl), catalogue['errors.0']);
  });
});
