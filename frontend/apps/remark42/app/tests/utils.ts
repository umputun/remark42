import { getQueriesForElement } from '@testing-library/dom';

import { createIntl, type IntlShape } from 'common/intl';
import en from 'locales/en.json';
import { mockStore } from '__stubs__/store';
import type { StoreState } from 'store';

type Part = { destroy(): void };

/** what a part drawn for a test is given: a store holding the test's state, and the locale */
export type Drawing = { store: ReturnType<typeof mockStore<Partial<StoreState>>>; intl: IntlShape };

const drawn: Array<{ container: HTMLElement; part: Part | void }> = [];

afterEach(() => {
  drawn.splice(0).forEach(({ container, part }) => {
    part?.destroy();
    container.remove();
  });
});

/**
 * Draws a part written in plain JavaScript into a container on the page, with a store holding this
 * state and the catalogue of this locale, and takes it off the page after the test.
 *
 * @returns the container, the store and the locale, the part, a way to take it off the page, and
 *   the testing library's queries bound to the container
 */
export function render<P extends Part | void>(
  mount: (root: HTMLElement, drawing: Drawing) => P,
  state: Partial<StoreState> = {},
  locale = 'en'
) {
  const container = document.createElement('div');
  document.body.append(container);
  const drawing: Drawing = { store: mockStore(state), intl: createIntl(locale, en) };
  const part = mount(container, drawing);
  const entry = { container, part };
  drawn.push(entry);

  /** destroys the part and takes the container off the page, as the end of the test would */
  const unmount = () => {
    const at = drawn.indexOf(entry);
    if (at !== -1) {
      drawn.splice(at, 1);
      part?.destroy();
      container.remove();
    }
  };

  return { container, part, unmount, ...drawing, ...getQueriesForElement(container) };
}

/**
 * Runs a step of a test and waits for it, as the testing library's act did. The plain parts draw
 * as they are told, so there is nothing to flush after the step.
 */
export async function act(step: () => unknown): Promise<void> {
  await step();
}
