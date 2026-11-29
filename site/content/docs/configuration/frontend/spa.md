---
title: API for Single-Page Application
---

Load the widget script once, in your `index.html`, after a global `remark_config` with `site_id`. The script reads the global while it loads, taking `host` from it (without `host` it uses the server's `REMARK_URL`), and `createInstance` needs `remark_config.site_id`, so the global has to be there even when each instance gets its own configuration:

```html
<script>
  var remark_config = {
    host: 'https://demo.remark42.com', // your Remark42 host
    site_id: 'remark', // your site ID
  }
</script>
<script defer type="module" src="https://demo.remark42.com/web/embed.mjs"></script>
```

The examples below are written as Vue class components (`vue-property-decorator`); the same calls work in any framework.

Create the instance when the element for the widget has appeared, usually in `mounted` or `componentDidMount` of the SPA lifecycle: `createInstance` puts the widget into the element passed as `node` or, without it, into the element with `id="remark42"`. A second `createInstance` into the same element for another `url` replaces the widget there with one for that page, and a call with the same configuration returns the handle the first one gave. Destroying the previous instance first works as well. Set `url` to the current route on every call: `createInstance` writes the resolved `url` into the object it is given, the global `remark_config` included when the script creates the first instance, so a copied or reused configuration keeps the first page's address.

`createInstance` returns an object with `destroy()`, which removes the widget, and `changeTheme(theme)`, which changes the theme of that widget. It throws when `node` is given but is not a DOM element, when neither `node` nor a `remark42` element is there to mount into, or when the global `remark_config` or its `site_id` is missing. `node` is read from the object passed to `createInstance`, while `host` and the `site_id` check use the global `window.remark_config`.

```ts
  initRemark42() {
    if (window.REMARK42) {
      if (this.remark42Instance) {
        this.remark42Instance.destroy()
      }

      this.remark42Instance = window.REMARK42.createInstance({
        ...window.remark_config, // see https://remark42.com/docs/configuration/frontend/
        node: this.$refs.remark42 as HTMLElement,
        url: window.location.origin + window.location.pathname,
      })
    }
  }

  mounted() {
    if (window.REMARK42) {
      this.initRemark42()
    } else {
      window.addEventListener('REMARK42::ready', () => {
        this.initRemark42()
      })
    }
  }
```

The script dispatches `REMARK42::ready` when it initialises, even on a page without the `remark42` element, so it can be loaded on a route without comments and `REMARK42.createInstance` called when a route with comments opens. On such a page the script mounts nothing by itself and logs no error.

- Ensure that this is called every time route changes

```ts
  @Watch('$route.path')
  onRouteChange() {
    this.initRemark42()
  }
```

- And, destroyed before routeLeave

```ts
  beforeRouteLeave() {
    if (this.remark42Instance) {
      this.remark42Instance.destroy()
    }
  }
```

## Several widgets on one page

A page can hold several comment widgets, each for a thread of its own, for example an index page that shows a few posts with their comments. Mount every widget with `createInstance`, each into an element of its own and with a `url` of its own:

```html
<div class="comments" data-url="https://example.com/posts/first/"></div>
<div class="comments" data-url="https://example.com/posts/second/"></div>
<script>
  function mountComments() {
    document.querySelectorAll('.comments').forEach(function (node) {
      window.REMARK42.createInstance(Object.assign({}, window.remark_config, { node: node, url: node.dataset.url }))
    })
  }

  if (window.REMARK42) {
    mountComments()
  } else {
    window.addEventListener('REMARK42::ready', mountComments)
  }
</script>
```

- Every widget needs an element of its own. Widgets in different elements are independent, whatever their `url` and `site_id`.
- Up to about 20 widgets load at once for one reader. Each widget makes the same few requests to the server as it loads, and past that number the server's rate limits refuse some of them.
- A call into an element that already holds a widget returns that widget's handle when the configuration is the same, and replaces the widget when the `url`, the `site_id` or another setting differs. A page that adds widgets later, such as one that loads more posts, can call it for every element again.
- Leave out the element with the id `remark42`, and keep `node` out of the global `remark_config`, as the example does. With either of them, the script mounts a widget by itself as it loads, for `remark_config.url` or the page's address, and the first `createInstance` into another element replaces that widget.
- `window.REMARK42.changeTheme` and `window.REMARK42.destroy` act on every widget on the page, so a dark-mode switch needs one call. For one widget, use the handle its call returned: its `destroy()` and `changeTheme(theme)` act on that widget, and a handle whose widget was replaced or destroyed does nothing. A handle's `changeTheme` also sets `window.remark_config.theme`, so a later call that copies `remark_config`, as the example above does, mounts its widget in that theme, or switches an already mounted widget to it. `window.REMARK42.destroy` also removes both page-wide methods, and the next `createInstance` brings them back.
- Signing out in one widget signs the others out without a reload, and a sign-in shows in the others wherever they share the session cookie. A link to a comment (`#remark42__comment-<id>`) is followed by the widget whose thread holds that comment.
