// The control the reader opened the profile with, in the widget's document, where the focus goes
// back once the profile closes. Kept here and not read from the document then: Chromium and Safari
// let go of a frame's focused element when the focus moves to another frame.

let opener: HTMLElement | null = null;

/** notes the control the profile is opened from, whether a key or a click pressed it */
export function rememberProfileOpener(control: HTMLElement) {
  opener = control;
}

/** puts the focus back on that control, if it is still on the page */
export function focusProfileOpener() {
  const control = opener;
  opener = null;
  if (control?.isConnected) {
    control.focus();
  }
}
