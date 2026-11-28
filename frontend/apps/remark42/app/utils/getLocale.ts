/**
 * The codes the widget took for two languages before it used standard language tags. A page that
 * still passes one gets the catalogue, the document language and the dates of the standard tag.
 */
const LEGACY_LOCALES: Readonly<Record<string, string>> = {
  ua: 'uk',
  bp: 'pt-BR',
};

/** The standard tag of a locale the host page passes, `ua` and `bp` included; English when none is set. */
export function resolveLocale(locale: string | undefined): string {
  const value = locale || 'en';
  // own keys only, so a name such as `constructor` stays the string it is
  return Object.prototype.hasOwnProperty.call(LEGACY_LOCALES, value) ? LEGACY_LOCALES[value] : value;
}

export function getLocale(params: { locale?: string; [key: string]: unknown }): string {
  return resolveLocale(params.locale);
}
