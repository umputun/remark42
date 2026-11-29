// Whether a comment is on screen, for the comments of a thread: one out of view is drawn as an
// empty placeholder of its size until it comes into view.

/** @type {IntersectionObserver | undefined} */
let observer;
/** @type {WeakMap<Element, (inView: boolean) => void>} */
const listeners = new WeakMap();

function shared() {
  if (!observer) {
    observer = new window.IntersectionObserver(
      (entries) => {
        for (const entry of entries) {
          listeners.get(entry.target)?.(entry.isIntersecting);
        }
      },
      { rootMargin: '50px' }
    );
  }
  return observer;
}

/**
 * Tells onChange each time the element comes into view or leaves it, through one observer shared
 * by every comment on the page.
 *
 * @param {Element} element
 * @param {(inView: boolean) => void} onChange
 * @returns {() => void} stops watching the element
 */
export function watchInView(element, onChange) {
  const watching = shared();
  listeners.set(element, onChange);
  watching.observe(element);

  return () => {
    watching.unobserve(element);
    listeners.delete(element);
  };
}
