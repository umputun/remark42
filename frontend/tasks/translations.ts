import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import supportedLocales from './supportedLocales.json' with { type: 'json' };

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

/**
 * The messages that name the widget's two frames, comments first and profile second. The page
 * names a frame with them when it creates it, before the frame's document can say anything:
 * VoiceOver in Safari keeps the name a frame had when it was created.
 */
export const FRAME_NAME_IDS = ['user.comments', 'profile.title'] as const;

/** Where the frame names of every catalogue go, for the embed script to read without a request. */
export const frameNamesPath = join(app, 'app', 'common', 'frame-names.ts');

/** A string literal as the formatter writes it: in single quotes unless the text holds one. */
function quote(text: string): string {
  const escaped = JSON.stringify(text);

  return text.includes("'") ? escaped : `'${escaped.slice(1, -1).replace(/\\"/g, '"')}'`;
}

/** The ids of FRAME_NAME_IDS that English no longer has: the table cannot be written without them. */
export function missingFrameNameIds(en: Catalogue): string[] {
  return FRAME_NAME_IDS.filter((id) => typeof en[id] !== 'string');
}

/**
 * The source of frameNamesPath for the catalogues, keyed by catalogue name in lower case, as the embed
 * script looks a locale up; a missing message is English.
 */
export function frameNamesSource(catalogues: Record<string, Catalogue>): string {
  const rows = Object.keys(catalogues).map((locale) => {
    const names = FRAME_NAME_IDS.map((id) => catalogues[locale][id] ?? catalogues.en[id]);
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
