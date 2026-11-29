/**
 * The codes the widget took for two languages before it used standard language tags. A page that
 * still passes one gets the catalogue, the document language and the dates of the standard tag.
 */
const LEGACY_LOCALES: Readonly<Record<string, string>> = {
  ua: 'uk',
  bp: 'pt-BR',
};

/**
 * The name of every catalogue, spelt as its file is named, keyed by that name in lower case. It
 * is the list in `tasks/supportedLocales.json`, which a unit test keeps in step with this one.
 */
const CATALOGUES: Readonly<Record<string, string>> = Object.fromEntries(
  [
    'en',
    'ru',
    'de',
    'fi',
    'es',
    'zh',
    'tr',
    'bg',
    'uk',
    'pl',
    'vi',
    'be',
    'fr',
    'ja',
    'ko',
    'pt-BR',
    'it',
    'ar',
    'zh-tw',
    'th',
    'cs',
    'fa',
    'mk',
    'ro',
    'sv',
    'he',
    'nl',
    'is',
    'hu',
  ].map((name) => [name.toLowerCase(), name])
);

function own(table: Readonly<Record<string, string>>, key: string): boolean {
  return Object.prototype.hasOwnProperty.call(table, key);
}

/**
 * The standard tag of a locale the host page passes, `ua` and `bp` included; English when none is
 * set. A tag is matched without regard to case and comes back spelt as its catalogue is, so
 * `pt-br` and `ZH-TW` find `pt-BR` and `zh-tw`. A value with no catalogue comes back as it is.
 */
export function resolveLocale(locale: string | undefined): string {
  const value = locale || 'en';
  // ASCII letters only: full Unicode lowercasing would turn a Kelvin sign into k and let an invalid
  // tag such as `uK` find the `uk` catalogue
  const key = value.replace(/[A-Z]/g, (letter) => letter.toLowerCase());
  // own keys only, so a name such as `constructor` stays the string it is
  if (own(LEGACY_LOCALES, key)) {
    return LEGACY_LOCALES[key];
  }
  return own(CATALOGUES, key) ? CATALOGUES[key] : value;
}

export function getLocale(params: { locale?: string; [key: string]: unknown }): string {
  return resolveLocale(params.locale);
}
