// A thread in plain JavaScript: a comment, the replies drawn under it and the control that folds
// them, kept in step with the store as the preact Thread was.

import { classes, placeChildren } from '../../common/dom.js';
import { keyedList } from '../../common/list.js';
import { defineMessages } from '../../common/intl-message.ts';
import { setCollapse } from '../../store/thread/actions.ts';
import { getThreadIsCollapsed } from '../../store/thread/getters.ts';
import { mountConnectedComment } from '../comment/connect.ts';
import { watchInView } from '../root/in-view/in-view.js';
import styles from './thread.module.css';

/** @typedef {import('../../store/index.ts').StoreState} StoreState */
/** @typedef {import('../../store/index.ts').Store} Store */

/** the deepest indent. Replies to a comment at this level are drawn at this level too */
export const MAX_LEVEL = 6;

/** @type {string[]} */
const noReplies = [];

const messages = defineMessages({
  toggleThread: {
    id: 'thread.toggle',
    defaultMessage: 'Collapse or expand thread',
  },
});

/**
 * The comments a thread at `level` draws as items of its own list.
 *
 * Above the deepest indent these are the direct replies, and each draws its own replies inside
 * itself. The thread just above the deepest indent draws every reply below it, in thread order, as
 * one list, and a thread at the deepest indent draws none: all of them stand at one indent anyway,
 * and nested one inside another they would make the depth of the page's elements, and of the calls
 * that draw them, follow the length of a chain of replies.
 *
 * @param {StoreState} state
 * @param {string} id
 * @param {number} level
 * @returns {string[]}
 */
export function getReplies(state, id, level) {
  const { allComments, childComments } = state.comments;
  const childs = childComments[id];

  if (!childs || level >= MAX_LEVEL) return noReplies;
  if (level < MAX_LEVEL - 1) return childs;

  /** @type {string[]} */
  const replies = [];
  // the comments still to visit, the next one last
  const pending = childs.slice().reverse();

  while (pending.length > 0) {
    const replyId = /** @type {string} */ (pending.pop());
    const reply = allComments[replyId];

    // a reply by a hidden author is not drawn, and neither is anything under it
    if (!reply || reply.hidden) continue;
    replies.push(replyId);

    const deeper = childComments[replyId];
    if (!deeper || getThreadIsCollapsed(reply)(state)) continue;
    for (let i = deeper.length - 1; i >= 0; i--) {
      pending.push(deeper[i]);
    }
  }

  return replies;
}

/**
 * @typedef {object} ThreadDeps
 * @property {Store} store
 * @property {import('../../common/intl-message.ts').IntlShape} intl
 * @property {() => ReadonlySet<string>} revealed  ids of comments drawn in full whether or not
 *   they are in view
 */

/**
 * Whether the thread of a comment draws anything: a comment by a hidden author draws nothing,
 * and its thread neither.
 *
 * @param {StoreState} state
 * @param {string} id
 */
export function isThreadShown(state, id) {
  return !state.comments.allComments[id].hidden;
}

/**
 * @param {HTMLElement} root  an empty element on the page; its attributes and children are this
 *   thread's. It has to be on the page already, since a comment out of view measures the
 *   placeholder it draws
 * @param {{ id: string, level: number }} props
 * @param {ThreadDeps} deps
 */
export function mountThread(root, props, deps) {
  const { id, level } = props;
  const { store, intl } = deps;
  let inView = false;

  const article = document.createElement('article');
  root.append(article);

  const list = document.createElement('div');
  list.setAttribute('role', 'list');
  /** @type {Map<string, ReturnType<typeof mountThread>>} */
  const replies = new Map();
  const items = keyedList(
    list,
    (replyId) => replyId,
    (replyId) => {
      // put on the page before it is drawn; the list puts it in its place afterwards
      const node = list.appendChild(document.createElement('div'));
      replies.set(replyId, mountThread(node, { id: replyId, level: level + 1 }, deps));
      return node;
    },
    (_, replyId) => replies.get(replyId)?.update()
  );

  const toggle = document.createElement('div');
  // the class comes first among its attributes, as the preact thread wrote them
  toggle.className = styles.collapse;
  toggle.setAttribute('role', 'button');
  toggle.tabIndex = 0;
  toggle.append(document.createElement('div'));
  const collapse = () => {
    const state = store.getState();
    store.dispatch(setCollapse(id, !getThreadIsCollapsed(state.comments.allComments[id])(state)));
  };
  toggle.addEventListener('click', collapse);
  toggle.addEventListener('keypress', (event) => {
    if (event.key === ' ' || event.key === 'Enter') {
      event.preventDefault();
      collapse();
    }
  });

  /** @returns {import('../comment/connect.ts').OwnProps} */
  const own = () => {
    const state = store.getState();
    return {
      view: 'main',
      data: state.comments.allComments[id],
      repliesCount: state.comments.childComments[id]?.length ?? 0,
      level,
      inView: inView || deps.revealed().has(id),
    };
  };

  const comment = mountConnectedComment(article, own(), { store, intl, forms: true });
  const stopWatching = watchInView(article, (now) => {
    inView = now;
    comment.update(own());
  });

  function render() {
    const state = store.getState();
    const data = state.comments.allComments[id];
    const collapsed = getThreadIsCollapsed(data)(state);

    root.className = classes(styles.root, level > 0 && styles.indented, state.theme === 'dark' && styles.themeDark);
    root.setAttribute('role', 'listitem');
    comment.update(own());

    // a collapsed thread draws no replies, and neither does the thread of a hidden comment. A
    // reply the store holds twice, as an answer racing a reload can leave it, is drawn once
    const shown = collapsed || data.hidden ? noReplies : getReplies(state, id, level);
    const drawn = Array.from(
      new Set(shown.filter((replyId) => state.comments.allComments[replyId] && isThreadShown(state, replyId)))
    );

    /** @type {Node[]} */
    const children = [article];
    // the replies are items of a list of their own, which this item contains; a list must not be
    // left without items
    if (drawn.length > 0) {
      children.push(list);
    }
    if (level < MAX_LEVEL) {
      toggle.className = collapsed ? styles.collapsed : styles.collapse;
      toggle.setAttribute('aria-label', intl.formatMessage(messages.toggleThread));
      toggle.setAttribute('aria-expanded', String(!collapsed));
      children.push(toggle);
    }
    // the list is on the page before the replies in it are drawn
    placeChildren(root, children);
    items.update(drawn);
    for (const [replyId, reply] of replies) {
      if (!items.node(replyId)) {
        reply.destroy();
        replies.delete(replyId);
      }
    }
  }

  render();

  return {
    /** draws the thread from the store as it is now */
    update: render,
    destroy() {
      stopWatching();
      comment.destroy();
      for (const reply of replies.values()) {
        reply.destroy();
      }
      replies.clear();
    },
  };
}
