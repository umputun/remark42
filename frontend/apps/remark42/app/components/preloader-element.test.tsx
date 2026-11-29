import { preloaderElement } from './preloader-element.js';

describe('preloaderElement', () => {
  it.each([undefined, 'extra'])('draws the markup of the preact Preloader, with class %s', (className) => {
    // the snapshot was recorded from the preact Preloader
    expect(preloaderElement(className).outerHTML).toMatchSnapshot();
  });
});
