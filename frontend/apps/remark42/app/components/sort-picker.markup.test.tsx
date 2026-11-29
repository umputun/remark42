import { fireEvent } from '@testing-library/dom';

import { render, type Drawing } from 'tests/utils';
import type { Sorting } from 'common/types';
import type { StoreState } from 'store';
import { updateSorting } from 'store/comments/actions';

import { mountSortPicker } from './sort-picker-element.js';

/** the sort picker in a span, as the widget places it, choosing the order through the store */
function drawSortPicker(root: HTMLElement, { store, intl }: Drawing) {
  const span = root.appendChild(document.createElement('span'));
  mountSortPicker(
    span,
    { sort: store.getState().comments!.sort, onChange: (next) => store.dispatch(updateSorting(next)) },
    intl
  );
}

const sorts: Sorting[] = ['-score', '+score', '-time', '+time', '-active', '+active', '-controversy', '+controversy'];

function withSort(sort: Sorting) {
  return { comments: { sort } } as unknown as Partial<StoreState>;
}

// the markup the preact component drew, recorded before it was replaced; innerHTML keeps the
// attributes in the order they were written
describe('the sort picker draws the markup of the preact component it replaces', () => {
  it.each(sorts)('sorted by %s', (sort) => {
    expect(render(drawSortPicker, withSort(sort)).container.innerHTML).toMatchSnapshot();
  });

  it('focused', () => {
    const { container } = render(drawSortPicker, withSort('-time'));

    container.querySelector('select')!.focus();
    expect(container.innerHTML).toMatchSnapshot();
  });

  it('after a pick, until the store answers', () => {
    const { container } = render(drawSortPicker, withSort('-time'));
    const select = container.querySelector('select')!;

    select.value = '+score';
    fireEvent.change(select);
    expect(container.innerHTML).toMatchSnapshot();
  });
});
