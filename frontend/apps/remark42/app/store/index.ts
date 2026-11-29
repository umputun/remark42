import { createStore, combineReducers } from './create-store';
import { rootProvider } from './reducers';
import type { ACTIONS } from './actions';

const reducers = combineReducers(rootProvider);
export const store = createStore(reducers);

export type StoreState = ReturnType<typeof store.getState>;

/** an action creator that needs the store: dispatch calls it and hands back what it returns */
export type StoreAction<ReturnType = void> = (
  dispatch: StoreDispatch,
  getState: () => StoreState,
  extraArgument: undefined
) => ReturnType;

/** dispatch an action, or run a StoreAction and get its result */
export interface StoreDispatch {
  <R>(action: StoreAction<R>): R;
  <A extends ACTIONS>(action: A): A;
}

/** an action as the reducers take it */
export type Action = { type: string };

/** what the widget's parts read of the store: the one create-store.js makes has exactly this */
export type Store = {
  getState(): StoreState;
  dispatch: StoreDispatch;
  subscribe(listener: () => void): () => void;
};

if (process.env.NODE_ENV === 'development') {
  window.ReduxStore = store;
}
