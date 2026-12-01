import { classes, element } from '../../common/dom.ts';
import { webAssetUrl } from '../../common/web-asset.ts';
import styles from './avatar.module.css';

interface AvatarProps {
  /** none shows the ghost */
  url?: string;
  /** the side of the square, in CSS pixels; fixed for the life of the image */
  size: number;
  /** the picture is a generated identicon, scaled pixelated */
  identicon?: boolean;
}

/** The user's picture, drawn as the preact Avatar draws it. update() changes the same image. */
export function avatarElement(initial: AvatarProps) {
  const img = element('img', { alt: '', decoding: 'async', 'aria-hidden': 'true' });
  // set before the source, which starts the load: a picture out of view waits until it nears the
  // window. Its box does not wait for it, as the element around it is sized by the CSS
  img.loading = 'lazy';

  function update({ url, identicon }: AvatarProps) {
    img.className = classes(
      'avatar',
      styles.avatar,
      !url && styles.avatarGhost,
      url && identicon && styles.avatarIdenticon
    );
    // only when it differs: setting a source again restarts the image's load
    const src = url || webAssetUrl('ghost.svg');
    if (img.getAttribute('src') !== src) {
      img.src = src;
    }
  }

  update(initial);
  img.width = initial.size;
  img.height = initial.size;
  return { img, update };
}
