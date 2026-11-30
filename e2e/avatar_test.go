//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// avatarBoxes reads, for every avatar in a document, the size its width and height attributes
// give, the box the element around it takes, and the height of what the avatar sits in
const avatarBoxes = `(imgs) => imgs.map((img) => {
	const box = img.parentElement.getBoundingClientRect();
	const row = (img.closest('article') || img.closest('header') || img.parentElement.parentElement).getBoundingClientRect();
	return [Number(img.getAttribute('width')), Number(img.getAttribute('height')), box.width, box.height, row.height];
})`

// TestAvatar_KeepsItsBoxWhileThePictureLoads covers the avatars, which load lazily: a picture
// still on its way, or never asked for, must not leave the comment, the reader's panel or the
// profile to be laid out again when it arrives. The pictures are held until each avatar has been
// measured, so the sizes read are the ones the page has before any picture
func TestAvatar_KeepsItsBoxWhileThePictureLoads(t *testing.T) {
	t.Parallel()

	var pic bytes.Buffer
	require.NoError(t, png.Encode(&pic, image.NewGray(image.Rect(0, 0, 48, 48))))

	forEachEngine(t, func(t *testing.T, page playwright.Page) {
		frame := openURL(t, page, renderURL(t))
		signInAnon(t, page, frame, anonName("avatarbox"))
		text := "avatar box " + runID
		postComment(t, frame, text)

		// the pictures are answered here: the server names them on its own host, which only
		// Chromium resolves
		release := make(chan struct{})
		var held atomic.Int32
		require.NoError(t, page.Route("**/api/v1/avatar/**", func(route playwright.Route) {
			held.Add(1)
			<-release
			_ = route.Fulfill(playwright.RouteFulfillOptions{Status: new(http.StatusOK), ContentType: new("image/png"), Body: pic.Bytes()})
		}))
		released := false
		t.Cleanup(func() {
			if !released {
				close(release)
			}
		})

		frame = reload(t, page)
		waitVisible(t, comment(frame, text))
		profile := profileFrame(t, page, frame)
		// attached and not visible: a picture that has not arrived may have no size of its own
		require.NoError(t, profile.Locator("img.avatar").WaitFor(playwright.LocatorWaitForOptions{
			State: playwright.WaitForSelectorStateAttached, Timeout: new(float64(waitTimeout.Milliseconds())),
		}))

		// the comment's and the panel's pictures in the widget, the reader's own in the profile
		eventually(t, waitTimeout, "the avatars were not asked for", func() bool { return held.Load() >= 1 })
		read := func(f playwright.FrameLocator) [][]float64 {
			v, err := f.Locator("img.avatar").EvaluateAll(avatarBoxes)
			require.NoError(t, err)
			rows, ok := v.([]any)
			require.True(t, ok, "unexpected shape %#v", v)
			out := make([][]float64, 0, len(rows))
			for _, r := range rows {
				cells := r.([]any)
				nums := make([]float64, len(cells))
				for i, c := range cells {
					nums[i] = asNumber(t, c)
				}
				out = append(out, nums)
			}
			return out
		}
		before := append(read(frame), read(profile)...)
		// the sizes the stylesheet draws: 24px in a comment, 20px in the reader's panel, 32px in the profile
		sizes := map[float64]bool{}
		for _, b := range before {
			sizes[b[0]] = true
		}
		require.Equal(t, map[float64]bool{20: true, 24: true, 32: true}, sizes, "expected the comment's, the panel's and the profile's avatars, got %v", before)
		for _, b := range before {
			require.Positive(t, b[0], "an avatar carries no width: %v", b)
			assert.InDelta(t, b[0], b[2], 0.5, "an avatar whose picture has not arrived takes %vpx across, not the %vpx it says", b[2], b[0])
			assert.InDelta(t, b[1], b[3], 0.5, "an avatar whose picture has not arrived takes %vpx down, not the %vpx it says", b[3], b[1])
		}

		close(release)
		released = true
		for _, f := range []playwright.FrameLocator{frame, profile} {
			eventually(t, waitTimeout, "an avatar did not load once released", func() bool {
				v, err := f.Locator("img.avatar").EvaluateAll(`(imgs) => imgs.every((img) => img.complete && img.naturalWidth > 0)`)
				return err == nil && v == true
			})
		}
		after := append(read(frame), read(profile)...)
		require.Len(t, after, len(before))
		for i := range before {
			assert.InDelta(t, before[i][2], after[i][2], 0.5, "an avatar changed width when the picture arrived: %v then %v", before[i], after[i])
			assert.InDelta(t, before[i][3], after[i][3], 0.5, "an avatar changed height when the picture arrived: %v then %v", before[i], after[i])
			assert.InDelta(t, before[i][4], after[i][4], 0.5, "what an avatar sits in changed height when the picture arrived: %v then %v", before[i], after[i])
		}
	})
}

// TestAvatar_OneFarBelowTheWindowWaitsForTheReader covers the avatars of a long thread: every
// comment is drawn when the thread loads, and a picture far below the window is asked for only
// once the reader scrolls near it, so opening a long thread does not fetch every author's picture
func TestAvatar_OneFarBelowTheWindowWaitsForTheReader(t *testing.T) {
	t.Parallel()

	const count = 40
	var pic bytes.Buffer
	require.NoError(t, png.Encode(&pic, image.NewGray(image.Rect(0, 0, 24, 24))))

	forEachEngine(t, func(t *testing.T, page playwright.Page) {
		stubSignedOut(t, page)
		require.NoError(t, page.SetViewportSize(800, 400))
		url := renderURL(t)

		type node struct {
			Comment map[string]any `json:"comment"`
		}
		nodes := make([]node, 0, count)
		for i := range count {
			nodes = append(nodes, node{Comment: map[string]any{
				"id": fmt.Sprintf("lazy-%d", i), "pid": "", "text": fmt.Sprintf("<p>lazy avatar %d</p>", i),
				"user": map[string]any{"name": fmt.Sprintf("Reader %d", i), "id": fmt.Sprintf("github_lazy%d", i),
					"picture": fmt.Sprintf("%s/api/v1/avatar/lazy-%d.image", probeURL, i)},
				"locator": map[string]string{"site": "remark", "url": url},
				"score":   0, "vote": 0, "time": "2026-01-15T10:00:00Z",
			}})
		}
		tree, err := json.Marshal(map[string]any{"comments": nodes, "info": map[string]any{"url": url, "count": count}})
		require.NoError(t, err)
		require.NoError(t, page.Route("**/api/v1/find?**", func(route playwright.Route) {
			fulfillJSON(t, route, http.StatusOK, string(tree))
		}))

		var mu sync.Mutex
		asked := map[string]bool{}
		require.NoError(t, page.Route("**/api/v1/avatar/lazy-*", func(route playwright.Route) {
			u := route.Request().URL()
			mu.Lock()
			asked[u[strings.LastIndex(u, "/")+1:]] = true
			mu.Unlock()
			_ = route.Fulfill(playwright.RouteFulfillOptions{Status: new(http.StatusOK), ContentType: new("image/png"), Body: pic.Bytes()})
		}))
		wasAsked := func(i int) bool {
			mu.Lock()
			defer mu.Unlock()
			return asked[fmt.Sprintf("lazy-%d.image", i)]
		}

		frame := openURL(t, page, url)
		eventually(t, waitTimeout, "the thread did not draw its comments", func() bool {
			n, cerr := frame.Locator("article:has(img.avatar)").Count()
			return cerr == nil && n == count
		})

		// the first comment is brought into the window and its picture waited for: by then a picture
		// asked for as the thread was drawn has been asked for too
		first := frame.Locator("#remark42__comment-lazy-0")
		require.NoError(t, first.ScrollIntoViewIfNeeded())
		eventually(t, waitTimeout, "the avatar of the comment in the window did not load", func() bool {
			v, eerr := first.Locator("img.avatar").Evaluate(`(img) => img.complete && img.naturalWidth > 0`, nil)
			return eerr == nil && v == true
		})
		assert.False(t, wasAsked(count-1), "the avatar of the last comment, far below the window, was asked for before the reader scrolled to it")

		require.NoError(t, frame.Locator(fmt.Sprintf("#remark42__comment-lazy-%d", count-1)).ScrollIntoViewIfNeeded())
		eventually(t, waitTimeout, "the avatar of the last comment was not asked for once the reader scrolled to it", func() bool {
			return wasAsked(count - 1)
		})
	})
}
