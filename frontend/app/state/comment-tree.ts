import type { Comment, Node } from '../common/types.ts';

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

/**
 * Drops the top-level threads already loaded. Pages are cut from an order that can shift between
 * requests, under score or activity, and a reader's own new comment is on screen before its page
 * comes, so a page can repeat a thread.
 */
export function dropLoadedThreads(tree: Node[], loaded: readonly Comment['id'][]): Node[] {
  const known = new Set(loaded);

  return tree.filter((node) => !known.has(node.comment.id));
}
