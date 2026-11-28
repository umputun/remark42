/**
 * The comment form drawn with the props a page gives it, and with what the page takes from the
 * store for it, for tests of the form alone.
 */

import type { IntlShape } from 'common/intl';
import type { Image, Theme, User } from 'common/types';
import type { Drawing } from 'tests/utils';
import { testSignInDeps } from 'tests/auth';
import { emailArgs, telegramArgs } from 'tests/subscriptions';
import { mountCommentForm } from 'components/comment-form/comment-form-element.js';
import { nextTextareaId } from 'components/comment-form/form-deps';
import { loadEmoji } from 'components/comment-form/emoji-data';

/** what the page gives a form */
export type FormProps = {
  id: string;
  user: User | null;
  errorMessage?: string;
  value?: string;
  mix?: string | string[];
  mode?: 'main' | 'edit' | 'reply';
  isReply?: boolean;
  theme: Theme;
  autofocus?: boolean;
  onSubmit(text: string, pageTitle: string): Promise<void>;
  getPreview(text: string): Promise<string>;
  onCancel?(): void;
  uploadImage?(image: File): Promise<Image>;
  /** the locale of the form's own text; the test's locale when not given */
  intl?: IntlShape;
};

function formArgs(props: FormProps, drawing: Drawing, textareaId: string) {
  const theme = drawing.store.getState().theme!;
  const formProps: Parameters<typeof mountCommentForm>[1] = {
    id: props.id,
    textareaId,
    user: props.user,
    errorMessage: props.errorMessage,
    value: props.value,
    mix: props.mix,
    mode: props.mode,
    isReply: props.isReply,
    theme: props.theme,
    autofocus: props.autofocus,
  };
  const deps: Parameters<typeof mountCommentForm>[2] = {
    intl: props.intl ?? drawing.intl,
    onSubmit: (text, pageTitle) => props.onSubmit(text, pageTitle),
    getPreview: (text) => props.getPreview(text),
    onCancel: props.onCancel && (() => props.onCancel?.()),
    uploadImage: props.uploadImage && ((image) => props.uploadImage!(image)),
    loadEmoji: () => loadEmoji(),
    theme,
    signIn: testSignInDeps(drawing),
    rss: { props: { userId: props.user?.id ?? null, theme }, intl: drawing.intl },
    email: emailArgs(drawing),
    telegram: telegramArgs(drawing),
  };
  return [formProps, deps] as const;
}

/**
 * The form in a div of its own, with a field id taken as it appears. `update` gives it the
 * props of a page that draws again.
 */
export function drawForm(props: FormProps) {
  return (root: HTMLElement, drawing: Drawing) => {
    const textareaId = nextTextareaId();
    const form = mountCommentForm(
      root.appendChild(document.createElement('div')),
      ...formArgs(props, drawing, textareaId)
    );
    return {
      update(next: FormProps) {
        form.update(...formArgs(next, drawing, textareaId));
      },
      destroy() {
        form.destroy();
      },
    };
  };
}
