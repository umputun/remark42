import assert from 'node:assert/strict';
import { beforeEach, describe, it } from 'node:test';

import '../tests/browser-globals.ts';
import { onPageMessage, postMessageToIframe, postMessageToParent, updateIframeHeight } from './post-message.ts';

/** what each window received, by its name */
const posted: unknown[] = [];
const windowNamed = (name: string) => ({
  postMessage: (data: unknown, origin: string) => void posted.push([name, data, origin]),
});

beforeEach(() => {
  posted.length = 0;
  Object.assign(window, { parent: windowNamed('page'), scrollY: 0 });
  Object.assign(globalThis, { document: { body: { offsetHeight: 500 } } });
});

describe('postMessageToParent', () => {
  it('posts to the page, whatever its origin', () => {
    assert.equal(postMessageToParent({ inited: true }), true);
    assert.deepEqual(posted, [['page', { inited: true }, '*']]);
  });

  it('posts nothing from a document opened on its own, which is its own parent', () => {
    Object.assign(window, { parent: window, ...windowNamed('itself') });
    assert.equal(postMessageToParent({ inited: true }), false);
    assert.deepEqual(posted, []);
  });
});

describe('postMessageToIframe', () => {
  it('posts to the frame, whatever its origin', () => {
    const frame = { contentWindow: windowNamed('frame') } as unknown as HTMLIFrameElement;
    assert.equal(postMessageToIframe(frame, { theme: 'dark' }), true);
    assert.deepEqual(posted, [['frame', { theme: 'dark' }, '*']]);
  });

  it('posts nothing to a frame that is off the page, which has no window', () => {
    assert.equal(postMessageToIframe({ contentWindow: null } as HTMLIFrameElement, { theme: 'dark' }), false);
    assert.deepEqual(posted, []);
  });
});

describe('updateIframeHeight', () => {
  const dropdown = (top: number, scrollHeight: number) =>
    ({ getBoundingClientRect: () => ({ top }), scrollHeight }) as unknown as HTMLElement;

  it('reports the height of the document', () => {
    updateIframeHeight();
    assert.deepEqual(posted, [['page', { height: 500 }, '*']]);
  });

  it('makes room for a dropdown that reaches below the document, its shadow included', () => {
    Object.assign(window, { scrollY: 100 });
    updateIframeHeight(dropdown(300, 200));
    assert.deepEqual(posted, [['page', { height: 620 }, '*']]);
  });

  it('keeps the height of the document for a dropdown that ends within it', () => {
    updateIframeHeight(dropdown(100, 200));
    assert.deepEqual(posted, [['page', { height: 500 }, '*']]);
  });
});

describe('onPageMessage', () => {
  const page = {};

  /** delivers a message to the widget document, as the browser does for a postMessage from `source` */
  function deliver(source: unknown, data: unknown) {
    window.dispatchEvent(Object.assign(new Event('message'), { source, data }));
  }

  beforeEach(() => {
    Object.assign(globalThis, { window: Object.assign(new EventTarget(), { parent: page }) });
  });

  it('hands over what the page sends', () => {
    const received: unknown[] = [];
    onPageMessage((message) => received.push(message));

    deliver(page, { theme: 'dark' });
    deliver(page, { signout: true });

    assert.deepEqual(received, [{ theme: 'dark' }, { signout: true }]);
  });

  // another frame of the page, a browser extension posting into this document, and a sender that was
  // gone before the delivery
  it('ignores every other sender', () => {
    const received: unknown[] = [];
    onPageMessage((message) => received.push(message));

    for (const source of [{}, window, null]) {
      deliver(source, { signout: true });
    }

    assert.deepEqual(received, []);
  });

  it('takes a message of the document itself, when nothing embeds it', () => {
    Object.assign(window, { parent: window });
    const received: unknown[] = [];
    onPageMessage((message) => received.push(message));

    deliver(window, { theme: 'dark' });

    assert.deepEqual(received, [{ theme: 'dark' }]);
  });

  it('hands over an empty message for data that is no object', () => {
    const received: unknown[] = [];
    onPageMessage((message) => received.push(message));

    for (const data of ['signout', null, ['signout'], 1]) {
      deliver(page, data);
    }

    assert.deepEqual(received, [{}, {}, {}, {}]);
  });

  it('hears nothing once it is stopped, and leaves the others listening', () => {
    const first: unknown[] = [];
    const second: unknown[] = [];
    const stop = onPageMessage((message) => first.push(message));
    onPageMessage((message) => second.push(message));

    stop();
    deliver(page, { clickOutside: true });

    assert.deepEqual(first, []);
    assert.deepEqual(second, [{ clickOutside: true }]);
  });
});
