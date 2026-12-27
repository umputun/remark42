// The limit on the length of a comment, counted as the server counts it: in Unicode characters, of which an emoji is
// one or more, while the length of a string counts most of them twice.

/** @returns how many characters the text has */
export function countCharacters(text: string): number {
  return Array.from(text).length;
}

/** @returns the text, without the characters past the limit */
export function cutToLimit(text: string, limit: number): string {
  // a string is at least as long as its count of characters
  return text.length <= limit ? text : Array.from(text).slice(0, limit).join('');
}
