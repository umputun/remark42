import type { Comment, Node } from '../common/types.ts';
import type { ReadState } from './state.ts';

/** Tree operations over a thread, with nothing browser-shaped in them. */

/**
 * Calls `fn` for every node of the tree, a comment before the replies to it and the replies in
 * their order.
 *
 * The nodes still to visit are kept in a list. A function calling itself for the replies would need
 * a call stack as deep as the longest chain of replies, and a chain of a few thousand replies, each
 * answering the one before, is deeper than the stack.
 */
export function walkTree(tree: Node[], fn: (node: Node) => void): void {
  // the next node to visit is the last one
  const pending = tree.slice().reverse();

  while (pending.length > 0) {
    const node = pending.pop() as Node;

    fn(node);
    if (!node.replies) continue;
    for (let i = node.replies.length - 1; i >= 0; i--) {
      pending.push(node.replies[i]);
    }
  }
}

/**
 * Marks every comment of the given authors as hidden, at any depth, and leaves the replies to it
 * in their place. A tree with no comment of theirs is returned as it is; otherwise the tree is
 * copied, and the comments marked are copies too.
 */
export function markHidden(tree: Node[], authors: ReadonlySet<Comment['user']['id']>): Node[] {
  if (authors.size === 0) return tree;

  let found = false;

  walkTree(tree, ({ comment }) => {
    found ||= authors.has(comment.user.id);
  });
  if (!found) return tree;

  const marked: Node[] = [];
  // the lists of replies still to copy, each with the list its copies go to
  const pending: [nodes: Node[], copies: Node[]][] = [[tree, marked]];

  while (pending.length > 0) {
    const [nodes, copies] = pending.pop() as [Node[], Node[]];

    for (const node of nodes) {
      const copy: Node = {
        ...node,
        comment: authors.has(node.comment.user.id) ? { ...node.comment, hidden: true } : node.comment,
      };

      if (node.replies) {
        copy.replies = [];
        pending.push([node.replies, copy.replies]);
      }
      copies.push(copy);
    }
  }

  return marked;
}

export function findPinnedComments(thread: Node): Comment[] {
  const result: Comment[] = [];

  walkTree([thread], ({ comment }) => {
    if (comment.pin) {
      result.push(comment);
    }
  });

  return result;
}

export function getPinnedComments(threads: Node[]): Comment[] {
  return threads.reduce((acc: Comment[], thread: Node) => acc.concat(findPinnedComments(thread)), []);
}

/**
 * Counts the comments of a tree, replies included, the way the server counts them for a page, or
 * only those `fn` accepts
 */
export function countComments(tree: Node[], fn: (comment: Comment) => boolean = () => true): number {
  let count = 0;

  walkTree(tree, ({ comment }) => {
    if (fn(comment)) count++;
  });

  return count;
}

/** whether the server's count of the thread has the comment: an admin and its author receive a held one as well */
const isPublished = (comment: Comment) => !comment.delete && !comment.pendingApproval;

/**
 * how many of the comments in the thread the server's count of it has, as they are now. A reply posted before the
 * page of its parent came is in the state but not in the thread, so the replies are counted from the top
 */
export function countPublished(comments: ReadState['comments']): number {
  let count = 0;
  const pending = [...comments.topComments];
  while (pending.length > 0) {
    const id = pending.pop() as Comment['id'];
    if (isPublished(comments.allComments[id])) count++;
    for (const reply of comments.childComments[id] || []) pending.push(reply);
  }
  return count;
}

/**
 * Drops the top-level threads already loaded. Pages are cut from an order that can shift between
 * requests, under score or activity, and a reader's own new comment is on screen before its page
 * comes, so a page can repeat a thread.
 */
export function dropLoadedThreads(tree: Node[], loaded: readonly Comment['id'][]): Node[] {
  const known = new Set(loaded);

  return tree.filter((node) => !known.has(node.comment.id));
}
