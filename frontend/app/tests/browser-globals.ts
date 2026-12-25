// What the widget's modules read from the browser as they load: the page's address, the config the
// host page set, and localStorage. A `*.unit.test.ts` that imports such a module imports this
// first, since modules are evaluated in the order they are imported, so they load outside a browser.

const stored = new Map<string, string>();
let full = false;

/** makes every write to localStorage throw from now on, as a full storage does; `false` lets them through again */
export function refuseStorage(refuse = true): void {
  full = refuse;
}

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
});

// defined, not assigned: deno has a localStorage of its own behind an accessor, whose setter an
// assignment would reach and which keeps what is written on disk between runs
Object.defineProperty(globalThis, 'localStorage', {
  configurable: true,
  writable: true,
  value: {
    getItem: (key: string) => stored.get(key) ?? null,
    setItem: (key: string, value: string) => {
      if (full) throw new Error('QuotaExceededError');
      stored.set(key, String(value));
    },
    removeItem: (key: string) => stored.delete(key),
    get length() {
      return stored.size;
    },
  },
});
