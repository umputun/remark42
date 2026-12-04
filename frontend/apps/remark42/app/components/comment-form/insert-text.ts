// Adapted from @github/markdown-toolbar-element 2.2.3, under the licence in markdown-format.ts.

// Putting text into the comment field the way a reader's typing would, so the browser's undo takes
// it back.

/**
 * Replaces the field's selected text with this text, then selects the given range.
 *
 * The browser's own insertText command keeps the edit in the undo history and fires the input
 * event itself. Every supported browser has it; should it refuse all the same, the value is set
 * directly and an input event dispatched, and that edit cannot be undone.
 */
export function insertText(textarea: HTMLTextAreaElement, text: string, selectionStart: number, selectionEnd: number) {
  const before = textarea.value.slice(0, textarea.selectionStart);
  const after = textarea.value.slice(textarea.selectionEnd);

  if (!document.execCommand('insertText', false, text)) {
    textarea.value = before + text + after;
    textarea.dispatchEvent(new CustomEvent('input', { bubbles: true, cancelable: true }));
  }

  textarea.setSelectionRange(selectionStart, selectionEnd);
}
