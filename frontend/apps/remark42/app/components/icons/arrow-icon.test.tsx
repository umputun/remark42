import { arrowIcon } from './arrow-icon.js';

describe('the arrow', () => {
  it('is drawn at its default size', () => {
    const arrow = arrowIcon(undefined, { title: 'icon' });

    expect(arrow.getAttribute('width')).toBe('14');
    expect(arrow.getAttribute('height')).toBe('14');
    expect(arrow.getAttribute('title')).toBe('icon');
  });

  it('is an SVG element', () => {
    expect(arrowIcon().namespaceURI).toBe('http://www.w3.org/2000/svg');
  });

  it('leaves out an attribute with no value', () => {
    // a class the CSS module does not define is undefined in the real build
    expect(arrowIcon(14, { class: undefined }).hasAttribute('class')).toBe(false);
  });

  it('is drawn at the size given', () => {
    const arrow = arrowIcon(16, { title: 'icon' });

    expect(arrow.getAttribute('width')).toBe('16');
    expect(arrow.getAttribute('height')).toBe('16');
  });
});
