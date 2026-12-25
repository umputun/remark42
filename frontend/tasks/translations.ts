import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import supportedLocales from './supportedLocales.json' with { type: 'json' };
import { frameMessages } from '../app/common/frame-messages.ts';

export type Catalogue = Record<string, string>;

/** The widget's directory, frontend. */
export const app = join(import.meta.dirname!, '..');

/** The locales the widget has a catalogue for. */
export const locales: string[] = supportedLocales;

/** Where a locale's catalogue is: a plain file among the assets embedded in the backend binary. */
export function localePath(locale: string): string {
  return join(app, '..', 'backend', 'app', 'webassets', 'assets', `${locale}.json`);
}

export function readCatalogue(locale: string): Catalogue {
  return JSON.parse(readFileSync(localePath(locale), 'utf8'));
}

const frameNameIds = frameMessages.map(({ id }) => id);

/** Where the frame names of every catalogue go, for the embed script to read without a request. */
export const frameNamesPath = join(app, 'app', 'common', 'frame-names.ts');

/** A string literal as the formatter writes it: in single quotes unless the text holds one. */
function quote(text: string): string {
  const escaped = JSON.stringify(text);

  return text.includes("'") ? escaped : `'${escaped.slice(1, -1).replace(/\\"/g, '"')}'`;
}

/** Whether English has the names of both frames: the table cannot be written without them. */
export function namesFrames(en: Catalogue): boolean {
  return frameNameIds.every((id) => typeof en[id] === 'string');
}

/**
 * The source of frameNamesPath for the catalogues, keyed by catalogue name in lower case, as the embed
 * script looks a locale up; a missing message is English.
 */
export function frameNamesSource(catalogues: Record<string, Catalogue>): string {
  const rows = Object.keys(catalogues).map((locale) => {
    const names = frameNameIds.map((id) => catalogues[locale][id] ?? catalogues.en[id]);
    const name = locale.toLowerCase();
    const key = /^[a-z]+$/.test(name) ? name : `'${name}'`;

    return `  ${key}: [${names.map(quote).join(', ')}],`;
  });

  return [
    '// written by "deno task translation:generate" from the catalogues; translation:check fails when it is out of date',
    '',
    '/** The names of the comments and the profile frame, in that order, by catalogue name in lower case. */',
    'export const FRAME_NAMES: Readonly<Record<string, readonly [string, string]>> = {',
    ...rows,
    '};',
    '',
  ].join('\n');
}
