import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import type { User } from '../../common/types.ts';
import { declinedSites, offersSubscription, withDeclined } from './offer-rules.ts';

const reader = (patch: Partial<User> = {}) => ({ id: 'github_1', name: 'reader', ...patch }) as User;

const offers = (patch: Partial<Parameters<typeof offersSubscription>[0]> = {}) =>
  offersSubscription({ user: reader(), email: true, telegram: false, enabled: true, declined: false, ...patch });

describe('offersSubscription', () => {
  it('offers a registered reader with no subscription a channel the page has', () => {
    assert.equal(offers(), true);
    assert.equal(offers({ email: false, telegram: true }), true);
  });

  it('offers nothing on a page with neither channel', () => {
    assert.equal(offers({ email: false, telegram: false }), false);
  });

  // an anonymous reader cannot subscribe, and nobody signed in posts nothing
  it('offers nothing to an anonymous reader or to nobody', () => {
    assert.equal(offers({ user: reader({ id: 'anonymous_1' }) }), false);
    assert.equal(offers({ user: null }), false);
  });

  it('offers nothing to a reader subscribed by either channel', () => {
    assert.equal(offers({ user: reader({ email_subscription: true }) }), false);
    assert.equal(offers({ user: reader({ telegram_subscription: true }), telegram: true }), false);
    // a subscription by Telegram counts on a page that offers only email
    assert.equal(offers({ user: reader({ telegram_subscription: true }) }), false);
  });

  it('offers nothing where the page turned it off or the reader declined it', () => {
    assert.equal(offers({ enabled: false }), false);
    assert.equal(offers({ declined: true }), false);
  });
});

describe('the sites where the offer was declined', () => {
  it('reads a stored list, and anything else as none', () => {
    assert.deepEqual(declinedSites(['remark', 'blog']), ['remark', 'blog']);
    assert.deepEqual(declinedSites(null), []);
    assert.deepEqual(declinedSites('remark'), []);
    assert.deepEqual(declinedSites(['remark', 7, null]), ['remark']);
  });

  it('adds a site once, keeping the others', () => {
    assert.deepEqual(withDeclined(['blog'], 'remark'), ['blog', 'remark']);
    assert.deepEqual(withDeclined(['remark'], 'remark'), ['remark']);
    assert.deepEqual(withDeclined(undefined, 'remark'), ['remark']);
  });
});
