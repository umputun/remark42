// Loading the thread: the first page, a reload of the loaded part, and the pages after it, with the
// races between them. The request for comments, the page size, the state and what changes it are
// passed in, so this runs with no API, settings or browser behind it, and the paging rules can be
// tested outside a browser.

import type { Comment, Node, Sorting, Tree } from '../common/types.ts';
import { cmpRef } from '../utils/cmpRef.ts';
import { countComments, dropLoadedThreads, markHidden } from './comment-tree.ts';
import { appendPage, setThread } from './comments-data.ts';
import type { Change, CommentsPage, ReadState } from './state.ts';

/** what loading the thread needs from outside */
export interface ThreadLoadingDeps {
  /** asks the server for the comments of the thread, in a sort, from its start or after a comment */
  getPostComments: (sort: Sorting, params: { limit?: number; offsetId?: string }) => Promise<Tree>;
  /** comments asked for at a time; the server answers with whole top-level threads */
  pageSize: number;
  /** the state the comments are read from */
  state: ReadState;
  /** changes that state, and draws the widget from it */
  change: Change;
  /** told the order of the thread on screen each time it becomes another one */
  onSortShown: (sort: Sorting) => void;
  /** whether an edit form is on the page */
  isEditing: () => boolean;
}

/** marks the comments of the users the reader hid and drops none, so the replies to them stay in the thread */
function hideInTree(tree: Node[], state: ReadState): Node[] {
  return markHidden(tree, new Set(Object.keys(state.hiddenUsers)));
}

/** the functions that load the thread, over the request, the page size and the state given */
export function createThreadLoading(
  { getPostComments, pageSize, state, change, onSortShown, isEditing }: ThreadLoadingDeps,
) {
  const comments = state.comments;

  /** counts requests of the thread from its start, so that a page asked for before one of them is dropped */
  let threadRequests = 0;
  /** counts the requests that show the preloader, so that only the last of them takes it away */
  let preloaderRequests = 0;
  /** the last of them, which an earlier one gives way to */
  let lastWithPreloader: Promise<Tree | null> | null = null;
  /** whether the thread has loaded once, after which a failed request leaves it on screen as it was */
  let threadLoaded = false;
  /** the order of the thread on screen, which a change of sort that fails goes back to */
  let sortOnScreen = comments.sort;
  /** why a change of sort failed before any thread had loaded, told once a request made before it brings the thread */
  let failedSort: unknown = null;

  /** how many comments to ask for from the start of the thread, measured as the request goes out; 0 asks for all */
  type Limit = () => number;

  const firstPage: Limit = () => pageSize;

  /**
   * the loaded part of the thread: all of it when it was loaded to its end, otherwise as many comments
   * as are loaded and a page at least. `past` adds that many, and all with Infinity
   */
  const loadedPart = (past = 0): number => {
    const { page } = comments;
    if (past === Infinity || (page.loaded > 0 && page.countLeft === 0)) return 0;
    return Math.max(pageSize, page.loaded + past);
  };

  /** how far past the loaded part the reload that waits for an edit to be closed goes, or null when none waits */
  let putOff: number | null = null;

  /**
   * puts a reload off while an edit form is on the page, and says whether it did. The thread that comes can lack the
   * edited comment or have it further down than is shown, and the typed text would go with it: once the reader's session
   * has ended, the server answers as it does to a guest
   */
  const waitsForEdit = (past: number): boolean => {
    if (!isEditing()) return false;
    putOff = Math.max(putOff ?? 0, past);
    return true;
  };

  const isUndeleted = (comment: Comment) => !comment.delete;

  /** the requests of the thread from its start still on their way, which threadSettled waits for */
  const fromStart = new Set<Promise<unknown>>();

  /**
   * requests the thread from its start and puts it into the state, with or without the loading state. With `past`, how
   * far past the loaded part it goes, it is put off when an edit is open as the thread comes, and gives null
   */
  const requestComments = (
    withPreloader: boolean,
    limit = firstPage,
    past: number | null = null,
  ): Promise<Tree | null> => {
    const request = loadFromStart(withPreloader, limit, past);
    if (withPreloader) lastWithPreloader = request;
    const settled = request.catch(() => undefined);
    fromStart.add(settled);
    void settled.then(() => fromStart.delete(settled));
    return request;
  };

  const loadFromStart = async (withPreloader: boolean, limit: Limit, past: number | null): Promise<Tree | null> => {
    threadRequests++;
    // this request brings what the reload that waits would, and leaves it waiting when it fails
    const waited = putOff;
    putOff = null;
    const preloaderRequest = withPreloader ? ++preloaderRequests : 0;
    if (withPreloader) {
      failedSort = null;
      change((s) => {
        s.comments.isFetching = true;
        s.comments.loadError = null;
      });
    }
    let data: Tree;
    let sort: Sorting;
    let requestedFor: number;
    let page: CommentsPage;
    let pinned: Comment[] | undefined;
    try {
      // a response is taken only when the state still holds the comments it was requested for. A
      // comment posted, edited or voted on while the request was in flight is newer than the
      // response, which would take the post off the list and put the vote back, so the comments are
      // requested again. Each request asks for the sort the state holds by then, which a change of
      // sort has set before it loads the comments, and for the loaded part as it is by then, which a
      // page that came meanwhile has grown
      do {
        requestedFor = comments.revision;
        sort = comments.sort;
        data = await getPostComments(sort, { limit: limit() });
        // a request with a preloader made since has the place: this answer gives way to it, and so does a
        // reload in an order the reader has left. Once the newer one fails the order goes back, which can make
        // this answer the right one again
        let newest = preloaderRequest;
        while (newest !== preloaderRequests && (withPreloader || comments.sort !== sort)) {
          newest = preloaderRequests;
          try {
            return await lastWithPreloader!;
          } catch (err) {
            if (withPreloader && newest === preloaderRequests && comments.sort !== sort) throw err;
          }
        }
      } while (comments.revision !== requestedFor || comments.sort !== sort);
      // the edit was opened while the request was on its way
      if (past !== null && waitsForEdit(Math.max(past, waited ?? 0))) return null;
      const countLeft = data.info.count_left || 0;
      const hidden = Object.keys(state.hiddenUsers);
      // the server's list stands in for the pins found in the tree only while part of the thread is
      // still to come, so a thread that came whole shows its pins in its own order, as it always did
      pinned = countLeft > 0 ? data.pinned?.filter((comment) => hidden.indexOf(comment.user.id) === -1) : undefined;
      page = {
        countLeft,
        lastComment: data.info.last_comment || '',
        loaded: countComments(data.comments),
        undeleted: countComments(data.comments, isUndeleted),
      };
      data.comments = hideInTree(data.comments, state);
    } catch (err) {
      if (waited !== null) putOff = Math.max(putOff ?? 0, waited);
      // the preloader stands in for the list only while the request is on its way: a failed one
      // gives the place back, to what was loaded before or to the error the root shows. A request
      // with a preloader made since, such as a change of sort, has the place now and answers for it
      // itself; a reload made since shows no preloader and leaves it to this one
      if (withPreloader && preloaderRequest === preloaderRequests) {
        change((s) => {
          s.comments.isFetching = false;
          // once a thread has loaded, even an empty one or by a request made later, it stays on screen as it
          // was, and only a change of sort has a failure to show
          const sortFailed = s.comments.sort !== sortOnScreen;
          if (!threadLoaded) {
            s.comments.loadError = err;
            if (sortFailed) failedSort = err;
          } else if (sortFailed) {
            s.comments.sortError = err;
          }
          s.comments.sort = sortOnScreen;
        });
      }
      throw err;
    }

    threadLoaded = true;
    if (sort !== sortOnScreen) {
      sortOnScreen = sort;
      onSortShown(sort);
    }
    change((s) => {
      if (withPreloader) s.comments.isFetching = false;
      s.comments.loadError = null;
      if (failedSort !== null) {
        s.comments.sortError = failedSort;
        failedSort = null;
      }
      setThread(s.comments, data.comments, pinned);
      s.comments.page = page;
      s.info = cmpRef(s.info, data.info);
    });

    return data;
  };

  /**
   * the pages a reload loads by itself while a thread that was on screen is missing from it. A thread
   * deleted since never comes back, and the server tells no deleted thread from one further down, so
   * past these pages the rest is left to Show more
   */
  const MISSING_THREAD_PAGES = 2;

  /**
   * requests the loaded part of the thread again, and then the pages that bring back the threads it
   * no longer holds. Comments added to the loaded threads since take room in it, and a page stops
   * before a thread that does not fit; under the sorts by activity, score or controversy a loaded
   * thread can also move behind the unloaded ones. So up to MISSING_THREAD_PAGES pages follow while a
   * thread that was on screen is missing and the thread has more
   */
  const requestLoadedPart = async (withPreloader: boolean, past: number | null = null): Promise<Tree | null> => {
    // gathered on every attempt, since a page that came while a request was on its way is on screen too,
    // and kept from the attempts before, since another reload answering meanwhile can shorten the list
    const onScreen = new Set<Comment['id']>();
    const limit: Limit = () => {
      comments.topComments.forEach((id) => onScreen.add(id));
      return loadedPart(past ?? 0);
    };
    const pending = requestComments(withPreloader, limit, past);
    // taken as the request starts: a change of sort or another reload started later has a loaded part of its own
    const request = threadRequests;
    const data = await pending;
    const isMissing = () => {
      const { page, topComments } = comments;
      if (page.countLeft === 0) return false;
      const shown = new Set(topComments);
      return Array.from(onScreen).some((id) => !shown.has(id));
    };
    for (let pages = 0; pages < MISSING_THREAD_PAGES && request === threadRequests && isMissing(); pages++) {
      // a page the reader asked for meanwhile may bring the missing threads back by itself
      await moreComments;
      if (request !== threadRequests || !isMissing()) break;
      await loadMoreComments();
    }
    return data;
  };

  /**
   * fetches the first page of comments from server; a preloader takes the place of the list until
   * they arrive. With `keepLoaded`, the part of the thread that is loaded already
   */
  const fetchComments = ({ keepLoaded = false } = {}): Promise<Tree | null> =>
    keepLoaded ? requestLoadedPart(true) : requestComments(true);

  /**
   * fetches the loaded part of the thread again and keeps it on screen until the new tree replaces it.
   * With a preloader in its place the widget shrinks for the length of the request, and a reader
   * far down a long thread is left at another place on the host page when the list comes back. While an edit is open the
   * reload is put off, and null comes back, unless `whileEditing` says that the reader's session is known to be live
   */
  const reloadComments = async ({ whileEditing = false } = {}): Promise<Tree | null> =>
    !whileEditing && waitsForEdit(0) ? null : requestLoadedPart(false, whileEditing ? null : 0);

  /** makes the reload that waited for an edit once it is closed, and gives null when none did or it waits for another */
  const reloadAfterEdit = async (): Promise<Tree | null> => {
    // a request on its way may have taken its place, unless it fails
    await threadSettled();
    return putOff === null || isEditing() ? null : requestLoadedPart(false, putOff);
  };

  /** the last call of loadMoreComments, which the next one waits for, so that two never ask for the same page */
  let moreComments: Promise<void> = Promise.resolve();

  /**
   * loads the threads after the loaded ones: a page of them, or with `rest` all that are left, which a
   * link to a comment not loaded yet needs. Calls run one after another, each from where the one
   * before it ended, and a request of the thread from its start, made meanwhile by a change of sort or
   * a reload, makes a call drop what it got.
   *
   * Every call either adds threads or leaves nothing to load:
   * - when the comment a page starts after is gone, deleted since, the server starts from the top and
   *   the page brings only loaded threads; the loaded part is then requested again with a page more,
   *   which carries on where it ended
   * - at the end of the thread, a thread that moved ahead of the loaded ones while they were paged
   *   through, as a reply or a vote moves one under the sorts by activity, score or controversy, was
   *   in none of the pages. The server's count then exceeds the undeleted comments received, and the
   *   thread is requested again whole. Comments deleted from the loaded part meanwhile lower that
   *   count but not the comments received, so a skipped thread no bigger than the deletions goes
   *   unnoticed until a reload
   *
   * A reload whose answer lands while a call waits for its page moves the end of the loaded part,
   * and the call then asks again from where the reload ended.
   *
   * Both of these requests of the thread wait for an open edit, see waitsForEdit.
   *
   * @returns whether the call added threads; it adds none when nothing is left to load or when a
   *   request of the thread from its start dropped what it got
   */
  const loadMoreComments = ({ rest = false } = {}): Promise<boolean> => {
    const call = moreComments.then(async () => {
      const before = new Set(comments.topComments);
      const went = await requestMoreComments(rest);
      // a page can come back empty, as when the last thread was deleted meanwhile
      return went && comments.topComments.some((id) => !before.has(id));
    });
    moreComments = call.then(
      () => undefined,
      () => undefined,
    );
    return call;
  };

  const requestMoreComments = async (rest: boolean): Promise<boolean> => {
    for (;;) {
      const { page } = comments;
      if (page.countLeft === 0) return false;
      const { count } = state.info;
      const request = threadRequests;
      // the order of the thread the page continues: a change of sort on its way can still fail
      const data = await getPostComments(sortOnScreen, {
        limit: rest ? 0 : pageSize,
        offsetId: page.lastComment,
      });
      if (request !== threadRequests) return false;
      if (comments.page !== page) continue;

      const added = dropLoadedThreads(data.comments, comments.topComments);
      const countLeft = data.info.count_left || 0;
      if (added.length === 0 && countLeft > 0) {
        if (waitsForEdit(pageSize)) return false;
        await requestComments(false, () => loadedPart(pageSize), pageSize);
        return true;
      }

      const marked = hideInTree(added, state);
      const next = {
        countLeft,
        lastComment: data.info.last_comment || page.lastComment,
        loaded: page.loaded + countComments(added),
        undeleted: page.undeleted + countComments(added, isUndeleted),
      };
      change((s) => {
        appendPage(s.comments, marked);
        s.comments.page = next;
        // once the reader's own change has moved the count, the page can bring one from before it
        const info = s.info.count === count ? data.info : { ...data.info, count: s.info.count };
        s.info = cmpRef(s.info, info);
      });

      if (countLeft === 0 && data.info.count > next.undeleted && !waitsForEdit(Infinity)) {
        await requestComments(false, () => 0, Infinity);
      }
      return true;
    }
  };

  /**
   * resolves once every request of the thread from its start has settled, one made while waiting
   * included, in whatever order they answer. Such a request drops or replaces a page loaded meanwhile,
   * so a caller that needs that page waits for this before it looks at the state. Not for use inside
   * loadMoreComments, which a reload can wait for itself
   */
  const threadSettled = async (): Promise<void> => {
    while (fromStart.size > 0) {
      await Promise.all(fromStart);
    }
  };

  return { fetchComments, reloadComments, reloadAfterEdit, loadMoreComments, threadSettled };
}
