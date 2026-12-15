import { existsSync, readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import process from 'node:process';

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

// what translation:extract wrote: each message's id with its English text. That step is the one
// that stops when a message has gone missing, so this one takes its file and does not read the
// source again
const extracted: Record<string, { defaultMessage: string }> = JSON.parse(
  readFileSync(join(app, 'extracted-messages', 'messages.json'), 'utf8'),
);
const messages = Object.entries(extracted).map(([id, { defaultMessage }]) => [id, defaultMessage]);
const keys = Object.keys(extracted);

function removeAbandonedKeys(existKeys: string[], dictionary: Catalogue): Catalogue {
  return Object.fromEntries(Object.entries(dictionary).filter(([key]) => existKeys.includes(key)));
}

function sortDict(dict: Catalogue): Catalogue {
  return Object.fromEntries(
    Object.entries(dict).sort(([a], [b]) => {
      return a.localeCompare(b);
    }),
  );
}

// the frames' names have to be in the source before anything is written: without them the table of frame
// names cannot be written, and the catalogues would be rewritten with a stale table beside them
const lostFrameNames = missingFrameNameIds(Object.fromEntries(messages));
if (lostFrameNames.length) {
  console.error(
    `${lostFrameNames.join(', ')} ${lostFrameNames.length === 1 ? 'names' : 'name'} a frame in ` +
      `app/common/frame-names.ts but ${lostFrameNames.length === 1 ? 'is' : 'are'} no longer in the source. ` +
      `Update FRAME_NAME_IDS in tasks/translations.ts.`,
  );
  process.exit(1);
}

const written: Record<string, Catalogue> = {};

locales.forEach((locale) => {
  const pathToDict = localePath(locale);
  let currentDict: Catalogue = existsSync(pathToDict) ? readCatalogue(locale) : {};
  messages.forEach(([key, defaultMessage]) => {
    if (!currentDict[key] || locale === `en`) {
      currentDict[key] = defaultMessage;
    }
  });
  currentDict = removeAbandonedKeys(keys, currentDict);
  currentDict = sortDict(currentDict);
  writeFileSync(pathToDict, `${JSON.stringify(currentDict, null, 2)}\n`);
  written[locale] = currentDict;
});

writeFileSync(frameNamesPath, frameNamesSource(written));
