/**
 * Validating the host an integrator configured the widget with.
 *
 * Kept apart from constants.config.ts so the rules can be tested against arbitrary input: that module
 * reads window.remark_config and window.location at import time, so a test of it has to stand in for
 * a page on an https url just to reach one of the branches.
 *
 * This value comes from the host page, so it is attacker-controlled wherever the page is. A host of
 * `javascript:...` would otherwise be loaded as the widget's own origin, which is why the protocol
 * is checked instead of only parsed.
 */
export function resolveBaseUrl(host: string | undefined, pageProtocol: string): string {
  if (!host) {
    throw new Error(`Remark42: remark_config.host wasn't configured.`);
  }

  try {
    const { protocol } = new URL(host);

    // an http widget on an https page is blocked by the browser as mixed content, and an https
    // widget on an http page works. neither is this function's to refuse, so it says so and
    // returns: refusing here would take the widget down over an arrangement that may be fine
    if (protocol !== pageProtocol) {
      console.error('Remark42: Protocol mismatch.');
    }

    // compared exactly, not by prefix: `startsWith('http')` admits any scheme whose name begins
    // with those four letters, and whatever survives this becomes the widget's own origin
    if (protocol !== 'http:' && protocol !== 'https:') {
      console.error('Remark42: Wrong protocol in host URL.');
      throw new Error();
    }

    // request paths are appended to the host as text, so a `?` or `#` in it would swallow them and
    // send every request to whatever the host names. A `)` would end the Markdown link of an uploaded
    // picture, whose address starts with the host. A proxy may decode an encoded slash, and the path it
    // serves is then not the one written here. Tested on the text, because the parser drops an empty
    // query or fragment (`new URL('https://h/a?').search` is '')
    if (/[?#)]|%2f|%5c/i.test(host)) {
      console.error('Remark42: Wrong character in host URL.');
      throw new Error();
    }
  } catch {
    throw new Error('Remark42: Invalid host URL.');
  }

  return host;
}
