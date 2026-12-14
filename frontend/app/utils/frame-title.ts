import { FRAME_NAMES } from '../common/frame-names.ts';
import { LEGACY_LOCALES, own } from './legacy-locales.ts';

/**
 * The name of the comments or the profile frame in the reader's language, as the frame's document gives
 * it: English for a locale without a catalogue. The frame is named with it when it is created, since
 * VoiceOver in Safari keeps that first name when the document renames the frame later.
 *
 * The locale is found as resolveLocale finds its catalogue, through the table's own keys, which are the
 * catalogue names in lower case: the embed script then needs no list of the catalogues.
 */
export function frameTitle(locale: unknown, profile: boolean): string {
  // the frame reads the locale from its address, where the value is a string, so it is made one here the same way;
  // ASCII letters only, as resolveLocale lowers them
  const key = String(locale ?? '').replace(/[A-Z]/g, (letter) => letter.toLowerCase());
  const tag = own(LEGACY_LOCALES, key) ? LEGACY_LOCALES[key].toLowerCase() : key;
  const names = own(FRAME_NAMES, tag) ? FRAME_NAMES[tag] : FRAME_NAMES.en;

  return `${names[profile ? 1 : 0]} | Remark42`;
}
