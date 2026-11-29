import { placeChildren } from './dom.js';

function row(name: string) {
  const button = document.createElement('button');
  button.textContent = name;
  return button;
}

const names = (parent: Element) => Array.from(parent.childNodes, (node) => node.textContent).join('');

function detached(parent: Element, change: () => void): Node[] {
  const observer = new MutationObserver(() => {});
  observer.observe(parent, { childList: true });
  change();
  const records = observer.takeRecords();
  observer.disconnect();
  return records.flatMap((r) => Array.from(r.removedNodes));
}

describe('placeChildren', () => {
  it('leaves exactly the given children, in order', () => {
    const parent = document.createElement('div');
    const [a, b, c, d] = ['a', 'b', 'c', 'd'].map(row);
    parent.append(a, b, c);

    placeChildren(parent, [c, d, a]);

    expect(names(parent)).toBe('cda');
    expect(b.parentNode).toBeNull();
  });

  // the fewest moves took the child holding a selection out of the page, which collapses the selection
  it('moves the children round one that holds a selection when they go ahead of it', () => {
    const parent = document.createElement('div');
    document.body.append(parent);
    const [a, b, c] = ['a', 'b', 'c'].map(row);
    parent.append(a, b, c);
    document.getSelection()!.selectAllChildren(a);

    const taken = detached(parent, () => placeChildren(parent, [b, c, a]));

    expect(names(parent)).toBe('bca');
    expect(taken).not.toContain(a);
    expect(document.getSelection()!.toString()).toBe('a');
    parent.remove();
  });

  it.each([
    ['swapping two children', 'ab', 'ba', 'b'],
    ['bringing the focused child to the front', 'abc', 'cab', 'c'],
    ['moving the focused child to the end', 'abc', 'bca', 'a'],
  ])('%s keeps the focused child in place and focused', (_, from, to, focused) => {
    const parent = document.createElement('div');
    document.body.append(parent);
    const rows = Object.fromEntries(from.split('').map((name) => [name, row(name)]));
    parent.append(...Object.values(rows));
    rows[focused].focus();

    const taken = detached(parent, () =>
      placeChildren(
        parent,
        to.split('').map((name) => rows[name])
      )
    );

    expect(names(parent)).toBe(to);
    expect(taken).not.toContain(rows[focused]);
    expect(document.activeElement).toBe(rows[focused]);
    parent.remove();
  });
});
