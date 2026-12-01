//go:build e2e

package e2e

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCustomCSS_OwnRuleBeatsALongerBuiltInOne covers what the Custom styles page promises: the
// widget's document loads the instance owner's custom.css after its own stylesheet, and a rule
// there wins over a built-in rule whatever their selectors. The stack mounts e2e/custom.css,
// whose one rule, `.root-copyright`, has to beat the built-in `.root .root-copyright`, which wins
// over it on weight alone, in every engine and both themes.
// The footer link, styled by a built-in rule the file leaves alone, keeps the built-in color, so
// the built-in stylesheet is there too
func TestCustomCSS_OwnRuleBeatsALongerBuiltInOne(t *testing.T) {
	t.Parallel()

	for _, engine := range engines() {
		for _, tc := range []struct{ theme, link string }{
			// --primary-text-color of each theme, which the built-in rule gives the footer link
			{"light", "rgb(38, 38, 38)"},
			{"dark", "rgb(241, 245, 249)"},
		} {
			t.Run(engine+"/"+tc.theme, func(t *testing.T) {
				page := newPageOn(t, browserFor(t, engine))
				// the widget's own document, opened on its own: it draws the widget for its own
				// address, and the footer is there whatever the thread holds
				_, err := page.Goto(probeURL + "/web/iframe.html?site_id=remark&theme=" + tc.theme)
				require.NoError(t, err)

				footer := page.Locator(`[role="contentinfo"]`)
				waitVisible(t, footer)
				waitVisible(t, footer.Locator("a").First())

				color := func(selector string) string {
					v, evalErr := page.Locator(selector).First().Evaluate("el => getComputedStyle(el).color", nil)
					require.NoError(t, evalErr)
					s, _ := v.(string)
					return s
				}
				loaded, err := page.Evaluate(`() => [...document.styleSheets].some((s) => (s.href || '').endsWith('/web/custom.css'))`)
				require.NoError(t, err)
				require.Equal(t, true, loaded, "the widget's document did not load custom.css")

				assert.Equal(t, "rgb(12, 34, 56)", color(`[role="contentinfo"]`),
					"the rule of custom.css lost to the built-in one with the longer selector")
				assert.Equal(t, tc.link, color(`[role="contentinfo"] a`),
					"the built-in rule custom.css leaves alone is not in effect")
			})
		}
	}
}
