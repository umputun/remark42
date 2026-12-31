// Follows a link to a comment, from the address of the page the widget is on: opens the threads
// around the comment, loads the thread as far as the comment, scrolls to it and highlights it.

import { getComment } from '../../common/api.ts';
import { commentNode } from '../../common/comment-node.ts';
import { COMMENT_NODE_CLASSNAME_PREFIX } from '../../common/constants.config.ts';
import { loadMoreComments, threadSettled } from '../../state/comments.ts';
import { state } from '../../state/state.ts';
import { unfoldForLink } from '../../state/thread.ts';
import { postMessageToParent, updateIframeHeight } from '../../utils/post-message.ts';

/** what following a link needs of the widget that shows the threads */
interface Threads {
  /** the top comments of the threads loaded, shown or not */
  ids: () => string[];
  /** draws the threads as far as the one at this place in the list */
  showUpTo: (index: number) => void;
}

export function commentLinks(threads: Threads) {
  /** the scroll to a linked comment that waits for the comment to be drawn */
  let pendingScroll = 0;
  /** how many links the widget has started to follow, the last one's number */
  let linksFollowed = 0;

  /** @param hash  of the address: one that names no comment is left alone */
  async function follow(hash: string) {
    // a link followed meanwhile takes over, so this one stops once what it waits for has settled or loaded
    const link = ++linksFollowed;
    const overtaken = () => link !== linksFollowed;

    if (!hash.startsWith(`#${COMMENT_NODE_CLASSNAME_PREFIX}`)) {
      return;
    }
    // a newer link wins over the scroll an older one is still waiting for
    window.clearTimeout(pendingScroll);
    const linked = hash.slice(COMMENT_NODE_CLASSNAME_PREFIX.length + 1);

    // the rest of the thread is loaded for the link up to twice: a load of the thread from its start, made by a
    // change of sort or a reload, drops the threads loaded meanwhile
    for (let loads = 0;; loads++) {
      if (scrollIfDrawn(hash, linked)) {
        return;
      }
      await threadSettled();
      if (overtaken() || scrollIfDrawn(hash, linked)) {
        return;
      }
      if (loads === 2 || state.comments.page.countLeft <= 0 || threads.ids().includes(topOf(linked))) {
        break;
      }
      // the comment is on a page not loaded yet. Only for a comment of this thread: with several widgets on
      // the page the link reaches all of them, and the others would load their whole threads for a comment
      // none of them holds
      const ours = await getComment(linked).then(() => true, () => false);
      if (!ours || overtaken()) {
        return;
      }
      try {
        await loadMoreComments({ rest: true });
      } catch (err) {
        console.error('Remark42: failed to load the linked comment', err);
        return;
      }
      if (overtaken()) {
        return;
      }
    }
    // the comment and the threads around it, folded by the reader or by their score, are opened for this view
    unfoldForLink([linked, ...ancestorsOf(linked)]);
    threads.showUpTo(threads.ids().indexOf(topOf(linked)));
    pendingScroll = window.setTimeout(() => scrollTo(hash), 500);
  }

  return { follow };
}

/** scrolls to a comment that is on the page, and says whether it was */
function scrollIfDrawn(hash: string, linked: string): boolean {
  if (!commentNode(hash.slice(1))) {
    return false;
  }
  // drawn, so nothing around it is folded, but the comment itself can be, with its text hidden
  unfoldForLink([linked]);
  scrollTo(hash);
  return true;
}

function scrollTo(hash: string) {
  // the hash comes from the embedding page and the answer goes back to it, so it is looked up
  // as the comment id it stands for and never as a selector, which could match anything in here
  const comment = commentNode(hash.slice(1));
  if (!comment) {
    return;
  }
  // the height goes out before the position, both measured now: the frame reports a change of
  // its height when the browser next lays it out, and a page still sized for less would stop
  // short of the comment
  updateIframeHeight();
  postMessageToParent({ scrollTo: comment.getBoundingClientRect().top });
  comment.classList.add('comment_highlighting');
  window.setTimeout(() => comment.classList.remove('comment_highlighting'), 5e3);
}

/** The comments a comment is a reply to, from its parent up to the top of its thread. */
function ancestorsOf(id: string): string[] {
  const parents: Record<string, string> = {};
  for (const [key, children] of Object.entries(state.comments.childComments)) {
    children.forEach((child) => (parents[child] = key));
  }
  const ancestors: string[] = [];
  for (let parent = parents[id]; parent && !ancestors.includes(parent); parent = parents[parent]) {
    ancestors.push(parent);
  }
  return ancestors;
}

/** the top of the thread the comment is in */
const topOf = (id: string) => ancestorsOf(id).pop() ?? id;
