// What the widget's modules read from the browser as they load: the page's address, the config the
// host page set, and localStorage. A `*.unit.test.ts` that imports such a module imports this
// first, since modules are evaluated in the order they are imported, so plain node can load them.

const stored = new Map<string, string>();

Object.assign(globalThis, {
  window: {
    remark_config: { host: 'https://remark42.example.com', site_id: 'remark' },
    location: {
      search: '?site_id=remark',
      protocol: 'https:',
      host: 'remark42.example.com',
      origin: 'https://remark42.example.com',
    },
  },
  localStorage: {
    getItem: (key: string) => stored.get(key) ?? null,
    setItem: (key: string, value: string) => stored.set(key, String(value)),
    removeItem: (key: string) => stored.delete(key),
  },
});
