/** The comment drawn under this element id. The text of a comment can carry the same id, so what is inside one is left out */
export function commentNode(id: string): HTMLElement | undefined {
  return Array.from(document.querySelectorAll<HTMLElement>('article'))
    .find((node) => node.id === id && !node.closest('.raw-content'));
}
