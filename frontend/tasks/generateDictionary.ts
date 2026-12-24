import { existsSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import process from 'node:process';

import { droppedKeys, extractMessages, sourcesIn } from './extract-messages.ts';
import {
  app,
  type Catalogue,
  frameNamesPath,
  frameNamesSource,
  localePath,
  locales,
  missingFrameNameIds,
  readCatalogue,
} from './translations.ts';

/** English as the source has it now, or what keeps it from being written into the catalogues. */
export function englishFrom(
  { messages, errors }: ReturnType<typeof extractMessages>,
  current: Catalogue,
  allowRemoval: boolean,
): { english: Catalogue; errors: string[] } {
  const english = Object.fromEntries(
    Object.entries(messages).map(([id, { defaultMessage }]) => [id, defaultMessage]),
  );
  if (errors.length) {
    return { english, errors };
  }

  // a message missing here is deleted from every catalogue, so one that goes missing stops the run
  // until the removal is confirmed
  const dropped = droppedKeys(messages, current);
  if (dropped.length && !allowRemoval) {
    return {
      english,
      errors: [
        `${dropped.length} of the ${Object.keys(current).length} messages in en.json are no longer in the source: ` +
        `${dropped.join(', ')}.\n` +
        `If they were removed on purpose, run "make frontend-translations ARGS=--allow-removal".`,
      ],
    };
  }

  // the table of frame names cannot be written without them, and the catalogues would be rewritten
  // with a stale table beside them
  const lost = missingFrameNameIds(english);
  if (lost.length) {
    return {
      english,
      errors: [
        `${lost.join(', ')} no longer in the source, though app/common/frame-names.ts names a frame with it. ` +
        `Update FRAME_NAME_IDS in tasks/translations.ts.`,
      ],
    };
  }

  return { english, errors };
}

/** A catalogue with the messages English has: its own translation of each, or the English text until it has one. */
export function updated(catalogue: Catalogue, english: Catalogue): Catalogue {
  return Object.fromEntries(
    Object.keys(english)
      .sort((a, b) => a.localeCompare(b))
      .map((key) => [key, catalogue[key] || english[key]]),
  );
}

function main(): void {
  const extraction = extractMessages(sourcesIn(join(app, 'app')));
  const { english, errors } = englishFrom(extraction, readCatalogue('en'), process.argv.includes('--allow-removal'));
  if (errors.length) {
    console.error(errors.join('\n'));
    process.exit(1);
  }

  const written: Record<string, Catalogue> = {};
  for (const locale of locales) {
    const current = locale !== 'en' && existsSync(localePath(locale)) ? readCatalogue(locale) : {};
    written[locale] = updated(current, english);
    writeFileSync(localePath(locale), `${JSON.stringify(written[locale], null, 2)}\n`);
  }
  writeFileSync(frameNamesPath, frameNamesSource(written));
  console.log(`${Object.keys(english).length} messages written to ${locales.length} catalogues`);
}

// run as a script, not when a test imports it
if (import.meta.main) {
  main();
}
