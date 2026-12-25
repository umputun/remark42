// A question asked before an action: in a dialog on the page when the site sets inline_confirm, since
// iOS Safari blocks window.confirm inside an iframe, and with window.confirm otherwise.

import { optionalPart } from '../../common/optional-part.ts';
import { inlineConfirm } from '../../common/settings.ts';
import { mountConfirmDialog } from './confirm-dialog.ts';

/**
 * The questions of one component, one at a time.
 *
 * @param root  the component's element: a control outside it did not ask
 * @param render  draws the component, which puts what `place` returns on the page
 * @param returnFocus  gives the keyboard, when it is lost, back to the control the question was asked
 *   from. Called once the question has gone, and again once the action is done, which may take that
 *   control away
 */
export function questions(root: HTMLElement, render: () => void, returnFocus: (opener: HTMLElement | null) => void) {
  let asked: { message: string; action: () => unknown; opener: HTMLElement | null } | null = null;
  const dialogProps = () => ({
    message: asked?.message ?? '',
    onConfirm: () => answer(true),
    onCancel: () => answer(false),
  });
  const dialog = optionalPart(
    (node) => mountConfirmDialog(node, dialogProps()),
    (part) => part.update(dialogProps()),
  );

  function answer(agreed: boolean) {
    if (!asked) {
      return;
    }
    const { action, opener } = asked;
    // the dialog goes before the action runs, as hiding a user takes the comment that asked off the page
    asked = null;
    render();
    returnFocus(opener);
    if (agreed) {
      void Promise.resolve(action()).finally(() => returnFocus(opener));
    }
  }

  return {
    /** runs the action once the reader agrees; a question that is still open gives way to this one */
    ask(message: string, action: () => unknown) {
      if (!inlineConfirm) {
        if (window.confirm(message)) {
          action();
        }
        return;
      }
      // Safari does not focus a button on a click, so the control that asked may not be known
      const active = root.ownerDocument.activeElement;
      const opener = active instanceof HTMLElement && root.contains(active) && !dialog.root()?.contains(active)
        ? active
        : asked?.opener ?? null;
      asked = { message, action, opener };
      render();
      dialog.part()?.focus();
    },
    /** @returns the dialog to put on the page, or null while nothing is asked */
    place: () => dialog.place(asked !== null),
    /** forgets a question that was not answered */
    drop() {
      asked = null;
      dialog.destroy();
    },
  };
}
