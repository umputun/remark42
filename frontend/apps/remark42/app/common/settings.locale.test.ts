import { createIntl } from './intl-message';

// settings reads the locale from the address once, when the module loads
async function localeFor(value: string): Promise<string> {
  window.history.replaceState(null, '', `/?locale=${value}`);
  jest.resetModules();
  return (await import('./settings')).locale;
}

describe('the locale the host page sets', () => {
  afterEach(() => {
    window.history.replaceState(null, '', '/');
  });

  it.each([
    ['ua', 'uk'],
    ['bp', 'pt-BR'],
    ['uk', 'uk'],
    ['pt-BR', 'pt-BR'],
    ['de', 'de'],
  ])('%s is taken as %s', async (value, tag) => {
    expect(await localeFor(value)).toBe(tag);
  });

  it('is English when the page sets none', async () => {
    window.history.replaceState(null, '', '/');
    jest.resetModules();
    expect((await import('./settings')).locale).toBe('en');
  });

  // a browser that does not know a code formats dates in its own default language, which is how
  // `bp` and `ua` gave a Brazilian or Ukrainian reader the American order
  it.each([
    ['bp', '28/11/2026', 'novembro'],
    ['ua', '28.11.2026', 'листопада'],
  ])('formats the dates of %s in its language', async (value, day, month) => {
    const intl = createIntl(await localeFor(value), {});
    const date = new Date(2026, 10, 28, 12);
    expect(intl.formatDate(date)).toBe(day);
    expect(intl.formatDate(date, { day: 'numeric', month: 'long' })).toContain(month);
  });
});
