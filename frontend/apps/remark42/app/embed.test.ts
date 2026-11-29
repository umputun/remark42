const MARKER = 'data-remark42-iframe';
const MARKED = `iframe[${MARKER}]`;

async function mount(placeholder = '') {
  document.body.innerHTML = `<div id="remark42">${placeholder}</div>`;
  jest.resetModules();
  await import('./embed');

  return document.getElementById('remark42')!;
}

describe('embed', () => {
  beforeEach(() => {
    jest.useFakeTimers();
  });

  afterEach(() => {
    jest.useRealTimers();
    document.body.innerHTML = '';
  });

  it('creates its iframe rather than adopting an element placeholder', async () => {
    const root = await mount('<noscript>Please enable JavaScript to view the comments.</noscript>');

    expect(root.querySelectorAll(MARKED)).toHaveLength(1);
  });

  it('creates its iframe rather than adopting an unmarked one', async () => {
    const root = await mount('<iframe title="placeholder"></iframe>');

    expect(root.querySelectorAll('iframe')).toHaveLength(2);
    expect(root.querySelectorAll(MARKED)).toHaveLength(1);
  });

  it('creates its iframe rather than adopting a marked one further down the tree', async () => {
    const root = await mount(`<div><iframe ${MARKER}></iframe></div>`);

    expect(root.querySelectorAll('iframe')).toHaveLength(2);
    expect(root.querySelectorAll(`:scope > ${MARKED}`)).toHaveLength(1);
  });

  it('dispatches REMARK42::ready, and throws nothing, on a page without an element to mount into', async () => {
    // a single-page site loads the script on a route without comments and waits for the event to
    // call createInstance once a route with the node is shown
    document.body.innerHTML = '';
    jest.resetModules();
    // earlier tests leave createInstance on the shared window; the listener must find this import's own
    Reflect.deleteProperty(window, 'REMARK42');
    const ready = jest.fn(() => typeof window.REMARK42?.createInstance);
    window.addEventListener('REMARK42::ready', ready);

    await expect(import('./embed')).resolves.toBeDefined();

    window.removeEventListener('REMARK42::ready', ready);
    expect(ready).toHaveBeenCalledTimes(1);
    expect(ready).toHaveReturnedWith('function');
    expect(document.querySelectorAll('iframe')).toHaveLength(0);

    // and the page mounts the widget itself once it has an element for it
    const node = document.createElement('div');
    document.body.appendChild(node);
    window.REMARK42.createInstance({ ...window.remark_config, node });
    expect(node.querySelectorAll(`:scope > ${MARKED}`)).toHaveLength(1);
    window.REMARK42.destroy!();
  });

  it('still reports a missing element to a createInstance call', async () => {
    await mount();
    document.body.innerHTML = '';

    expect(() => window.REMARK42.createInstance({ ...window.remark_config })).toThrow(
      "Remark42: Can't find root node."
    );
  });

  // a page as the tagged releases set it up: the element with the default id, the global config
  // and the page-wide methods
  it('mounts into the element with the default id as it loads, for the page-wide methods', async () => {
    const root = await mount();
    const iframe = root.querySelector<HTMLIFrameElement>(MARKED)!;
    const posted = jest.spyOn(iframe.contentWindow!, 'postMessage');

    window.REMARK42.changeTheme!('dark');
    expect(posted).toHaveBeenCalledWith({ theme: 'dark' }, '*');

    window.REMARK42.destroy!();
    expect(root.querySelectorAll('iframe')).toHaveLength(0);
    expect(window.REMARK42.destroy).toBeUndefined();
    delete window.remark_config.theme;
  });

  it('posts the whole title when one of its text nodes changes', async () => {
    const title = document.createElement('title');
    const badge = document.createTextNode(' (3)');
    title.append(document.createTextNode('Inbox'), badge);
    document.head.appendChild(title);
    try {
      const root = await mount();
      const posted = jest.spyOn(root.querySelector<HTMLIFrameElement>(MARKED)!.contentWindow!, 'postMessage');

      badge.data = '';
      // the observer reports in a microtask; jest's fake timers leave promise jobs alone
      await Promise.resolve();

      expect(posted).toHaveBeenCalledWith({ title: 'Inbox' }, '*');
      window.REMARK42.destroy!();
    } finally {
      title.remove();
    }
  });

  it('reuses its own iframe on a second createInstance', async () => {
    const root = await mount();
    const first = root.querySelector(MARKED);

    window.REMARK42.createInstance(window.remark_config);

    expect(root.querySelectorAll('iframe')).toHaveLength(1);
    expect(root.querySelector(MARKED)).toBe(first);
  });

  it('does not stack listeners when createInstance is called again', async () => {
    const root = await mount();
    const iframe = root.querySelector<HTMLIFrameElement>(MARKED)!;

    // the second call reuses the iframe rather than building one, so without a teardown the first
    // call's handlers stay attached and both react to every message
    window.REMARK42.createInstance(window.remark_config);
    window.REMARK42.createInstance(window.remark_config);

    let resizes = 0;
    Object.defineProperty(iframe.style, 'height', {
      set() {
        resizes += 1;
      },
      get: () => '',
      configurable: true,
    });

    window.dispatchEvent(new MessageEvent('message', { data: { height: 500 }, source: iframe.contentWindow }));

    expect(resizes).toBe(1);
  });

  it('detaches every listener on destroy, however many instances were created', async () => {
    const root = await mount();
    const iframe = root.querySelector<HTMLIFrameElement>(MARKED)!;

    window.REMARK42.createInstance(window.remark_config);
    window.REMARK42.destroy!();

    let resized = false;
    Object.defineProperty(iframe.style, 'height', {
      set() {
        resized = true;
      },
      get: () => '',
      configurable: true,
    });

    window.dispatchEvent(new MessageEvent('message', { data: { height: 500 }, source: iframe.contentWindow }));

    expect(resized).toBe(false);
  });

  it('takes an open profile away on destroy, with the widget its sign-out is addressed to', async () => {
    const root = await mount();
    const iframe = root.querySelector<HTMLIFrameElement>(MARKED)!;

    window.dispatchEvent(
      new MessageEvent('message', { data: { profile: { token: 'token' } }, source: iframe.contentWindow })
    );
    expect(document.querySelectorAll('iframe')).toHaveLength(2);
    expect(document.body.style.overflow).toBe('hidden');
    // the dimmed layer over the whole page that the profile's frame sits in
    const overlay = document.querySelector('iframe[src*="page=profile"]')!.parentElement!;
    expect(overlay.style.display).toBe('block');

    window.REMARK42.destroy!();

    expect(document.querySelectorAll('iframe')).toHaveLength(0);
    expect(overlay.style.display).toBe('none');
    expect(document.body.style.overflow).toBe('');
  });

  it('resizes for its own iframe', async () => {
    const root = await mount();
    const iframe = root.querySelector<HTMLIFrameElement>(MARKED)!;

    window.dispatchEvent(new MessageEvent('message', { data: { height: 500 }, source: iframe.contentWindow }));

    expect(iframe.style.height).toBe('500px');
  });

  it('scrolls to a comment only after a frame is drawn at the height sent with it', async () => {
    const root = await mount();
    const iframe = root.querySelector<HTMLIFrameElement>(MARKED)!;
    const scrollTo = jest.spyOn(window, 'scrollTo').mockImplementation(() => undefined);
    jest.spyOn(iframe, 'getBoundingClientRect').mockReturnValue({ top: 150 } as DOMRect);

    // scrolling in the frame that applies the height counts the page footer as shifted when the
    // scroll brings it into view, which it does for a comment near the end of the thread
    window.dispatchEvent(new MessageEvent('message', { data: { height: 5000 }, source: iframe.contentWindow }));
    window.dispatchEvent(new MessageEvent('message', { data: { scrollTo: 700 }, source: iframe.contentWindow }));

    expect(iframe.style.height).toBe('5000px');
    expect(scrollTo).not.toHaveBeenCalled();

    jest.advanceTimersToNextFrame();
    expect(scrollTo).not.toHaveBeenCalled();

    jest.advanceTimersToNextFrame();
    // the position is within the iframe, so the page adds where the iframe is
    expect(scrollTo).toHaveBeenCalledTimes(1);
    expect(scrollTo).toHaveBeenCalledWith(0, 850);

    scrollTo.mockRestore();
  });

  it('ignores a message with no source after the host page removed the widget', async () => {
    const root = await mount();
    const iframe = root.querySelector<HTMLIFrameElement>(MARKED)!;
    const scrollTo = jest.spyOn(window, 'scrollTo').mockImplementation(() => undefined);
    iframe.style.height = '100px';

    // a host page that drops the root without destroy() leaves the listener attached, and a frame
    // removed right after posting delivers a message with no source. Browsers give an iframe
    // outside the page no contentWindow; jsdom keeps it, so it is taken away here
    root.remove();
    Object.defineProperty(iframe, 'contentWindow', { value: null });

    window.dispatchEvent(
      new MessageEvent('message', {
        data: { height: 9000, scrollTo: 5000, profile: { id: 'anyone', name: 'any text' } },
        source: null,
      })
    );
    jest.advanceTimersToNextFrame();
    jest.advanceTimersToNextFrame();

    expect(iframe.style.height).toBe('100px');
    expect(scrollTo).not.toHaveBeenCalled();
    expect(document.querySelectorAll('iframe')).toHaveLength(0);

    scrollTo.mockRestore();
  });

  it('drops a scroll still waiting for its frames when the widget is destroyed', async () => {
    const root = await mount();
    const iframe = root.querySelector<HTMLIFrameElement>(MARKED)!;
    const scrollTo = jest.spyOn(window, 'scrollTo').mockImplementation(() => undefined);

    window.dispatchEvent(new MessageEvent('message', { data: { scrollTo: 700 }, source: iframe.contentWindow }));
    window.REMARK42.destroy!();
    jest.advanceTimersByTime(100);

    expect(scrollTo).not.toHaveBeenCalled();

    scrollTo.mockRestore();
  });

  it('scrolls to a comment at once in a hidden tab, which draws no frames', async () => {
    const root = await mount();
    const iframe = root.querySelector<HTMLIFrameElement>(MARKED)!;
    const scrollTo = jest.spyOn(window, 'scrollTo').mockImplementation(() => undefined);
    const visibility = jest.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden');

    window.dispatchEvent(new MessageEvent('message', { data: { scrollTo: 700 }, source: iframe.contentWindow }));

    expect(scrollTo).toHaveBeenCalledTimes(1);

    visibility.mockRestore();
    scrollTo.mockRestore();
  });

  it('ignores a message from a frame it does not own', async () => {
    const root = await mount();
    const iframe = root.querySelector<HTMLIFrameElement>(MARKED)!;
    iframe.style.height = '100px';

    // every frame on a page can reach window.parent, an advertisement among them, and the handler
    // resizes the widget, scrolls the page and opens the profile overlay
    const foreign = document.createElement('iframe');
    document.body.appendChild(foreign);
    const scrollTo = jest.spyOn(window, 'scrollTo').mockImplementation(() => undefined);

    window.dispatchEvent(
      new MessageEvent('message', {
        data: { height: 9000, scrollTo: 5000, profile: { id: 'anyone' } },
        source: foreign.contentWindow,
      })
    );

    // the page scrolls a couple of frames after the message, so let those pass before looking
    jest.advanceTimersByTime(100);

    expect(iframe.style.height).toBe('100px');
    expect(scrollTo).not.toHaveBeenCalled();
    expect(document.querySelectorAll('iframe')).toHaveLength(2);

    scrollTo.mockRestore();
  });

  describe('node', () => {
    afterEach(() => {
      delete window.remark_config.node;
    });

    it('mounts into the given element instead of the one with the default id', async () => {
      await mount();
      const node = document.createElement('div');
      document.body.appendChild(node);

      window.REMARK42.createInstance({ ...window.remark_config, node });

      expect(node.querySelectorAll(`:scope > ${MARKED}`)).toHaveLength(1);
    });

    it('does not need the element with the default id', async () => {
      document.body.innerHTML = '<section id="spa"></section>';
      const node = document.getElementById('spa')!;
      window.remark_config.node = node;
      jest.resetModules();
      await import('./embed');

      expect(node.querySelectorAll(`:scope > ${MARKED}`)).toHaveLength(1);
    });

    it('keeps the element out of the iframe URL', async () => {
      const root = await mount();
      const node = document.createElement('div');
      document.body.appendChild(node);

      window.REMARK42.createInstance({ ...window.remark_config, node });

      const src = new URL(node.querySelector(MARKED)!.getAttribute('src')!);

      expect(src.searchParams.get('site_id')).toBe('remark');
      expect(src.searchParams.has('node')).toBe(false);
      expect(root.querySelectorAll(MARKED)).toHaveLength(0);
    });

    // the script mounts into the element with the default id as it loads, and an application then
    // mounting into its own element has no instance of that first mount to destroy
    it('moves the widget out of the element it was in when given another one', async () => {
      const root = await mount();
      const node = document.createElement('div');
      document.body.appendChild(node);

      window.REMARK42.createInstance({ ...window.remark_config, node });

      expect(root.querySelectorAll(MARKED)).toHaveLength(0);
      expect(document.querySelectorAll(MARKED)).toHaveLength(1);
      expect(node.querySelectorAll(`:scope > ${MARKED}`)).toHaveLength(1);

      // and back: the element with the default id gets a widget again once node is left out
      window.REMARK42.destroy!();
      window.REMARK42.createInstance({ ...window.remark_config });
      expect(document.querySelectorAll(MARKED)).toHaveLength(1);
      expect(root.querySelectorAll(`:scope > ${MARKED}`)).toHaveLength(1);
    });

    it('rejects a value that is not an element', async () => {
      await mount();

      expect(() =>
        window.REMARK42.createInstance({ ...window.remark_config, node: '#remark42' as unknown as HTMLElement })
      ).toThrow('Remark42: `node` must be a DOM element.');
    });

    it('falls back to the default id when no element is given', async () => {
      const root = await mount();
      root.querySelector(MARKED)!.remove();

      window.REMARK42.createInstance({ ...window.remark_config, node: undefined });

      expect(root.querySelectorAll(`:scope > ${MARKED}`)).toHaveLength(1);
    });
  });

  describe('theme', () => {
    afterEach(() => {
      delete window.remark_config.theme;
    });

    it('posts the current theme once the frame reports inited', async () => {
      const root = await mount();
      const iframe = root.querySelector<HTMLIFrameElement>(MARKED)!;

      // made while the document is still loading, so the message it posts reaches no listener
      window.REMARK42.changeTheme!('dark');
      const postMessage = jest.spyOn(iframe.contentWindow!, 'postMessage');

      window.dispatchEvent(new MessageEvent('message', { data: { inited: true }, source: iframe.contentWindow }));

      expect(postMessage).toHaveBeenCalledWith({ theme: 'dark' }, '*');
    });

    it('posts no theme on inited when none was set', async () => {
      const root = await mount();
      const iframe = root.querySelector<HTMLIFrameElement>(MARKED)!;
      const postMessage = jest.spyOn(iframe.contentWindow!, 'postMessage');

      window.dispatchEvent(new MessageEvent('message', { data: { inited: true }, source: iframe.contentWindow }));

      expect(postMessage).not.toHaveBeenCalledWith(expect.objectContaining({ theme: expect.anything() }), '*');
    });

    describe('auto', () => {
      let systemDark = false;
      const schemeListeners = new Set<() => void>();

      function setSystemScheme(dark: boolean) {
        systemDark = dark;
        schemeListeners.forEach((listener) => listener());
      }

      beforeEach(() => {
        systemDark = false;
        schemeListeners.clear();
        window.matchMedia = jest.fn((query: string) => ({
          media: query,
          get matches() {
            return query === '(prefers-color-scheme: dark)' && systemDark;
          },
          addEventListener: (_: string, listener: () => void) => schemeListeners.add(listener),
          removeEventListener: (_: string, listener: () => void) => schemeListeners.delete(listener),
        })) as unknown as typeof window.matchMedia;
      });

      afterEach(() => {
        // jsdom has no matchMedia of its own
        delete (window as Partial<Window>).matchMedia;
      });

      it('builds the iframe in the theme the system prefers', async () => {
        window.remark_config.theme = 'auto';
        systemDark = true;
        const root = await mount();
        const iframe = root.querySelector<HTMLIFrameElement>(MARKED)!;

        expect(new URL(iframe.src).searchParams.get('theme')).toBe('dark');
        expect(iframe.style.colorScheme).toBe('dark');
        // the host page's config keeps the setting, so the widget goes on following the system
        expect(window.remark_config.theme).toBe('auto');
      });

      it('posts the resolved theme once the frame reports inited', async () => {
        window.remark_config.theme = 'auto';
        systemDark = true;
        const root = await mount();
        const iframe = root.querySelector<HTMLIFrameElement>(MARKED)!;
        const postMessage = jest.spyOn(iframe.contentWindow!, 'postMessage');

        window.dispatchEvent(new MessageEvent('message', { data: { inited: true }, source: iframe.contentWindow }));

        expect(postMessage).toHaveBeenCalledWith({ theme: 'dark' }, '*');
      });

      it('switches along with the system preference', async () => {
        window.remark_config.theme = 'auto';
        const root = await mount();
        const iframe = root.querySelector<HTMLIFrameElement>(MARKED)!;
        const postMessage = jest.spyOn(iframe.contentWindow!, 'postMessage');

        setSystemScheme(true);

        expect(iframe.style.colorScheme).toBe('dark');
        expect(postMessage).toHaveBeenLastCalledWith({ theme: 'dark' }, '*');

        setSystemScheme(false);

        expect(iframe.style.colorScheme).toBe('light');
        expect(postMessage).toHaveBeenLastCalledWith({ theme: 'light' }, '*');
      });

      it('starts following the system preference on changeTheme', async () => {
        window.remark_config.theme = 'light';
        systemDark = true;
        const root = await mount();
        const iframe = root.querySelector<HTMLIFrameElement>(MARKED)!;
        const postMessage = jest.spyOn(iframe.contentWindow!, 'postMessage');

        window.REMARK42.changeTheme!('auto');

        expect(iframe.style.colorScheme).toBe('dark');
        expect(postMessage).toHaveBeenLastCalledWith({ theme: 'dark' }, '*');

        setSystemScheme(false);

        expect(postMessage).toHaveBeenLastCalledWith({ theme: 'light' }, '*');
      });

      it('stops following the system preference once a fixed theme is set', async () => {
        window.remark_config.theme = 'auto';
        const root = await mount();
        const iframe = root.querySelector<HTMLIFrameElement>(MARKED)!;

        window.REMARK42.changeTheme!('light');
        const postMessage = jest.spyOn(iframe.contentWindow!, 'postMessage');
        setSystemScheme(true);

        expect(iframe.style.colorScheme).toBe('light');
        expect(postMessage).not.toHaveBeenCalled();
      });

      it('opens the profile in the resolved theme', async () => {
        window.remark_config.theme = 'auto';
        systemDark = true;
        const root = await mount();
        const iframe = root.querySelector<HTMLIFrameElement>(MARKED)!;

        window.dispatchEvent(
          new MessageEvent('message', { data: { profile: { id: 'user' } }, source: iframe.contentWindow })
        );

        const profile = Array.from(document.querySelectorAll('iframe')).find((frame) => frame !== iframe)!;
        expect(new URL(profile.src).searchParams.get('theme')).toBe('dark');
      });

      it('stops listening to the system preference on destroy', async () => {
        window.remark_config.theme = 'auto';
        await mount();

        window.REMARK42.destroy!();

        expect(schemeListeners.size).toBe(0);
      });

      it('leaves a single listener when createInstance is called again', async () => {
        window.remark_config.theme = 'auto';
        await mount();

        window.REMARK42.createInstance(window.remark_config);

        expect(schemeListeners.size).toBe(1);
      });
    });
  });

  describe('several widgets', () => {
    // a widget for the thread at `url`, in an element of its own
    function widget(url: string) {
      const node = document.createElement('div');
      document.body.appendChild(node);
      const handle = window.REMARK42.createInstance({ ...window.remark_config, node, url })!;

      return { node, handle, iframe: node.querySelector<HTMLIFrameElement>(`:scope > ${MARKED}`)! };
    }

    function resize(iframe: HTMLIFrameElement, height: number) {
      window.dispatchEvent(new MessageEvent('message', { data: { height }, source: iframe.contentWindow }));
    }

    afterEach(() => {
      window.REMARK42.destroy?.();
    });

    it('adds a widget for another element and keeps the first one working', async () => {
      await mount();
      const first = widget('https://example.com/first');
      const second = widget('https://example.com/second');

      expect(document.querySelectorAll(MARKED)).toHaveLength(2);
      resize(first.iframe, 300);
      resize(second.iframe, 500);
      expect(first.iframe.style.height).toBe('300px');
      expect(second.iframe.style.height).toBe('500px');
    });

    // a single-page site that mounts into the same element on each route without destroy()
    it('replaces the widget of an element given again for another url with one for that url', async () => {
      await mount();
      const first = widget('https://example.com/first');
      const resized = jest.fn();
      Object.defineProperty(first.iframe.style, 'height', { set: resized, get: () => '', configurable: true });

      window.REMARK42.createInstance({ ...window.remark_config, node: first.node, url: 'https://example.com/next' });

      const iframes = first.node.querySelectorAll<HTMLIFrameElement>('iframe');
      expect(iframes).toHaveLength(1);
      expect(iframes[0]).not.toBe(first.iframe);
      expect(new URL(iframes[0].src).searchParams.get('url')).toBe('https://example.com/next');
      // the first widget's listeners went with it
      resize(first.iframe, 500);
      expect(resized).not.toHaveBeenCalled();
      resize(iframes[0], 400);
      expect(iframes[0].style.height).toBe('400px');
    });

    it('replaces the widget of an element given again for another site', async () => {
      await mount();
      const first = widget('https://example.com/post');

      window.REMARK42.createInstance({
        ...window.remark_config,
        site_id: 'other',
        node: first.node,
        url: 'https://example.com/post',
      });

      const iframes = first.node.querySelectorAll<HTMLIFrameElement>('iframe');
      expect(iframes).toHaveLength(1);
      expect(new URL(iframes[0].src).searchParams.get('site_id')).toBe('other');
    });

    it('returns the handle it gave before for the same widget asked for again', async () => {
      await mount();
      const first = widget('https://example.com/post');

      const again = window.REMARK42.createInstance({
        ...window.remark_config,
        node: first.node,
        url: 'https://example.com/post',
      });

      expect(again).toBe(first.handle);
      expect(first.node.querySelectorAll('iframe')).toHaveLength(1);
      expect(first.node.querySelector(MARKED)).toBe(first.iframe);
    });

    it('applies the theme a call for the same widget carries, without a new iframe', async () => {
      await mount();
      const first = widget('https://example.com/post');
      const posted = jest.spyOn(first.iframe.contentWindow!, 'postMessage');

      window.REMARK42.createInstance({
        ...window.remark_config,
        node: first.node,
        url: 'https://example.com/post',
        theme: 'dark',
      });

      expect(first.node.querySelector(MARKED)).toBe(first.iframe);
      expect(posted).toHaveBeenCalledWith({ theme: 'dark' }, '*');
      delete window.remark_config.theme;
    });

    it('leaves the current widget alone when a handle it replaced is used', async () => {
      await mount();
      const first = widget('https://example.com/first');
      const second = window.REMARK42.createInstance({
        ...window.remark_config,
        node: first.node,
        url: 'https://example.com/next',
      })!;
      const current = first.node.querySelector<HTMLIFrameElement>(MARKED)!;
      const posted = jest.spyOn(current.contentWindow!, 'postMessage');

      first.handle.changeTheme('dark');
      first.handle.destroy();

      expect(current.isConnected).toBe(true);
      expect(posted).not.toHaveBeenCalled();
      expect(window.remark_config.theme).toBeUndefined();
      // the element still knows its widget: the same call returns its handle
      expect(
        window.REMARK42.createInstance({ ...window.remark_config, node: first.node, url: 'https://example.com/next' })
      ).toBe(second);
      resize(current, 400);
      expect(current.style.height).toBe('400px');

      second.destroy();
      expect(current.isConnected).toBe(false);
      delete window.remark_config.theme;
    });

    it('leaves a later widget in the same element alone when a destroyed handle is used again', async () => {
      await mount();
      const first = widget('https://example.com/post');
      first.handle.destroy();
      const later = window.REMARK42.createInstance({
        ...window.remark_config,
        node: first.node,
        url: 'https://example.com/post',
      })!;
      const current = first.node.querySelector<HTMLIFrameElement>(MARKED)!;

      first.handle.destroy();

      expect(current.isConnected).toBe(true);
      expect(
        window.REMARK42.createInstance({ ...window.remark_config, node: first.node, url: 'https://example.com/post' })
      ).toBe(later);
      later.destroy();
      expect(current.isConnected).toBe(false);
    });

    // a page that removes some posts and mounts the rest again with the same configuration
    it('detaches the widgets whose element left the page when another one is asked for again', async () => {
      await mount();
      const first = widget('https://example.com/first');
      const gone = widget('https://example.com/gone');
      gone.node.remove();
      const removed = jest.spyOn(window, 'removeEventListener');

      window.REMARK42.createInstance({ ...window.remark_config, node: first.node, url: 'https://example.com/first' });

      expect(removed).toHaveBeenCalledWith('message', expect.any(Function));
      removed.mockRestore();
      gone.handle.changeTheme('dark');
      expect(window.remark_config.theme).toBeUndefined();
    });

    // an application that takes the element off the page for a while and mounts it again there
    it('keeps the widget of an element asked for again while it is off the page', async () => {
      await mount();
      const first = widget('https://example.com/post');
      first.node.remove();

      const again = window.REMARK42.createInstance({
        ...window.remark_config,
        node: first.node,
        url: 'https://example.com/post',
      })!;
      document.body.appendChild(first.node);

      expect(again).toBe(first.handle);
      resize(first.iframe, 400);
      expect(first.iframe.style.height).toBe('400px');
      again.destroy();
      expect(first.iframe.isConnected).toBe(false);
    });

    // markup a page copied with the element, iframe included, that no widget of this script owns
    it('takes away an iframe of its own kind that no widget owns, so the element shows one widget', async () => {
      await mount();
      const node = document.createElement('div');
      node.innerHTML = `<iframe ${MARKER}></iframe>`;
      document.body.appendChild(node);
      const stray = node.querySelector('iframe')!;

      window.REMARK42.createInstance({ ...window.remark_config, node, url: 'https://example.com/post' });

      expect(stray.isConnected).toBe(false);
      expect(node.querySelectorAll(MARKED)).toHaveLength(1);
    });

    // a site's dark-mode switch calls the page-wide method once, whatever the number of widgets
    it('changes the theme of every widget through the page-wide changeTheme', async () => {
      await mount();
      const widgets = ['first', 'second', 'third'].map((name) => widget(`https://example.com/${name}`));
      const posted = widgets.map(({ iframe }) => jest.spyOn(iframe.contentWindow!, 'postMessage'));

      window.REMARK42.changeTheme!('dark');

      posted.forEach((spy) => expect(spy).toHaveBeenCalledWith({ theme: 'dark' }, '*'));
      delete window.remark_config.theme;
    });

    it('destroys every widget through the page-wide destroy', async () => {
      await mount();
      const widgets = ['first', 'second', 'third'].map((name) => widget(`https://example.com/${name}`));

      window.REMARK42.destroy!();

      widgets.forEach(({ node }) => expect(node.querySelectorAll('iframe')).toHaveLength(0));
      expect(window.REMARK42.destroy).toBeUndefined();
      expect(window.REMARK42.changeTheme).toBeUndefined();
    });

    // the last one created, which the page-wide methods used to act on alone
    it('keeps the page-wide methods working for the others when a handle destroys its widget', async () => {
      await mount();
      const [first, second, third] = ['first', 'second', 'third'].map((name) => widget(`https://example.com/${name}`));
      const posted = [first, second].map(({ iframe }) => jest.spyOn(iframe.contentWindow!, 'postMessage'));

      third.handle.destroy();

      expect(third.node.querySelectorAll('iframe')).toHaveLength(0);
      window.REMARK42.changeTheme!('dark');
      posted.forEach((spy) => expect(spy).toHaveBeenCalledWith({ theme: 'dark' }, '*'));
      window.REMARK42.destroy!();
      [first, second].forEach(({ node }) => expect(node.querySelectorAll('iframe')).toHaveLength(0));
      delete window.remark_config.theme;
    });

    it('leaves the others working when one is destroyed', async () => {
      await mount();
      const first = widget('https://example.com/first');
      const second = widget('https://example.com/second');

      first.handle.destroy();

      expect(first.node.querySelectorAll('iframe')).toHaveLength(0);
      resize(second.iframe, 500);
      expect(second.iframe.style.height).toBe('500px');
    });

    // the script mounts into the element with the default id as it loads, and a site that then
    // mounts into its own element has no instance of that first mount to destroy
    it('replaces the widget the script mounted by itself, whatever its url', async () => {
      const root = await mount();

      widget('https://example.com/elsewhere');

      expect(root.querySelectorAll(MARKED)).toHaveLength(0);
      expect(document.querySelectorAll(MARKED)).toHaveLength(1);
    });

    // the same url can be a different thread on another site, or the same one shown twice
    it('keeps a widget for the same url in another element, for another site too', async () => {
      await mount();
      const first = widget('https://example.com/news');
      const node = document.createElement('div');
      document.body.appendChild(node);
      window.REMARK42.createInstance({
        ...window.remark_config,
        site_id: 'other',
        node,
        url: 'https://example.com/news',
      });

      expect(document.querySelectorAll(MARKED)).toHaveLength(2);
      expect(first.node.querySelector(MARKED)).toBe(first.iframe);
      resize(first.iframe, 300);
      expect(first.iframe.style.height).toBe('300px');
      window.REMARK42.destroy!();
      first.handle.destroy();
    });

    // a single-page site that mounts into a new element on each route without destroy()
    it('detaches a widget whose element has left the page', async () => {
      await mount();
      const first = widget('https://example.com/first');
      first.node.remove();
      const removed = jest.spyOn(window, 'removeEventListener');

      widget('https://example.com/second');

      expect(removed).toHaveBeenCalledWith('message', expect.any(Function));
      removed.mockRestore();
    });

    it('keeps the profile another widget opened when one is destroyed, and closes it with its own', async () => {
      await mount();
      const first = widget('https://example.com/first');
      const second = widget('https://example.com/second');
      window.dispatchEvent(
        new MessageEvent('message', { data: { profile: { token: 'token' } }, source: second.iframe.contentWindow })
      );
      const profile = document.querySelector<HTMLIFrameElement>('iframe[src*="page=profile"]')!;

      first.handle.destroy();
      expect(profile.isConnected).toBe(true);

      second.handle.destroy();
      expect(profile.isConnected).toBe(false);
    });

    it('leaves the messages of the profile to the widget that opened it', async () => {
      await mount();
      const first = widget('https://example.com/first');
      const second = widget('https://example.com/second');
      window.dispatchEvent(
        new MessageEvent('message', { data: { profile: { token: 'token' } }, source: second.iframe.contentWindow })
      );
      const profile = document.querySelector<HTMLIFrameElement>('iframe[src*="page=profile"]')!;
      const toFirst = jest.spyOn(first.iframe.contentWindow!, 'postMessage');
      const toSecond = jest.spyOn(second.iframe.contentWindow!, 'postMessage');

      // the sign-out in the profile, which the widget it belongs to carries out
      window.dispatchEvent(
        new MessageEvent('message', { data: { profile: null, signout: true }, source: profile.contentWindow })
      );

      expect(toSecond).toHaveBeenCalledWith({ signout: true }, '*');
      expect(toFirst).not.toHaveBeenCalled();
    });

    it('hands the profile over to the widget that replaces the one that opened it', async () => {
      await mount();
      const first = widget('https://example.com/post');
      window.dispatchEvent(
        new MessageEvent('message', { data: { profile: { token: 'token' } }, source: first.iframe.contentWindow })
      );
      const profile = document.querySelector<HTMLIFrameElement>('iframe[src*="page=profile"]')!;

      const second = window.REMARK42.createInstance({
        ...window.remark_config,
        node: first.node,
        url: 'https://example.com/next',
      })!;
      second.destroy();

      expect(profile.isConnected).toBe(false);
    });

    it('leaves the widget of another element alone when an element is given again for its url', async () => {
      await mount();
      const first = widget('https://example.com/first');
      const second = widget('https://example.com/second');

      window.REMARK42.createInstance({ ...window.remark_config, node: first.node, url: 'https://example.com/second' });

      expect(second.node.querySelectorAll(`:scope > ${MARKED}`)).toHaveLength(1);
      expect(document.querySelectorAll(MARKED)).toHaveLength(2);
    });

    it('leaves the first widget working after the profile opened from the second one closes', async () => {
      await mount();
      const first = widget('https://example.com/first');
      const second = widget('https://example.com/second');
      window.dispatchEvent(
        new MessageEvent('message', { data: { profile: { token: 'token' } }, source: second.iframe.contentWindow })
      );
      const profile = document.querySelector<HTMLIFrameElement>('iframe[src*="page=profile"]')!;

      window.dispatchEvent(new MessageEvent('message', { data: { profile: null }, source: profile.contentWindow }));

      resize(first.iframe, 300);
      expect(first.iframe.style.height).toBe('300px');
    });
  });
});
