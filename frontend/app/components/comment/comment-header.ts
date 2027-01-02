// The header of a comment: its author, the time it was written, its status and its score.

import { classes, element, placeChildren, setAttributes, SVG_NS, svgElement } from '../../common/dom.ts';
import { commentNode } from '../../common/comment-node.ts';
import { COMMENT_NODE_CLASSNAME_PREFIX } from '../../common/constants.config.ts';
import { defineMessages, intl } from '../../common/intl.ts';
import { optionalPart } from '../../common/optional-part.ts';
import { StaticStore } from '../../common/static-store.ts';
import { webAssetUrl } from '../../common/web-asset.ts';
import { isUserAnonymous } from '../../utils/isUserAnonymous.ts';
import { postMessageToParent } from '../../utils/post-message.ts';
import { rememberProfileOpener } from '../../utils/profile-opener.ts';
import { issueReaderToken } from '../../utils/reader.ts';
import { avatarElement } from '../avatar/avatar-element.ts';
import { verificationIcon } from '../icons.ts';
import type { CommentProps } from './comment-element.ts';
import { SCHEMA_PERSON } from './schema-item.ts';
import { mountVotes } from './votes.ts';

/** @param onToggleVerify  an admin pressed the badge beside the author's name */
export function commentHeader(initial: CommentProps, onToggleVerify: () => void) {
  let props = initial;
  let masked = false;

  const say = (name: keyof typeof messages) => intl.formatMessage(messages[name], {}) as string;

  // data-nosnippet keeps the author, the time and the score out of search snippets, and search
  // engines read it on a div, a span or a section only
  const info = element('div', { class: 'comment-info', 'data-nosnippet': 'true' });
  const root = element('header', {}, [info]);

  const avatarBox = element('div', { class: 'comment-avatar' });
  // made when it is first shown: a collapsed comment or one in a profile shows none
  let avatar: ReturnType<typeof avatarElement> | undefined;

  const user = element('div', { class: 'comment-user' });
  const username = element('button', { class: 'comment-username' });
  username.addEventListener('click', toggleUserInfoVisibility);

  const adminBadge = verificationIcon(12, { class: '', title: '' });
  const verificationButton = element(
    'button',
    { class: 'comment-verification-button', title: say('toggleVerification') },
    [adminBadge],
  );
  verificationButton.addEventListener('click', onToggleVerify);
  const readerBadge = verificationIcon(12, {
    class: 'comment-verification-icon',
    title: say('verifiedUser'),
  });

  // its source is set when it is first shown: an image loads its source even while it is off the page
  const patreon = element('img', { width: 12, height: 12 });

  const timeText = element('time');
  const time = element('a', { href: '', class: 'comment-time' }, [timeText]);

  const parentLink = element('a', { class: 'comment-thread-starter', href: '', title: say('goToParent') }, [
    svgElement('svg', { width: '7', height: '11', xmlns: SVG_NS, viewBox: '0 0 7 11', 'aria-hidden': 'true' }, [
      svgElement('path', {
        fill: 'currentColor',
        d: 'M.815 5.905L2.915 4v7H4.08V4l2.105 1.905.815-.74-3.5-3.17L0 5.165l.815.74zM0 1.045h7V0H0v1.045z',
      }),
    ]),
  ]);
  parentLink.addEventListener('click', scrollToParent);

  const blocked = element('span', { class: 'comment-status' }, [say('blockedUser')]);
  const deleted = element('span', { class: 'comment-status' }, [say('deletedBadge')]);
  // a line of its own between the header's info and the text, so it stands in one place whatever the name's length
  const pending = element('span', { class: 'comment-warning', 'data-nosnippet': 'true' }, [say('pendingApproval')]);

  const votes = optionalPart(
    (node) => mountVotes(node, votesProps()),
    (part) => part.update(votesProps()),
  );

  function toggleUserInfoVisibility() {
    // the page embedding the widget receives this message, so it carries the fields the profile
    // shows and nothing else of the record, which for an admin holds the commenter's IP hash. Nor
    // does it say whether the author is the reader: the profile frame asks this frame that itself.
    // Few but its author see a held comment, so for one the profile frame asks who the author is too
    const { user: author, pendingApproval } = props.data;
    const { id, name, picture } = author;
    const token = issueReaderToken(author);
    rememberProfileOpener(username);
    postMessageToParent({ profile: pendingApproval ? { token } : { id, name, picture, token } });
  }

  function scrollToParent(evt: Event) {
    const parentNode = commentNode(`${COMMENT_NODE_CLASSNAME_PREFIX}${props.data.pid}`);
    evt.preventDefault();
    if (!parentNode) {
      return;
    }
    const top = parentNode.getBoundingClientRect().top;
    if (postMessageToParent({ scrollTo: top })) {
      return;
    }
    parentNode.scrollIntoView();
  }

  function avatarProps() {
    const { user: author } = props.data;
    return { url: author.picture, size: 24, identicon: isUserAnonymous(author) };
  }

  function isVotesDisabled() {
    const { user: reader, data } = props;
    return Boolean(
      props.view !== 'main' ||
        props.post_info?.read_only ||
        data.delete ||
        masked ||
        reader === null ||
        data.user.id === reader.id ||
        (!StaticStore.config.anon_vote && isUserAnonymous(reader)),
    );
  }

  const votesProps = () => ({
    id: props.data.id,
    vote: props.data.vote,
    votes: props.data.score,
    controversy: props.data.controversy,
    disabled: isVotesDisabled(),
  });

  /** the author's name, badges and mark of a paid subscription */
  function drawUser(admin: boolean) {
    const author = props.data.user;
    const parts: Node[] = [];
    if (props.view !== 'user') {
      username.textContent = author.name;
      parts.push(username);
      if (admin) {
        setAttributes(adminBadge, {
          title: say(author.verified ? 'verifiedUser' : 'unverifiedUser'),
          class: classes('comment-verification-icon', !author.verified && 'comment-verification-icon_inactive'),
        });
        parts.push(verificationButton);
      } else if (author.verified) {
        parts.push(readerBadge);
      }
    }
    if (author.paid_sub) {
      const patreonSrc = webAssetUrl('patreon.svg');
      if (patreon.getAttribute('src') !== patreonSrc) {
        patreon.src = patreonSrc;
        patreon.alt = say('paidPatreon');
      }
      parts.push(patreon);
    }
    placeChildren(user, parts);
  }

  function drawTime() {
    const when = new Date(props.data.time);
    time.href = commentAddress(props.data, props.data.id);
    setAttributes(timeText, { datetime: Number.isNaN(when.getTime()) ? null : when.toISOString() });
    timeText.textContent = localDatetime(when);
  }

  return {
    root,
    /**
     * @param state  held: the comment waits for approval, and the reader is one of those who see that; masked: it
     *   waits for approval, and the reader may not see it yet, so the server takes no vote from them; described:
     *   the comment is described with schema.org microdata: here its author, time and address
     */
    update(next: CommentProps, state: { held: boolean; masked: boolean; described: boolean }) {
      props = next;
      masked = state.masked;
      const { held, described } = state;
      const { data, view } = props;
      const admin = Boolean(props.user?.admin);
      const parts: Node[] = [];

      if (view !== 'user' && !props.collapsed) {
        if (avatar) {
          avatar.update(avatarProps());
        } else {
          avatar = avatarElement(avatarProps());
          avatarBox.append(avatar.img);
        }
        parts.push(avatarBox);
      }
      drawUser(admin);
      drawTime();
      parts.push(user, time);
      if ((props.level ?? 0) > 0 && view === 'main') {
        parentLink.href = commentAddress(data, data.pid);
        parts.push(parentLink);
      }
      if (props.isUserBanned && view !== 'user') {
        parts.push(blocked);
      }
      if (admin && !props.isUserBanned && data.delete) {
        parts.push(deleted);
      }
      // the buttons and the score are blocks, which a span may not hold
      const votesRoot = votes.place(view !== 'pinned');
      if (votesRoot) {
        parts.push(votesRoot);
      }
      placeChildren(info, parts);
      placeChildren(root, held ? [info, pending] : [info]);

      setAttributes(user, {
        itemprop: described && 'author',
        itemscope: described,
        itemtype: described && SCHEMA_PERSON,
      });
      setAttributes(username, { itemprop: described && 'name' });
      setAttributes(time, { itemprop: described && 'url' });
      setAttributes(timeText, { itemprop: described && timeText.hasAttribute('datetime') && 'dateCreated' });
    },
    /** stops the votes; an update after it draws them again */
    destroy: votes.destroy,
  };
}

/** the address of a comment on the page it was left on */
export function commentAddress(comment: CommentProps['data'], id: string) {
  return `${comment.locator.url}#${COMMENT_NODE_CLASSNAME_PREFIX}${id}`;
}

export function localDatetime(date: Date) {
  return intl.formatMessage(messages.commentTime, {
    day: intl.formatDate(date),
    time: intl.formatTime(date),
  }) as string;
}

const messages = defineMessages({
  toggleVerification: { id: 'comment.toggle-verification', defaultMessage: 'Toggle verification' },
  verifiedUser: { id: 'comment.verified-user', defaultMessage: 'Verified user' },
  unverifiedUser: { id: 'comment.unverified-user', defaultMessage: 'Unverified user' },
  goToParent: { id: 'comment.go-to-parent', defaultMessage: 'Go to parent comment' },
  commentTime: { id: 'comment.time', defaultMessage: '{day} at {time}' },
  paidPatreon: { id: 'comment.paid-patreon', defaultMessage: 'Patreon Paid Subscriber' },
  blockedUser: { id: 'comment.blocked-user', defaultMessage: 'Blocked' },
  deletedBadge: { id: 'comment.deleted-badge', defaultMessage: 'Deleted' },
  pendingApproval: { id: 'comment.pending-approval', defaultMessage: 'Comment pending approval' },
});
