import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, it } from 'node:test';
import { createContext, runInContext } from 'node:vm';

// The scripts written into the widget's document, iframe.html, which run before the bundle and leave
// it the theme and the address of the server. The file is outside the widget's directory, and the test
// stage of the Docker image has no copy of it
const path = join(import.meta.dirname!, '../../backend/app/webassets/assets/iframe.html');

/** the document opened with a query, up to where the bundle would run */
function open(search: string) {
  const names = new Set<string>();
  const root = {
    style: { colorScheme: '' },
    classList: { toggle: (name: string, on: boolean) => void (on ? names.add(name) : names.delete(name)) },
  };
  const posted: unknown[] = [];
  const parent = { postMessage: (data: unknown) => void posted.push(JSON.parse(JSON.stringify(data))) };
  let listener: (event: { source: unknown; data: unknown }) => void = () => assert.fail('nobody listens');
  const page = createContext({
    URLSearchParams,
    location: { search, origin: 'https://example.com', pathname: '/remark/web/iframe.html' },
    document: { documentElement: root },
    name: '{}',
    parent,
    addEventListener: (_: string, fn: typeof listener) => void (listener = fn),
  });
  page.window = page;
  for (const [, code] of readFileSync(path, 'utf8').matchAll(/<script>(.*?)<\/script>/gs)) {
    runInContext(code, page);
  }

  return {
    config: () => JSON.parse(JSON.stringify(page.remark_config)),
    posted,
    post: (data: unknown, source: unknown = parent) => listener({ source, data }),
    /** the theme the stylesheet and the bundle read, and the one the browser paints the canvas in */
    theme: () => [[...names].join(), root.style.colorScheme],
  };
}

describe(
  "the widget's document before the bundle runs",
  { skip: !existsSync(path) && 'the assets are not here' },
  () => {
    it('shows the theme of its address, and light for any other value', () => {
      assert.deepEqual(open('?theme=dark').theme(), ['dark', 'dark']);
      assert.deepEqual(open('?theme=light').theme(), ['light', 'light']);
      assert.deepEqual(open('?theme=sepia').theme(), ['light', 'light']);
      assert.deepEqual(open('').theme(), ['light', 'light']);
    });

    it('shows the theme the page posts since, and only a theme, and only from the page', () => {
      const frame = open('?theme=light');
      frame.post({ theme: 'dark' });
      assert.deepEqual(frame.theme(), ['dark', 'dark']);

      frame.post({ theme: 'sepia' });
      frame.post({ theme: 'light' }, 'another window');
      assert.deepEqual(frame.theme(), ['dark', 'dark']);
    });

    it('takes the server from where it was served, and nothing from its query', () => {
      const frame = open('?host=https://elsewhere.example.com&site_id=remark&title=%');
      assert.deepEqual(frame.config(), { host: 'https://example.com/remark' });
      assert.deepEqual(frame.posted, [{ inited: true }]);
    });
  },
);
