import { buttonElement } from 'components/auth/components/button-element.js';

import { arrowIcon } from './arrow-icon.js';

// each snapshot was recorded from the preact component, so the plain leaf draws what it drew
describe('the plain leaves draw the markup of the preact ones', () => {
  it.each([
    ['the arrow at its default size', undefined, {}],
    ['the arrow with a size and attributes', 10, { 'data-testid': 'arrow', class: 'down' }],
  ] as const)('%s', (_, size, attributes) => {
    expect(arrowIcon(size, attributes).outerHTML).toMatchSnapshot();
    expect(arrowIcon(size, attributes).namespaceURI).toBe('http://www.w3.org/2000/svg');
  });

  it('leaves out an attribute with no value, as preact does', () => {
    // a class the CSS module does not define is undefined in the real build
    expect(arrowIcon(14, { class: undefined }).outerHTML).toMatchSnapshot();
    expect(arrowIcon(14, { class: undefined }).hasAttribute('class')).toBe(false);
  });

  it.each([
    ['a small link button', { kind: 'link', size: 'sm' }],
    ['a plain button with a class', { className: 'extra' }],
    ['a hollow extra-small button', { kind: 'hollow', size: 'xs' }],
  ] as const)('%s', (_, look) => {
    const button = buttonElement(look);
    button.textContent = 'Go';

    expect(button.outerHTML).toMatchSnapshot();
  });
});

describe('the arrow', () => {
  it('is drawn at its default size', () => {
    const arrow = arrowIcon(undefined, { title: 'icon' });

    expect(arrow.getAttribute('width')).toBe('14');
    expect(arrow.getAttribute('height')).toBe('14');
    expect(arrow.getAttribute('title')).toBe('icon');
  });

  it('is drawn at the size given', () => {
    const arrow = arrowIcon(16, { title: 'icon' });

    expect(arrow.getAttribute('width')).toBe('16');
    expect(arrow.getAttribute('height')).toBe('16');
  });
});
