package image

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestService_SetSizes(t *testing.T) {
	encodePNG := func(w, h int) []byte {
		var buf bytes.Buffer
		require.NoError(t, png.Encode(&buf, image.NewGray(image.Rect(0, 0, w, h))))
		return buf.Bytes()
	}
	var plainJPEG bytes.Buffer
	require.NoError(t, jpeg.Encode(&plainJPEG, image.NewGray(image.Rect(0, 0, 240, 180)), nil))

	cachedURL := "https://example.com/cached.png"
	cachedID, err := CachedImgID(cachedURL)
	require.NoError(t, err)
	stored := map[string][]byte{
		"user1/wide.png": encodePNG(600, 200), cachedID: encodePNG(600, 200), "user1/tall.png": encodePNG(200, 900),
		"user1/turned.jpg":  withExifOrientation(t, plainJPEG.Bytes(), binary.BigEndian, 6),
		"user1/upright.jpg": withExifOrientation(t, plainJPEG.Bytes(), binary.LittleEndian, 3),
		"user1/broken.png":  []byte("not an image"),
		"user1/sliver.png":  encodePNG(50, 700),
		"user1/dense.jpg":   withExifTIFF(t, plainJPEG.Bytes(), exifTIFFWithPixels(binary.LittleEndian, 1, 120, 90)),
		"user1/exact.jpg":   withExifTIFF(t, plainJPEG.Bytes(), exifTIFFWithPixels(binary.BigEndian, 6, 240, 180)),
		"user1/dense.png":   withPNGExif(t, encodePNG(400, 200), exifTIFFWithPixels(binary.BigEndian, 1, 200, 100)),
		"user1/shot.png":    withPNGExif(t, encodePNG(400, 200), exifTIFFWithPixels(binary.BigEndian, 1, 400, 200)),
		"user1/long.jpg":    withExifTIFF(t, plainJPEG.Bytes(), exifTIFFOrientationAs(binary.BigEndian, 4, 1)),
		"user1/stray.jpg":   append([]byte{0xff, 0xd8, 0x00}, withExifOrientation(t, plainJPEG.Bytes(), binary.BigEndian, 6)[2:]...),
		"user1/small.gif":   gifWithFrame(t, 400, 200, image.Rect(0, 0, 100, 50)),
		"user1/full.gif":    gifWithFrame(t, 400, 200, image.Rect(0, 0, 400, 200)),
		"user1/swapped.jpg": withExifTIFF(t, plainJPEG.Bytes(), exifTIFFWithPixels(binary.BigEndian, 6, 180, 240)),
		"user1/turned.png":  withPNGExifOrientation(t, encodePNG(240, 180), 6),
		"user1/upside.png":  withPNGExifOrientation(t, encodePNG(240, 180), 3),
	}
	store := StoreMock{LoadFunc: func(id string) ([]byte, error) {
		if data, ok := stored[id]; ok {
			return data, nil
		}
		return nil, fmt.Errorf("can't load image %s", id)
	}}
	svc := NewService(&store, ServiceParams{ImageAPI: "https://r.example.com/api/v1/picture/", ProxyAPI: "https://r.example.com/api/v1/img"})
	pic := func(id string) string { return "https://r.example.com/api/v1/picture/" + id }
	proxied := func(u string) string {
		return "https://r.example.com/api/v1/img?src=" + base64.URLEncoding.EncodeToString([]byte(u))
	}
	unchanged := func(img string) [2]string { return [2]string{img, img} }

	tbl := []struct {
		name  string
		inOut [2]string
	}{
		{"uploaded", [2]string{`<img src="` + pic("user1/wide.png") + `" alt="a"/>`,
			`<img src="` + pic("user1/wide.png") + `" alt="a" width="600" height="200" class="sized"/>`}},
		// the widget scales a tall image down when it draws it, so the stored size is the picture's own
		{"taller than the widget draws it", [2]string{`<img src="` + pic("user1/tall.png") + `"/>`,
			`<img src="` + pic("user1/tall.png") + `" width="200" height="900" class="sized"/>`}},
		{"narrow and tall", [2]string{`<img src="` + pic("user1/sliver.png") + `"/>`,
			`<img src="` + pic("user1/sliver.png") + `" width="50" height="700" class="sized"/>`}},
		{"class of its own replaced", [2]string{`<img src="` + pic("user1/wide.png") + `" class="x"/>`,
			`<img src="` + pic("user1/wide.png") + `" class="sized" width="600" height="200"/>`}},
		{"jpeg with exif pixel dimensions other than its size", unchanged(`<img src="` + pic("user1/dense.jpg") + `"/>`)},
		{"jpeg with exif pixel dimensions of its size, turned", [2]string{`<img src="` + pic("user1/exact.jpg") + `"/>`,
			`<img src="` + pic("user1/exact.jpg") + `" width="180" height="240" class="sized"/>`}},
		{"jpeg with exif pixel dimensions of its turned size", [2]string{`<img src="` + pic("user1/swapped.jpg") + `"/>`,
			`<img src="` + pic("user1/swapped.jpg") + `" width="180" height="240" class="sized"/>`}},
		{"png with exif pixel dimensions other than its size", unchanged(`<img src="` + pic("user1/dense.png") + `"/>`)},
		{"png with exif pixel dimensions of its size", [2]string{`<img src="` + pic("user1/shot.png") + `"/>`,
			`<img src="` + pic("user1/shot.png") + `" width="400" height="200" class="sized"/>`}},
		{"jpeg orientation as a LONG, which browsers ignore", [2]string{`<img src="` + pic("user1/long.jpg") + `"/>`,
			`<img src="` + pic("user1/long.jpg") + `" width="240" height="180" class="sized"/>`}},
		{"jpeg with a stray byte before its exif", unchanged(`<img src="` + pic("user1/stray.jpg") + `"/>`)},
		{"gif with a frame smaller than its screen", unchanged(`<img src="` + pic("user1/small.gif") + `"/>`)},
		{"gif with a frame covering its screen", [2]string{`<img src="` + pic("user1/full.gif") + `"/>`,
			`<img src="` + pic("user1/full.gif") + `" width="400" height="200" class="sized"/>`}},
		{"png turned by exif", unchanged(`<img src="` + pic("user1/turned.png") + `"/>`)},
		{"png upside down by exif", [2]string{`<img src="` + pic("user1/upside.png") + `"/>`,
			`<img src="` + pic("user1/upside.png") + `" width="240" height="180" class="sized"/>`}},
		{"jpeg turned by exif", [2]string{`<img src="` + pic("user1/turned.jpg") + `"/>`,
			`<img src="` + pic("user1/turned.jpg") + `" width="180" height="240" class="sized"/>`}},
		{"jpeg upside down by exif", [2]string{`<img src="` + pic("user1/upright.jpg") + `"/>`,
			`<img src="` + pic("user1/upright.jpg") + `" width="240" height="180" class="sized"/>`}},
		{"proxied and cached", [2]string{`<img src="` + proxied(cachedURL) + `"/>`,
			`<img src="` + proxied(cachedURL) + `" width="600" height="200" class="sized"/>`}},
		{"proxied, not cached yet", unchanged(`<img src="` + proxied("https://example.com/new.png") + `"/>`)},
		{"uploaded, missing", unchanged(`<img src="` + pic("user1/gone.png") + `"/>`)},
		{"stored, not an image", unchanged(`<img src="` + pic("user1/broken.png") + `"/>`)},
		{"external", unchanged(`<img src="https://example.com/cached.png"/>`)},
		{"external with a picture url in its query",
			unchanged(`<img src="https://thumbs.example.com/x?u=` + pic("user1/wide.png") + `"/>`)},
		{"own width", unchanged(`<img src="` + pic("user1/wide.png") + `" width="10"/>`)},
		{"own height", unchanged(`<img src="` + pic("user1/wide.png") + `" height="10"/>`)},
		{"two images and text", [2]string{`<p>one <img src="` + pic("user1/wide.png") + `"/> two <img src="https://example.com/x.png"/></p>`,
			`<p>one <img src="` + pic("user1/wide.png") + `" width="600" height="200" class="sized"/> two <img src="https://example.com/x.png"/></p>`}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.inOut[1], svc.SetSizes(tt.inOut[0]))
		})
	}

	t.Run("a picture shown many times is read once", func(t *testing.T) {
		before := len(store.LoadCalls())
		res := svc.SetSizes(strings.Repeat(`<img src="`+pic("user1/wide.png")+`"/>`, 300))
		assert.Equal(t, 300, strings.Count(res, `class="sized"`))
		assert.Equal(t, 1, len(store.LoadCalls())-before)
	})

	t.Run("no more than maxSizedPictures different pictures are read", func(t *testing.T) {
		var html strings.Builder
		for n := range maxSizedPictures + 5 {
			stored[fmt.Sprintf("user2/p%d.png", n)] = stored["user1/wide.png"]
			fmt.Fprintf(&html, `<img src="%s"/>`, pic(fmt.Sprintf("user2/p%d.png", n)))
		}
		before := len(store.LoadCalls())
		res := svc.SetSizes(html.String())
		assert.Equal(t, maxSizedPictures, strings.Count(res, `class="sized"`))
		assert.Equal(t, maxSizedPictures, len(store.LoadCalls())-before)
	})
}

func TestGifFrameCoversScreen(t *testing.T) {
	full := gifWithFrame(t, 40, 20, image.Rect(0, 0, 40, 20))
	assert.True(t, gifFrameCoversScreen(full, 40, 20))
	assert.False(t, gifFrameCoversScreen(gifWithFrame(t, 40, 20, image.Rect(0, 0, 10, 5)), 40, 20), "smaller frame")
	assert.False(t, gifFrameCoversScreen(gifWithFrame(t, 40, 20, image.Rect(5, 0, 40, 20)), 40, 20), "frame at an offset")

	// two frames bring the looping application extension and graphic control extensions before the first frame
	var buf bytes.Buffer
	pal := color.Palette{color.Black, color.White}
	frames := []*image.Paletted{image.NewPaletted(image.Rect(0, 0, 40, 20), pal), image.NewPaletted(image.Rect(0, 0, 40, 20), pal)}
	require.NoError(t, gif.EncodeAll(&buf, &gif.GIF{Image: frames, Delay: []int{10, 10}, Disposal: []byte{gif.DisposalBackground, 0},
		Config: image.Config{ColorModel: pal, Width: 40, Height: 20}}))
	animated := buf.Bytes()
	require.True(t, bytes.Contains(animated, []byte("NETSCAPE2.0")))
	assert.True(t, gifFrameCoversScreen(animated, 40, 20))

	for n := range len(animated) { // a file cut anywhere is read without a panic and is not sized
		if gifFrameCoversScreen(animated[:n], 40, 20) {
			idx := bytes.IndexByte(animated[13+6:], 0x2c) // first image separator after the color table
			require.GreaterOrEqual(t, n, 13+6+idx+9, "sized only once the image descriptor is whole")
		}
	}
}

// gifWithFrame returns a one-frame gif with a logical screen of the given size and a frame at rect
func gifWithFrame(t *testing.T, screenW, screenH int, rect image.Rectangle) []byte {
	t.Helper()
	var buf bytes.Buffer
	frame := image.NewPaletted(rect, color.Palette{color.Black, color.White})
	require.NoError(t, gif.EncodeAll(&buf, &gif.GIF{Image: []*image.Paletted{frame}, Delay: []int{0},
		Config: image.Config{ColorModel: frame.Palette, Width: screenW, Height: screenH}}))
	return buf.Bytes()
}
