import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import process from 'node:process';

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
  // errors say what is wrong, so they are reported alone, as translation:extract does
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
          `"${key}" key not found in "${locale}" locale dict. Please run "deno task translation:extract" and "deno task translation:generate" in frontend and commit changes.`,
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
          `If it is a new message, run "deno task translation:extract" and "deno task translation:generate", and commit the catalogues. ` +
          `If it comes from a test or a fixture, add the file to SKIP in tasks/extract-messages.ts.`,
      );
    }
  });

  return errors;
}

// a translation's markup and placeholders have to match the contract of the English string
// it translates. neither the extractor nor the key comparison above looks at a value, so
// without this a broken tag or an invented placeholder ships and the widget silently renders
// that message in English instead of the translation
const PLACEHOLDER = /\{\s*(\w+)\s*\}/g;

function placeholdersIn(message: string): Set<string> {
  return new Set(Array.from(message.matchAll(PLACEHOLDER), (match) => match[1]));
}

function tagsIn(message: string): Set<string> {
  return new Set(Array.from(message.matchAll(/<(\w+)>/g), (match) => match[1]));
}

// mirrors app/common/intl.ts: a self-closing tag is text, and only `</` or `<` opening a
// tag name is markup that has to resolve. testing for any angle bracket instead would
// reject ordinary text such as "under < 10"
const SELF_CLOSING = /<[a-zA-Z][\w-]*\s*\/>/g;
const TAG_START = /<\/|<[a-zA-Z]/;

/**
 * True when anything tag-shaped survives once the pairs the English string uses are taken
 * out. The pair contents are checked too, since stripping a pair removes whatever was
 * nested inside it, and the widget rejects a nested tag.
 */
function hasBrokenMarkup(message: string, tags: string[]): boolean {
  const chunks: string[] = [];
  const withoutPairs = tags.reduce(
    (text, tag) =>
      text.replace(new RegExp(`<${tag}>([\\s\\S]*?)</${tag}>`, 'g'), (_match, chunk: string) => {
        chunks.push(chunk);

        return '';
      }),
    message,
  );

  return (
    TAG_START.test(withoutPairs.replace(SELF_CLOSING, '')) ||
    chunks.some((chunk) => TAG_START.test(chunk.replace(SELF_CLOSING, '')))
  );
}

/** What is wrong with the translated values: markup and placeholders the English string lacks. */
export function valueErrors(catalogues: Record<string, Catalogue>): string[] {
  const errors: string[] = [];
  Object.entries(catalogues).forEach(([locale, dict]) => {
    if (locale === 'en') {
      return;
    }

    Object.keys(dict).forEach((key) => {
      const source = catalogues.en[key];
      const value = dict[key];

      if (typeof source !== 'string' || typeof value !== 'string') {
        return;
      }

      const tags = Array.from(tagsIn(source));

      if (hasBrokenMarkup(value, tags)) {
        errors.push(
          `"${key}" in "${locale}" has markup the widget cannot resolve: ${JSON.stringify(value)}. ` +
            `Tags must be well-formed pairs of the same names the English string uses ` +
            `(${tags.length ? tags.map((tag) => `<${tag}>`).join(', ') : 'none'}), with no attributes. ` +
            `A translation may leave a tag out entirely. As written, this message renders in English.`,
        );
      }

      const unknown = Array.from(placeholdersIn(value)).filter((name) => !placeholdersIn(source).has(name));

      if (unknown.length) {
        errors.push(
          `"${key}" in "${locale}" uses ${unknown.map((name) => `{${name}}`).join(', ')}, which the ` +
            `English string does not provide. As written, this message renders in English.`,
        );
      }
    });
  });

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
      `app/common/frame-names.ts does not match the catalogues. Run "deno task translation:generate" in frontend and commit it.`,
    );
  }

  return errors;
}

function main(): void {
  // the messages as the source has them now, read the way translation:extract reads them.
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
