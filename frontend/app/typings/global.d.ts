import type { Sorting, ThemeSetting } from '../common/types.ts';

type RemarkConfig = {
  // URL of Remark42 server including the scheme, same as REMARK_URL in backend config, e.g. "https://demo.remark42.com".
  // Without it the widget uses the REMARK_URL of the server that served the script.
  host?: string;
  // The SITE that you passed to Remark42 instance on start of backend.
  site_id: string;
  // Optional, 'window.location.origin + window.location.pathname' by default.
  // URL to the page with comments, it is used as unique identifier for comments thread
  //
  // Note that if you use query parameters as significant part of URL(the one that actually changes content on page)
  // you will have to configure URL manually to keep query params, as 'window.location.origin + window.location.pathname'
  // doesn't contain query params and hash. For example, default URL for 'https://example.com/example-post?id=1#hash'
  // would be 'https://example.com/example-post'. Everything from '#' on is dropped, also from a url set here.
  url?: string;
  // Optional, ['embed'] by default. The widgets to load on the page; read by the loader snippet from the
  // docs, which loads web/<name>.mjs for each, and not by the widget itself.
  components?: ('embed' | 'last-comments' | 'counter')[];
  // Optional, the DOM element to mount the widget into, e.g. a ref of a single-page application component.
  // The element with the id 'remark42' is used when it is not set. It is read by the embed script only
  // and never passed on to the widget.
  node?: HTMLElement;
  // Optional. Initial number of top-level comments shown on any device; "show more" adds 10 more of the
  // loaded ones, and once all are shown it loads the next page. Anything but a positive whole number,
  // 0 included, counts as unset.
  // When unset, mobile shows 10 at first and desktop shows every loaded comment.
  max_shown_comments?: number;
  // Optional, '15' by default. Maximum number of comments in the last comments widget.
  max_last_comments?: number;
  // Optional, '-active' by default. Comment order for a reader who has not picked one in the sort picker.
  default_sort?: Sorting;
  // Optional, 'light', 'dark' or 'auto', 'light' by default. Changes UI theme; 'auto' follows the
  // visitor's system preference (prefers-color-scheme) and switches along with it.
  theme?: ThemeSetting;
  // Optional, 'document.title' by default. Title for current comments page.
  page_title?: string;
  // Optional, 'en' by default. Interface localization.
  locale?: string;
  // Optional, 'true' by default. Shows the email subscription control when email notifications for users are
  // enabled on the backend; 'false' hides it from readers and does not affect admin notifications.
  show_email_subscription?: boolean;
  // Optional, 'true' by default. Shows the Telegram subscription control when Telegram notifications for users
  // are enabled on the backend; 'false' hides it from readers and does not affect admin notifications.
  show_telegram_subscription?: boolean;
  // Optional, 'true' by default. Offers a registered reader with no email or Telegram subscription to subscribe
  // to replies, in a box under the comment they have just posted; 'false' turns the box off and leaves the
  // subscription controls under the comment form as they are.
  show_subscription_offer?: boolean;
  // Optional, 'true' by default. Enables RSS subscription feature in interface.
  show_rss_subscription?: boolean;
  // Optional, 'false' by default. Shows the website of a user in their profile, and lets signed-in readers
  // set their own there, anonymous ones excepted.
  show_user_website?: boolean;
  // Optional, 'false' by default. Simplifies the comment form, hiding the formatting toolbar and the
  // preview button; 'false' does not disable SIMPLE_VIEW enabled on the backend.
  simple_view?: boolean;
  // Optional, 'false' by default. Hides footer with signature and links to Remark42.
  no_footer?: boolean;
  // Optional, 'false' by default. Uses inline confirmation dialogs instead of window.confirm().
  // This fixes issues on iOS Safari where window.confirm() is blocked inside iframes.
  inline_confirm?: boolean;
  // Optional. Overrides CSS custom properties on the widget's own document, e.g.
  // { '--primary-color': '0, 100, 200', '--font-family': 'Georgia' }. Only properties the widget's
  // own stylesheets already declare have any effect. Read once at load time (via the iframe's
  // `window.name`), so it is not a runtime API - changing it after the widget has mounted has no
  // effect without a reload. See the frontend configuration docs.
  custom_properties?: Record<string, string>;
  // Optional. CSS custom properties for the dark theme only, e.g. { '--primary-color': '0, 150, 255' }.
  // A key set here wins over the same key in `custom_properties` while the widget is dark; in the
  // light theme `custom_properties` alone applies. Read once at load time, like `custom_properties`.
  custom_properties_dark?: Record<string, string>;
  // @deprecated use `custom_properties` instead. The historical name from when this was
  // presumed colors-only; it never actually was, and is merged with `custom_properties` if both
  // are set (which wins on a key they share).
  __colors__?: Record<string, string>;
};

declare global {
  interface Window {
    remark_config: RemarkConfig;
    // the host page's title as the embed script last posted it, kept by iframe.html in the
    // widget document and out of remark_config, which the iframe URL fills
    remark42HostPageTitle?: string;
    REMARK42: {
      changeTheme?: (theme: ThemeSetting) => void;
      destroy?: () => void;
      createInstance: (remark_config: RemarkConfig) =>
        | {
          changeTheme(theme: ThemeSetting): void;
          destroy(): void;
        }
        | undefined;
    };
  }
}
