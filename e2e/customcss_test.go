//go:build e2e

package e2e

import (
	"fmt"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCustomCSS_OwnRuleBeatsALongerBuiltInOne covers what the Custom styles page promises: the
// widget's document loads the instance owner's custom.css after its own stylesheet, and a rule
// there wins over a built-in rule whatever their selectors. The stack mounts e2e/custom.css,
// whose one rule, `.root-copyright-link`, has to beat the built-in `.root-copyright-link:hover`,
// which wins over it on weight alone, in every engine and both themes.
// The footer around the link, styled by a built-in rule the file leaves alone, keeps the built-in
// color, so the built-in stylesheet is there too
func TestCustomCSS_OwnRuleBeatsALongerBuiltInOne(t *testing.T) {
	t.Parallel()

	for _, engine := range engines() {
		for _, tc := range []struct{ theme, footer string }{
			// --lighter-text-color of each theme, which the built-in rule gives the footer
			{"light", "rgb(106, 106, 106)"},
			{"dark", "rgb(150, 150, 150)"},
		} {
			t.Run(engine+"/"+tc.theme, func(t *testing.T) {
				page := newPageOn(t, browserFor(t, engine))
				// the widget's own document, opened on its own, with a thread nobody writes to: comments
				// that arrive late would move the footer from under the pointer
				_, err := page.Goto(fmt.Sprintf("%s/web/iframe.html?site_id=remark&theme=%s&url=%s",
					probeURL, tc.theme, url.QueryEscape(renderURL(t))))
				require.NoError(t, err)

				// the form, drawn above the footer once the reader is known, moves it too
				waitVisible(t, page.Locator(`.comment-form-field`))
				footer := page.Locator(`.root-copyright`)
				waitVisible(t, footer)
				link := footer.Locator(`.root-copyright-link`)
				waitVisible(t, link)
				require.NoError(t, link.Hover())

				color := func(selector string) string {
					v, evalErr := page.Locator(selector).First().Evaluate("el => getComputedStyle(el).color", nil)
					require.NoError(t, evalErr)
					s, _ := v.(string)
					return s
				}
				loaded, err := page.Evaluate(`() => [...document.styleSheets].some((s) => (s.href || '').endsWith('/web/custom.css'))`)
				require.NoError(t, err)
				require.Equal(t, true, loaded, "the widget's document did not load custom.css")

				assert.Equal(t, "rgb(12, 34, 56)", color(`.root-copyright-link:hover`),
					"the rule of custom.css lost to the built-in one with the longer selector")
				assert.Equal(t, tc.footer, color(`.root-copyright`),
					"the built-in rule custom.css leaves alone is not in effect")
			})
		}
	}
}
