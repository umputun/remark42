import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import { createIntl } from '../common/intl.ts';

import {
  asApiError,
  backendErrorCode,
  errorMessages,
  extractErrorMessageFromResponse,
  RequestError,
} from './errorUtils.ts';

/**
 * This is what a reader is shown when something fails, so a wrong answer here is the failure they
 * see instead of the real one. It runs against the real catalogue through the real formatter, both
 * of which the dependency-free layer builds for itself.
 */
const intl = createIntl('en', {});

describe('extractErrorMessageFromResponse', () => {
  it('renders a request error from its own code', () => {
    assert.equal(
      extractErrorMessageFromResponse(new RequestError(403), intl),
      "You don't have permission to do this.",
    );
  });

  it('renders the connection failure the fetcher raises when the request never left', () => {
    assert.equal(
      extractErrorMessageFromResponse(new RequestError('fetch-error'), intl),
      'Failed to fetch. Please check your internet connection or try again a bit later',
    );
  });

  // an answer that came with 200 and could not be read is no request error, for one
  it('falls back for anything that is not a request error', () => {
    const fallback = 'Something went wrong. Please try again a bit later.';

    for (const error of [null, undefined, '', 'a text', new SyntaxError('Unexpected token'), { code: 3, error: 'x' }]) {
      assert.equal(extractErrorMessageFromResponse(error, intl), fallback);
    }
  });

  it('renders in the reader locale when the catalogue carries a translation', () => {
    const ru = createIntl('ru', { 'errors.forbidden': 'Доступ запрещён.' });

    assert.equal(extractErrorMessageFromResponse(new RequestError(403), ru), 'Доступ запрещён.');
  });

  // this is the error path, so a throw here would replace whatever went wrong with nothing at all
  // for the reader. no construction site passes such a code today, and nothing but this would
  // catch a fourth one that did
  it('falls back for a code the catalogue does not carry', () => {
    const fallback = 'Something went wrong. Please try again a bit later.';

    assert.equal(extractErrorMessageFromResponse(new RequestError(9999), intl), fallback);
    assert.equal(extractErrorMessageFromResponse(new RequestError('made-up'), intl), fallback);
  });
});

describe('backendErrorCode', () => {
  it('returns every code the backend defines a message for', () => {
    for (const code of [...Array.from({ length: 20 }, (_, i) => i + 1), 22]) {
      assert.equal(backendErrorCode({ code, error: 'x' }), code);
    }
  });

  // code 0 is ErrInternal, sent for many unrelated failures, so it must not replace the message
  // the HTTP status picks
  it('leaves out code 0', () => {
    assert.equal(backendErrorCode({ code: 0, error: 'x' }), undefined);
  });

  // the catalogue has entries keyed by HTTP status too, which are not the backend's codes
  it('does not take an HTTP status or an unknown number for a code', () => {
    for (const code of [401, 403, 409, 429, 500, 21, 9999, -1]) {
      assert.equal(backendErrorCode({ code }), undefined, `${code} was taken for a code`);
    }
  });

  it('returns undefined for anything that is not an error body with a numeric code', () => {
    for (const body of [undefined, null, 'error', 3, [], {}, { code: '3' }, { code: 'fetch-error' }]) {
      assert.equal(backendErrorCode(body), undefined, `${JSON.stringify(body)} gave a code`);
    }
  });
});

describe('asApiError', () => {
  it("returns a body in the shape of the backend's error response", () => {
    const body = { code: 17, details: "can't process token", error: 'token is expired' };

    assert.equal(asApiError(body), body);
    assert.deepEqual(asApiError({ error: 'no code' }), { error: 'no code' });
  });

  it('returns undefined for anything without an error text', () => {
    for (const body of [undefined, null, 'error', 3, [], {}, { code: 3 }, { error: 3 }]) {
      assert.equal(asApiError(body), undefined, `${JSON.stringify(body)} was taken for an error body`);
    }
  });
});

describe('RequestError', () => {
  it('is an Error, so it survives a throw and carries a stack', () => {
    assert.ok(new RequestError(403) instanceof Error);
  });

  it('says in English what its code means, and the general message for a code with none', () => {
    assert.equal(new RequestError(403).message, "You don't have permission to do this.");
    assert.equal(new RequestError(9999).message, 'Something went wrong. Please try again a bit later.');
  });

  it('keeps the HTTP status apart from the code the message is looked up by', () => {
    const err = new RequestError(17, 409);

    assert.equal(err.code, 17);
    assert.equal(err.status, 409);
    assert.equal(new RequestError('fetch-error').status, undefined);
  });
});

/**
 * A code with no entry shows the message of 0, so losing 0 turns an error into a crash, and losing
 * fetch-error or popup-blocked leaves the reader without the advice only that message gives.
 */
describe('errorMessages', () => {
  it('carries the keys the code names itself', () => {
    for (const key of [0, 401, 'fetch-error', 'popup-blocked'] as const) {
      assert.ok(errorMessages[key], `errorMessages[${String(key)}] is missing`);
    }
  });

  it('gives every entry an id and a message', () => {
    for (const [key, descriptor] of Object.entries(errorMessages)) {
      assert.ok(descriptor.id, `${key} has no id`);
      assert.ok(descriptor.defaultMessage, `${key} has no defaultMessage`);
    }
  });

  // a duplicated id makes two errors render as one message, and nothing else reports it: extraction
  // succeeds, translation succeeds, and the wrong text simply appears
  it('gives every entry an id of its own', () => {
    const ids = Object.values(errorMessages).map((d) => d.id);

    assert.equal(new Set(ids).size, ids.length);
  });

  it('renders every entry through the formatter without falling back to its id', () => {
    for (const [key, descriptor] of Object.entries(errorMessages)) {
      const rendered = intl.formatMessage(descriptor);

      assert.notEqual(rendered, descriptor.id, `${key} rendered as its own id`);
      assert.ok(rendered.length > 0, `${key} rendered empty`);
    }
  });
});
