import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import process from 'node:process';

import { hasBrokenMarkup, hasBrokenPlaceholders } from '../app/common/intl.ts';
import { droppedKeys, type Extraction, extractMessages, sourcesIn } from './extract-messages.ts';
import {
  app,
  type Catalogue,
  FRAME_NAME_IDS,
  frameNamesPath,
  frameNamesSource,
  locales,
  missingFrameNameIds,
  readCatalogue,
} from './translations.ts';

/**
 * What is wrong with the keys of the catalogues, against the messages the source defines.
 * `catalogues` holds every locale, en included.
 */
export function keyErrors(extraction: Extraction, catalogues: Record<string, Catalogue>): string[] {
  // a definition the extraction cannot read leaves its key out of the messages, and every
  // comparison below would take that key for one removed from the source. The extraction's
  // errors say what is wrong, so they are reported alone, as translation:generate does
  if (extraction.errors.length) {
    return [...extraction.errors];
  }

  const errors: string[] = [];
  const keys = Object.keys(extraction.messages);
  const en = catalogues.en;

  // a message of en.json that the source no longer has is in every catalogue, so it is reported
  // once here and not again for each locale below
  const dropped = droppedKeys(extraction.messages, en);
  if (dropped.length) {
    errors.push(
      `${dropped.join(', ')} ${dropped.length === 1 ? 'is' : 'are'} in en.json but no longer in the source. ` +
        `If the message was removed by mistake, restore it. If it was removed on purpose, run ` +
        `"make frontend-translations ARGS=--allow-removal" and commit the catalogues.`,
    );
  }

  Object.entries(catalogues).forEach(([locale, dict]) => {
    Object.keys(dict).forEach((key) => {
      if (!keys.includes(key) && !dropped.includes(key)) {
        errors.push(
          `"${key}" key not found in "${locale}" locale dict. Run "make frontend-translations" and commit the catalogues.`,
        );
      }
    });
  });

  // the loop above catches a locale key absent from the source. this catches the
  // other direction, which nothing else can see: a key extracted from somewhere it should not
  // be, such as a test fixture, is absent from en.json but would be written into every
  // catalogue by the next translation:generate, and translators would be asked to translate it
  keys.forEach((key) => {
    if (!Object.keys(en).includes(key)) {
      errors.push(
        `"${key}" was extracted from the source but is missing from the "en" locale dict. ` +
          `If it is a new message, run "make frontend-translations" and commit the catalogues. ` +
          `If it comes from a test or a fixture, add the file to SKIP in tasks/extract-messages.ts.`,
      );
    }
  });

  return errors;
}

/** The names a pattern captures in a message, each once. */
function namesIn(message: string, pattern: RegExp): string[] {
  return [...new Set(Array.from(message.matchAll(pattern), (match) => match[1]))];
}

/**
 * What is wrong with the values: braces and markup in an English string that are not whole, and
 * placeholders and markup in a translation that the English string lacks. The rule is the widget's own:
 * it shows a translation that breaks it in English where values are passed, and with the broken text as
 * it is where they are not, and a broken English string as it is. Neither the extraction nor the
 * comparison of keys looks at a value.
 */
export function valueErrors(catalogues: Record<string, Catalogue>): string[] {
  const { en, ...translations } = catalogues;
  const errors: string[] = [];
  // a broken English string is reported once, without the translations that no longer match it
  const broken = new Set<string>();

  for (const [locale, dict] of Object.entries({ en, ...translations })) {
    for (const [key, value] of Object.entries(dict)) {
      const source = en[key];
      if (typeof source !== 'string' || typeof value !== 'string' || broken.has(key)) {
        continue;
      }
      const found = errors.length;

      const tags = namesIn(source, /<(\w+)>/g);
      if (hasBrokenMarkup(value, tags)) {
        errors.push(
          `"${key}" in "${locale}" has markup the widget cannot resolve: ${JSON.stringify(value)}. ` +
            `Tags must be well-formed pairs of the same names the English string uses ` +
            `(${tags.map((tag) => `<${tag}>`).join(', ') || 'none'}), with no attributes. ` +
            `A translation may leave a tag out entirely.`,
        );
      }

      const names = namesIn(source, /\{\s*(\w+)\s*\}/g);
      // without a prototype, so that a name every object has, such as {constructor}, is not taken for a value
      const values = Object.assign(Object.create(null), Object.fromEntries(names.map((name) => [name, ''])));
      if (hasBrokenPlaceholders(value, values)) {
        errors.push(
          `"${key}" in "${locale}" has braces the widget cannot resolve: ${JSON.stringify(value)}. ` +
            `The placeholders of the English string are ${names.map((name) => `{${name}}`).join(', ') || 'none'}.`,
        );
      }

      if (locale === 'en' && errors.length > found) {
        broken.add(key);
      }
    }
  }

  return errors;
}

/**
 * What is wrong with the frame names the embed script carries: a message that names a frame and is
 * gone from the source, or a table that differs from the one the catalogues give.
 */
export function frameNameErrors(
  extraction: Extraction,
  catalogues: Record<string, Catalogue>,
  written: string,
): string[] {
  const errors = FRAME_NAME_IDS.filter((id) => !(id in extraction.messages)).map(
    (id) => `"${id}" names a frame in app/common/frame-names.ts but is no longer in the source.`,
  );
  // without its messages the table the catalogues give cannot be written, and the errors above say why
  if (errors.length || missingFrameNameIds(catalogues.en).length) {
    return errors;
  }
  if (written !== frameNamesSource(catalogues)) {
    errors.push(
      `app/common/frame-names.ts does not match the catalogues. Run "make frontend-translations" and commit it.`,
    );
  }

  return errors;
}

function main(): void {
  // the messages as the source has them now, read the way translation:generate reads them.
  // Nothing is written, so the check runs on a checkout it cannot write to
  const extraction = extractMessages(sourcesIn(join(app, 'app')));
  const catalogues = Object.fromEntries(locales.map((locale) => [locale, readCatalogue(locale)]));
  const errors = [
    ...keyErrors(extraction, catalogues),
    ...valueErrors(catalogues),
    ...frameNameErrors(extraction, catalogues, readFileSync(frameNamesPath, 'utf8')),
  ];

  if (errors.length) {
    console.error(errors.join(`\n`));
    process.exit(1);
  }
  console.log(`${Object.keys(extraction.messages).length} messages checked in ${locales.length} catalogues`);
}

// run as a script, not when a test imports it
if (import.meta.main) {
  main();
}
