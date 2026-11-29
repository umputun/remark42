/**
 * The widget's i18n, over the message formatting in intl-message.ts.
 *
 * `tasks/extract-messages.ts` finds messages by their `id` and `defaultMessage` pairs, not by the
 * names of the functions they are passed to, so those names can change. A caller that runs
 * without a bundler imports `defineMessages` from the formatter itself.
 */

export { createIntl, defineMessages } from './intl-message';
export type { IntlShape, MessageDescriptor, MessageValues, RichPart } from './intl-message';
