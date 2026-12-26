import assert from 'node:assert/strict';
import { beforeEach, describe, it } from 'node:test';

import '../tests/browser-globals.ts';
import { postMessageToIframe, postMessageToParent, updateIframeHeight } from './post-message.ts';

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
