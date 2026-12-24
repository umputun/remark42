// How a user website is checked and shown in the profile, apart from the profile itself so its tests load nothing else

/**
 * Only absolute http(s) links to a domain are rendered, whatever arrives in the profile query.
 * The URL parser already turns every IPv4 form (127.1, 0x7f.0.0.1) into a dotted address.
 */
export function safeWebsite(value?: string): string | null {
  if (!value) {
    return null;
  }
  try {
    const url = new URL(value);
    const host = url.hostname;
    const isDomain = !host.startsWith('[') &&
      !/^\d+\.\d+\.\d+\.\d+$/.test(host) &&
      host !== 'localhost' &&
      !host.endsWith('.localhost');
    const isHttp = url.protocol === 'http:' || url.protocol === 'https:';
    return isHttp && isDomain && !url.username && !url.password ? url.toString() : null;
  } catch {
    return null;
  }
}

/** Short form for display: host and path, without scheme, «www.» or trailing slash. */
export function displayWebsite(href: string): string {
  const url = new URL(href);
  const path = `${url.pathname}${url.search}`.replace(/\/$/, '');
  return `${url.host.replace(/^www\./, '')}${path}`;
}
