import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import { isSubscribedMessage, messages, repliesMessage } from './subscription-line.ts';

const channels = (part: Partial<Parameters<typeof repliesMessage>[0]>) =>
  repliesMessage({ email: false, telegram: false, emailOn: false, telegramOn: false, ...part });

/** the tags of a message, which are the controls the line draws into it */
const tags = (key: keyof typeof messages) =>
  Array.from((messages[key].defaultMessage ?? '').matchAll(/<(\w+)>/g), (m) => m[1]).sort();

describe('repliesMessage', () => {
  it('offers the channels the site has to a reader without a subscription', () => {
    assert.equal(channels({ email: true }), 'offerEmail');
    assert.equal(channels({ telegram: true }), 'offerTelegram');
    assert.equal(channels({ email: true, telegram: true }), 'offerBoth');
  });

  it('has no sentence when the site offers neither channel', () => {
    assert.equal(channels({}), null);
    // a subscription the site no longer offers here does not bring the line back
    assert.equal(channels({ emailOn: true, telegramOn: true }), null);
  });

  it('says the state of a subscribed reader', () => {
    assert.equal(channels({ email: true, emailOn: true }), 'onByEmail');
    assert.equal(channels({ telegram: true, telegramOn: true }), 'onByTelegram');
    assert.equal(channels({ email: true, telegram: true, emailOn: true, telegramOn: true }), 'onByBoth');
  });

  it('keeps the other channel within reach of a reader subscribed by one', () => {
    assert.equal(channels({ email: true, telegram: true, emailOn: true }), 'onByEmailOfferTelegram');
    assert.equal(channels({ email: true, telegram: true, telegramOn: true }), 'onByTelegramOfferEmail');
  });

  it('leaves out a subscription by a channel the site does not offer here', () => {
    assert.equal(channels({ telegram: true, emailOn: true }), 'offerTelegram');
    assert.equal(channels({ email: true, telegramOn: true }), 'offerEmail');
  });

  it('marks only the sentences about a subscription as one', () => {
    assert.equal(isSubscribedMessage('onByEmail'), true);
    assert.equal(isSubscribedMessage('onByTelegramOfferEmail'), true);
    assert.equal(isSubscribedMessage('offerBoth'), false);
  });

  // every control the channels call for has its tag in the sentence, and no other: the line draws
  // a control only where a tag is
  it('tags exactly the controls of the channels each sentence names', () => {
    const expected: Record<keyof typeof messages, string[]> = {
      offerEmail: ['email'],
      offerTelegram: ['telegram'],
      offerBoth: ['email', 'telegram'],
      onByEmail: ['email'],
      onByTelegram: ['telegram'],
      onByBoth: ['email', 'telegram'],
      onByEmailOfferTelegram: ['email', 'telegram'],
      onByTelegramOfferEmail: ['email', 'telegram'],
      feed: ['rss'],
    };
    for (const key of Object.keys(messages) as (keyof typeof messages)[]) {
      assert.deepEqual(tags(key), expected[key], key);
    }
  });
});
