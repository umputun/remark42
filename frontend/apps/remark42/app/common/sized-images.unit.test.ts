import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import { sizeImages } from './sized-images.js';

// a stand-in for an image the comment html holds: its attributes and the custom properties set on it
function image(attributes: Record<string, string>) {
  const properties = new Map<string, string>();
  return {
    properties,
    getAttribute: (name: string) => attributes[name] ?? null,
    style: { setProperty: (name: string, value: string) => properties.set(name, value) },
  };
}

function root(images: ReturnType<typeof image>[]) {
  return {
    querySelectorAll(selector: string) {
      assert.equal(selector, 'img.sized', 'only the images the server sized');
      return images;
    },
  } as unknown as ParentNode;
}

describe('sizeImages', () => {
  it('copies the width and height of a sized image into the properties the stylesheet reads', () => {
    const tall = image({ width: '200', height: '900' });
    sizeImages(root([tall]));
    assert.deepEqual(Object.fromEntries(tall.properties), { '--width': '200', '--height': '900' });
  });

  // anything else would end up in the width the stylesheet works out, or divide by zero there
  it('leaves an image whose width or height is not a whole positive number', () => {
    const unusable: Record<string, string>[] = [
      { width: '200' },
      { height: '900' },
      { width: '200px', height: '900' },
      { width: '200', height: '9e2' },
      { width: '0', height: '900' },
      { width: '200', height: '0' },
      { width: '', height: '' },
      { width: '00', height: '900' },
    ];
    for (const attributes of unusable) {
      const img = image(attributes);
      sizeImages(root([img]));
      assert.equal(img.properties.size, 0, JSON.stringify(attributes));
    }
  });
});
