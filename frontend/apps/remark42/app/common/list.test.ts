import { keyedList } from './list.js';

type Item = { id: string; label: string };

function list() {
  const parent = document.createElement('ul');
  const created: string[] = [];
  const rows = keyedList<Item>(
    parent,
    (item) => item.id,
    (item) => {
      created.push(item.id);
      const li = document.createElement('li');
      li.tabIndex = 0;
      li.textContent = item.label;
      return li;
    },
    (node, item) => {
      node.textContent = item.label;
    }
  );
  const set = (ids: string, label = '') => rows.update(ids.split('').map((id) => ({ id, label: id + label })));
  const texts = () =>
    Array.from(parent.children)
      .map((li) => li.textContent)
      .join(' ');
  return { parent, rows, created, set, texts };
}

function detached(parent: Element, change: () => void): Node[] {
  const observer = new MutationObserver(() => {});
  observer.observe(parent, { childList: true });
  change();
  const records = observer.takeRecords();
  observer.disconnect();
  return records.flatMap((r) => Array.from(r.removedNodes));
}

const moves = (parent: Element, change: () => void) => detached(parent, change).length;

describe('keyedList', () => {
  it('builds a node per item, in order', () => {
    const { set, texts, created } = list();
    set('abc');

    expect(texts()).toBe('a b c');
    expect(created).toEqual(['a', 'b', 'c']);
  });

  it('keeps the node of every key that stays, and brings it up to date', () => {
    const { parent, rows, set, texts, created } = list();
    set('abc');
    const before = ['a', 'b', 'c'].map((key) => rows.node(key));

    set('abc', '!');

    expect(texts()).toBe('a! b! c!');
    ['a', 'b', 'c'].forEach((key, i) => expect(rows.node(key)).toBe(before[i]));
    Array.from(parent.children).forEach((node, i) => expect(node).toBe(before[i]));
    expect(created).toHaveLength(3);
  });

  it.each([
    ['removing one', 'abcd', 'abd', 0],
    ['inserting one', 'abd', 'abcd', 0],
    ['moving the last to the front', 'abcd', 'dabc', 1],
    ['moving the first to the end', 'abcd', 'bcda', 1],
    ['swapping two neighbours', 'abcd', 'acbd', 1],
    ['reversing', 'abcd', 'dcba', 3],
    ['removing, inserting and moving at once', 'abcde', 'eaxbd', 1],
  ])('%s leaves the order right and moves the fewest nodes', (_, from, to, moved) => {
    const { parent, rows, set, texts } = list();
    set(from);
    const kept = to.split('').filter((key) => from.includes(key));
    const nodes = kept.map((key) => rows.node(key));

    const removed = moves(parent, () => set(to));

    expect(texts()).toBe(to.split('').join(' '));
    kept.forEach((key, i) => expect(rows.node(key)).toBe(nodes[i]));
    expect(removed - (from.length - kept.length)).toBe(moved);
  });

  it('keeps the focus on a row that stays while others move round it', () => {
    const { parent, rows, set } = list();
    document.body.append(parent);
    set('abcd');
    (rows.node('b') as HTMLElement).focus();

    set('cbda');

    expect(document.activeElement).toBe(rows.node('b'));
    parent.remove();
  });

  it.each([
    ['swapping two rows', 'ba', 'ab', 'a'],
    ['moving the focused row from the front to the end', 'abcd', 'bcda', 'a'],
    ['reversing round the focused row', 'abcd', 'dcba', 'b'],
  ])('%s keeps the focused row in place and focused', (_, from, to, focused) => {
    const { parent, rows, set, texts } = list();
    document.body.append(parent);
    set(from);
    const row = rows.node(focused) as HTMLElement;
    row.focus();

    const taken = detached(parent, () => set(to));

    expect(texts()).toBe(to.split('').join(' '));
    expect(taken).not.toContain(row);
    expect(document.activeElement).toBe(row);
    parent.remove();
  });

  // a node may be put on the page as it is made, so it can be drawn there before the list places it
  it('moves none of the rows that stay when new rows put on the page at once land before them', () => {
    const parent = document.createElement('ul');
    document.body.append(parent);
    const rows = keyedList<Item>(
      parent,
      (item) => item.id,
      (item) => {
        const li = parent.appendChild(document.createElement('li'));
        li.tabIndex = 0;
        li.textContent = item.id;
        return li;
      }
    );
    const set = (ids: string) => rows.update(ids.split('').map((id) => ({ id, label: id })));
    set('a');
    const kept = rows.node('a') as HTMLElement;
    kept.focus();

    set('xya');

    expect(Array.from(parent.children, (li) => li.textContent).join('')).toBe('xya');
    expect(rows.node('a')).toBe(kept);
    expect(document.activeElement).toBe(kept);
    parent.remove();
  });

  it('empties the parent when the items run out', () => {
    const { parent, set } = list();
    set('abc');
    set('');

    expect(parent.childNodes).toHaveLength(0);
  });

  it('refuses a key that appears twice', () => {
    const { set } = list();

    expect(() => set('aba')).toThrow('the key a appears twice');
  });
});
