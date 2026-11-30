/**
 * The widget's i18n, over the message formatting in intl-message.ts.
 *
 * `tasks/extract-messages.ts` finds messages by their `id` and `defaultMessage` pairs, not by the
 * names of the functions they are passed to, so those names can change. A caller that runs
 * without a bundler imports `defineMessages` from the formatter itself.
 */

import { createIntl } from './intl-message';
import type { IntlShape } from './intl-message';

export { createIntl, defineMessages } from './intl-message';
export type { IntlShape, MessageDescriptor, MessageValues, RichPart } from './intl-message';

/**
 * The widget's messages in the page's locale. `remark.ts` sets it once, before anything is drawn,
 * and the locale stays for the life of the page, so the parts read it whenever they draw and none
 * keeps a copy of its own. Read it where it is used, never at the top of a module: a module is
 * evaluated before the locale is set.
 */
export let intl: IntlShape = createIntl('en', {});

/** Sets the locale and the messages the widget is drawn in. */
export function setIntl(locale: string, messages: Record<string, string>): void {
  intl = createIntl(locale, messages);
}
