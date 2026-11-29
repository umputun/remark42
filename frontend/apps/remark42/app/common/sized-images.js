// The server gives a comment image it holds its width and height as a browser shows it, with the
// class "sized". raw-content.css scales such an image down to the comment's limits from these two
// numbers, which it reads from --width and --height, so the browser keeps the image's space before
// the image loads. CSS can't read an attribute as a number, so the numbers are copied here.

const pixels = /^[1-9]\d*$/;

/**
 * Copies the width and height of every sized image under root into its --width and --height.
 *
 * @param {ParentNode} root
 */
export function sizeImages(root) {
  for (const img of Array.from(root.querySelectorAll('img.sized'))) {
    const width = img.getAttribute('width') ?? '';
    const height = img.getAttribute('height') ?? '';
    if (pixels.test(width) && pixels.test(height)) {
      /** @type {HTMLElement} */ (img).style.setProperty('--width', width);
      /** @type {HTMLElement} */ (img).style.setProperty('--height', height);
    }
  }
}
