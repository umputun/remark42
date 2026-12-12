// A thread in plain TypeScript: a comment, the replies drawn under it and the control that folds
// them, drawn from the state.

import { classes, element, focusInto, placeChildren } from '../../common/dom.ts';
import { keyedParts } from '../../common/list.ts';
import { defineMessages, intl } from '../../common/intl.ts';
import { state } from '../../state/state.ts';
import { isThreadCollapsed, setCollapse } from '../../state/thread.ts';
import { mountConnectedComment, type OwnProps } from '../comment/connect.ts';
import { isSchemaItem } from '../comment/schema-item.ts';

/** the deepest indent. Replies to a comment at this level are drawn at this level too */
export const MAX_LEVEL = 6;

const noReplies: string[] = [];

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
 */
export function getReplies(id: string, level: number): readonly string[] {
  const { allComments, childComments } = state.comments;
  const childs = childComments[id];

  if (!childs || level >= MAX_LEVEL) return noReplies;
  if (level < MAX_LEVEL - 1) return childs;

  const replies: string[] = [];
  // the comments still to visit, the next one last
  const pending = childs.slice().reverse();

  while (pending.length > 0) {
    const replyId = pending.pop() as string;
    const reply = allComments[replyId];

    if (!reply) continue;
    replies.push(replyId);

    const deeper = childComments[replyId];
    if (!deeper || isThreadCollapsed(state, reply)) continue;
    for (let i = deeper.length - 1; i >= 0; i--) {
      pending.push(deeper[i]);
    }
  }

  return replies;
}

/**
 * @param root  an empty element on the page; its attributes and children are this
 *   thread's. It has to be on the page already, since a comment's form measures its field
 */
export function mountThread(root: HTMLElement, props: { id: string; level: number }) {
  const { id, level } = props;

  const article = element('article');
  root.append(article);

  const list = element('div', { role: 'list' });
  const replies = keyedParts(
    list,
    'div',
    (node, replyId) => mountThread(node, { id: replyId, level: level + 1 }),
    (reply) => reply.update(),
  );

  // the control that folds the thread is a button of 24 pixels a side, placed after the comment and
  // before its replies, which is where a screen reader and the keyboard meet it. The line drawn
  // along the replies, and the box drawn in place of a folded thread, do the same for the pointer:
  // they are what the page shows, and the button lies over their top
  const toggle = element('button', {
    type: 'button',
    class: 'thread-collapse-button',
    'aria-label': intl.formatMessage(messages.toggleThread),
  });
  const line = element('div', { class: 'thread-collapse', 'aria-hidden': 'true' }, [element('div')]);
  const collapse = () => setCollapse(id, !isThreadCollapsed(state, state.comments.allComments[id]));
  toggle.addEventListener('click', collapse);
  line.addEventListener('click', collapse);

  const own = (): OwnProps => {
    const data = state.comments.allComments[id];
    const parent = data.pid ? state.comments.allComments[data.pid] : undefined;
    return {
      view: 'main' as const,
      data,
      repliesCount: state.comments.childComments[id]?.length ?? 0,
      level,
      // the replies a folded thread does not draw are not its comments on the page. A string, which
      // compares by value: a reload builds the lists of replies anew, and a comment whose replies did
      // not change is not drawn again
      replyIds: isThreadCollapsed(state, data)
        ? ''
        : Array.from(new Set(state.comments.childComments[id] ?? noReplies)).join(' '),
      parentItem: level > 0 && parent !== undefined && isSchemaItem(parent),
    };
  };

  const comment = mountConnectedComment(article, own());

  function render() {
    const data = state.comments.allComments[id];
    const collapsed = isThreadCollapsed(state, data);

    root.className = classes('thread', level > 0 && 'thread_indented');
    root.setAttribute('role', 'listitem');
    comment.update(own());

    // a collapsed thread draws no replies. The comment of an author the reader hid is one line,
    // and the replies to it are drawn under that line as under any comment. A reply the state
    // holds twice, as an answer racing a reload can leave it, is drawn once
    const shown = collapsed ? noReplies : getReplies(id, level);
    const drawn = Array.from(new Set(shown.filter((replyId) => state.comments.allComments[replyId])));

    const children: Node[] = [article];
    // a comment folds what is under it: one with no replies has the control only once it is folded,
    // as a comment under the critical score comes, so that it can be opened. The comment of an author
    // the reader hid shows one line folded or not, so with no replies it has nothing to open. At the
    // deepest level the replies are drawn beside the comment by the thread above it, which leaves out
    // those of a folded one, so there the control only opens a folded comment
    const hasReplies = (state.comments.childComments[id]?.length ?? 0) > 0;
    const foldable = (level < MAX_LEVEL && drawn.length > 0) || (collapsed && (hasReplies || !data.hidden));
    if (foldable) {
      toggle.className = collapsed
        ? 'thread-collapse-button thread-collapse-button_collapsed'
        : 'thread-collapse-button';
      toggle.setAttribute('aria-expanded', String(!collapsed));
      children.push(toggle);
    }
    // the replies are items of a list of their own, which this item contains; a list must not be
    // left without items
    if (drawn.length > 0) {
      children.push(list);
    }
    if (foldable) {
      line.className = collapsed ? 'thread-collapse thread-collapse_collapsed' : 'thread-collapse';
      children.push(line);
    }
    // a folded comment with no replies loses its toggle once it is opened: the focus the toggle
    // had goes to the first control of the comment it opened, not to the top of the document
    const toggleFocused = !foldable && toggle.isConnected && toggle.ownerDocument.activeElement === toggle;
    // the list is on the page before the replies in it are drawn
    placeChildren(root, children);
    replies.update(drawn);
    // the comment of an author the reader hid has no control of its own, and then the comment takes it
    if (toggleFocused) {
      focusInto(article);
    }
  }

  render();

  return {
    /** draws the thread from the state as it is now */
    update: render,
    destroy() {
      comment.destroy();
      replies.destroy();
    },
  };
}
