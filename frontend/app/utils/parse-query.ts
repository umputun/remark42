/** converts window.location.search into object */
export function parseQuery(search: string = window.location.search): Record<string, string> {
  const params: Record<string, string> = {};
  new URLSearchParams(search).forEach((value: string, key: string) => {
    params[key] = value;
  });
  return params;
}

/**
 * the query string parseQuery reads back. An undefined value is left out: it would be serialized as the
 * string "undefined", which the widget would take for a real value of that option. A space is written as %20 and not
 * as a plus, which comments.html, given the same query, reads as a plus
 */
export function toQuery(params: Record<string, unknown>): string {
  const given = Object.entries(params).filter(([, value]) => value !== undefined);
  return new URLSearchParams(given as [string, string][]).toString().replaceAll('+', '%20');
}
