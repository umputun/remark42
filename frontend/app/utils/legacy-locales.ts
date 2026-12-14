/**
 * The codes the widget took for two languages before it used standard language tags. A page that
 * still passes one gets the catalogue, the document language and the dates of the standard tag.
 */
export const LEGACY_LOCALES: Readonly<Record<string, string>> = {
  ua: 'uk',
  bp: 'pt-BR',
};

/** Whether the table has the key itself, so that a name such as `constructor` finds nothing. */
export function own(table: object, key: string): boolean {
  return Object.prototype.hasOwnProperty.call(table, key);
}
