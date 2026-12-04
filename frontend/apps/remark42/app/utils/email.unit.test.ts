import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

// first, so the modules after it find a browser to read as they load
import '../tests/browser-globals.ts';
import { getDeleteInformationMessage } from './email.ts';

describe('getDeleteInformationMessage', () => {
  it('breaks every line of the body with CRLF, as a mailto link has to', () => {
    const { message } = getDeleteInformationMessage('user_1', 'remark', 'https://example.com/deleteme?token=x');

    // RFC 2368: a line break in the body of a mailto link is %0D%0A, and a bare %0A is not one
    assert.doesNotMatch(message, /(?<!%0D)%0A/);
    const body = decodeURIComponent(message);
    assert.equal(body.split('\r\n').length, 10);
    assert.ok(body.includes('user: user_1\r\nlink: https://example.com/deleteme?token=x\r\n'));
  });
});
