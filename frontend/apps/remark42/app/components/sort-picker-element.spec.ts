import '@testing-library/jest-dom';
import { screen, fireEvent, waitFor } from '@testing-library/dom';

import { render, type Drawing } from 'tests/utils';
import * as commentsActions from 'store/comments/actions';
import { updateSorting } from 'store/comments/actions';
import type { StoreState } from 'store';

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

const defaultState = { comments: {} as StoreState['comments'], hiddenUsers: {} };

describe('the sort picker', () => {
  it('should render sort picker with options', () => {
    const { container, queryAllByText, queryByText } = render(drawSortPicker, defaultState);

    expect(container.querySelectorAll('option')).toHaveLength(8);
    expect(queryAllByText('Best')).toHaveLength(2);
    expect(queryByText('Sort by')).toBeInTheDocument();
  });

  it('should name the select', () => {
    render(drawSortPicker, defaultState);

    expect(screen.getByRole('combobox')).toHaveAccessibleName('Sort by');
  });

  it('should render selected element', () => {
    render(drawSortPicker, { comments: { sort: '-active' } as StoreState['comments'] });
    expect(screen.getAllByText<HTMLOptionElement>('Recently updated')[1].selected).toBeTruthy();
  });

  it('should change selected store', async () => {
    const nextOption = '-controversy';
    const updateSorting = jest.spyOn(commentsActions, 'updateSorting');
    const { container } = render(drawSortPicker, defaultState);
    const select = container.querySelector('select') as HTMLSelectElement;

    expect(select).toBeInTheDocument();

    fireEvent.change(select, { target: { value: nextOption } });

    await waitFor(() => expect(updateSorting).toHaveBeenCalledWith(nextOption));

    expect(container.querySelector<HTMLOptionElement>(`[value="${nextOption}"]`)?.selected).toBeTruthy();
  });
});
