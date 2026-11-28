import { selectElement } from './select-element.js';

const items = [
  { label: 'Block', value: undefined },
  { label: 'For a day', value: '1440m' },
  { label: 'For a week', value: 10080 },
];

describe('selectElement', () => {
  it.each([
    ['small, with a title', { size: 'sm', title: 'Blocked for' }],
    ['medium, the default size', {}],
  ] as const)('draws the markup of the preact Select: %s', (_, change) => {
    // the snapshot was recorded from the preact Select
    expect(selectElement({ items, ...change }).root.outerHTML).toMatchSnapshot();
  });

  it('marks itself focused while the select has focus, as the preact Select does', () => {
    const now = selectElement({ items, size: 'sm' }).root;
    document.body.append(now);
    now.querySelector('select')!.focus();
    const focused = now.className;
    expect(focused).toBe('select root sm rootFocused select_focused select_sm');

    now.querySelector('select')!.blur();
    // the classes of the preact Select focused and blurred, as recorded from it
    expect([focused, now.className]).toMatchSnapshot();
    now.remove();
  });

  it('selects the first item without writing a selected attribute', () => {
    const select = selectElement({ items }).root.querySelector('select')!;

    expect(select.selectedIndex).toBe(0);
    expect(select.querySelector('[selected]')).toBeNull();
  });

  it('keeps the pick across an update with the same items, and starts over with new ones', () => {
    const element = selectElement({ items });
    const select = element.root.querySelector('select')!;
    select.value = '10080';

    element.update({ items: items.map((item) => ({ ...item })) });
    expect(select.value).toBe('10080');

    element.update({ items: [{ label: 'None', value: 'none' }, ...items] });
    expect(select.value).toBe('none');
    expect(element.root.firstChild!.textContent).toBe('None');
  });
});

describe('the select', () => {
  const choices = [
    { label: 'None', value: 'none' },
    { label: 'Oldest', value: 'oldest' },
    { label: 'Newest', value: 'newest' },
  ];

  it('has static class names', () => {
    const { root } = selectElement({ items: choices, selected: choices[0] });

    expect(root.querySelector('select')!.classList).toContain('select-element');
    expect(root.getAttribute('data-testid')).toBe('select-root');
    expect(root.classList).toContain('select');
    expect(root.querySelector('[data-testid="select-arrow"]')!.classList).toContain('select-arrow');
  });

  it('selects the item given', () => {
    const { root } = selectElement({ items: choices, selected: choices[1] });

    expect(root.querySelectorAll('option')[1].selected).toBe(true);
  });

  it('is highlighted while it has focus', () => {
    const { root } = selectElement({ items: choices, selected: choices[0] });
    document.body.append(root);

    root.querySelector('select')!.focus();

    expect(root.classList).toContain('select_focused');
    expect(root.classList).toContain('rootFocused');
    root.remove();
  });
});
