import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import supportedLocales from './supportedLocales.json' with { type: 'json' };

export type Catalogue = Record<string, string>;

/** The widget's directory, frontend/apps/remark42. */
export const app = join(import.meta.dirname!, '..');

/** The locales the widget has a catalogue for. */
export const locales: string[] = supportedLocales;

/** Where a locale's catalogue is: a plain file among the assets embedded in the backend binary. */
export function localePath(locale: string): string {
  return join(app, '..', '..', '..', 'backend', 'app', 'webassets', 'assets', `${locale}.json`);
}

export function readCatalogue(locale: string): Catalogue {
  return JSON.parse(readFileSync(localePath(locale), 'utf8'));
}
