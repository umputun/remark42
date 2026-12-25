import { afterEach, beforeEach, describe, it } from 'node:test';
import assert from 'node:assert/strict';

import '../tests/browser-globals.ts';
import { watchClicksOutside } from './click-outside.ts';

const page = {};
let capture: EventTarget;
let bubble: EventTarget;
let inside = false;
let outside = 0;
let stop: () => void;

const root = { contains: () => inside } as unknown as HTMLElement;

/** a click on its way through the document: down to the content, whose handler runs, and back up */
function click(handler?: () => void) {
  capture.dispatchEvent(new Event('click'));
  handler?.();
  bubble.dispatchEvent(new Event('click'));
}

function message(source: unknown, data: unknown) {
  window.dispatchEvent(Object.assign(new Event('message'), { source, data }));
}

beforeEach(() => {
  capture = new EventTarget();
  bubble = new EventTarget();
  const phase = (options?: { capture?: boolean }) => options?.capture ? capture : bubble;
  Object.assign(globalThis, {
    document: {
      addEventListener: (type: string, listener: EventListener, options?: { capture?: boolean }) =>
        phase(options).addEventListener(type, listener),
      removeEventListener: (type: string, listener: EventListener, options?: { capture?: boolean }) =>
        phase(options).removeEventListener(type, listener),
    },
  });
  const events = new EventTarget();
  Object.assign(window, {
    parent: page,
    addEventListener: events.addEventListener.bind(events),
    removeEventListener: events.removeEventListener.bind(events),
    dispatchEvent: events.dispatchEvent.bind(events),
  });
  inside = false;
  outside = 0;
  stop = watchClicksOutside(root, () => outside++);
});
afterEach(() => stop());

describe('watchClicksOutside', () => {
  it('reports a click elsewhere in the widget and none in the panel', () => {
    inside = true;
    click();
    assert.equal(outside, 0);
    inside = false;
    click();
    assert.equal(outside, 1);
  });

  it('takes a click in the panel as one even when its handler takes the clicked node away', () => {
    inside = true;
    click(() => (inside = false));
    assert.equal(outside, 0);
  });

  it('reports a click the page tells of, and nothing else the page posts', () => {
    message(page, { theme: 'dark' });
    message(page, { hash: '#remark42__comment-1' });
    message(page, 'clickOutside');
    assert.equal(outside, 0);
    message(page, { clickOutside: true });
    assert.equal(outside, 1);
  });

  it('takes no word of a click from another window', () => {
    message({}, { clickOutside: true });
    assert.equal(outside, 0);
  });

  it('is silent once stopped', () => {
    stop();
    click();
    message(page, { clickOutside: true });
    assert.equal(outside, 0);
  });
});
