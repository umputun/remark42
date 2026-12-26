package image

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"runtime"
	"slices"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// the resized dimensions are what resize promises; the encoded length is whatever the compressor
// in the toolchain happens to produce, and pinning it fails on a go release that changes it
func TestService_Resize(t *testing.T) {
	img, err := readAndValidateImage(gopherPNG(), 1500)
	assert.NoError(t, err)
	assert.NotEmpty(t, img)

	img = resize(img, 32, 32)
	assertImageFits(t, img, 32, 32)
}

func TestService_ResizeJpeg(t *testing.T) {
	fh, err := os.Open("testdata/circles.jpg")
	defer func() { assert.NoError(t, fh.Close()) }()
	assert.NoError(t, err)

	img, err := readAndValidateImage(fh, 32000)
	assert.NoError(t, err)
	assert.NotEmpty(t, img)

	img = resize(img, 400, 300)
	assertImageFits(t, img, 400, 300)
}

// assertImageFits decodes the image and checks it is inside the box resize was given, and that it
// touches one side of it, which is what fitting to a box rather than merely shrinking means
func assertImageFits(t *testing.T, data []byte, limitW, limitH int) {
	t.Helper()

	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	require.NoError(t, err, "the resized image does not decode")

	assert.LessOrEqual(t, cfg.Width, limitW, "wider than the box it was resized into")
	assert.LessOrEqual(t, cfg.Height, limitH, "taller than the box it was resized into")
	assert.True(t, cfg.Width == limitW || cfg.Height == limitH,
		"%dx%d touches neither side of the %dx%d box, so it was not fitted to it", cfg.Width, cfg.Height, limitW, limitH)
}

func TestService_resize(t *testing.T) {
	t.Run("empty data returns nil", func(t *testing.T) {
		assert.Nil(t, resize(nil, 100, 100))
		assert.Nil(t, resize([]byte{}, 100, 100))
	})

	t.Run("non-image bytes are refused", func(t *testing.T) {
		// previously resize would fall back to the raw bytes on decode failure, letting
		// attacker-controlled non-image content reach the store. After hardening, refuse.
		assert.Nil(t, resize([]byte("some picture bin data"), -1, -1))
		assert.Nil(t, resize([]byte("invalid image content"), 100, 100))
	})

	cases := []struct {
		file   string
		wr, hr int
	}{
		{"testdata/circles.png", 400, 300}, // full size: 800x600 px
		{"testdata/circles.jpg", 300, 400}, // full size: 600x800 px
	}

	for _, c := range cases {
		img, err := os.ReadFile(c.file)
		require.NoError(t, err, "can't open test file %s", c.file)

		// no need for resize, image dimensions are smaller than resize limit
		resized := resize(img, 800, 800)
		assert.NotNil(t, resized, "file %s", c.file)
		assert.Equal(t, resized, img)

		// resizing to half of width
		resized = resize(img, 400, 400)
		assert.NotNil(t, resized, "file %s", c.file)
		imgRz, format, err := image.Decode(bytes.NewBuffer(resized))
		assert.NoError(t, err, "file %s", c.file)
		assert.Equal(t, "png", format, "file %s", c.file)
		bounds := imgRz.Bounds()
		assert.Equal(t, c.wr, bounds.Dx(), "file %s", c.file)
		assert.Equal(t, c.hr, bounds.Dy(), "file %s", c.file)
	}
}

// a picture thinner than a pixel at its new size is resized to one pixel, and the memory this takes is limited
func TestService_resizeThin(t *testing.T) {
	tbl := []struct {
		name        string
		w, h        int
		orientation uint16 // of a jpeg, 0 for a png
		resW, resH  int
	}{
		{"wide", 3000, 1, 0, 2400, 1},
		{"wide, two rows", 5000, 2, 0, 2400, 1},
		{"tall", 1, 1000, 0, 1, 900},
		{"tall, two columns", 2, 2000, 0, 1, 900},
		{"wide jpeg", 3000, 1, 1, 2400, 1},
		{"wide jpeg shown tall", 3000, 1, 6, 1, 900},
		{"tall jpeg shown wide", 1, 3000, 6, 2400, 1},
		{"wide, memory", 1 << 20, 1, 0, 2400, 1},
		{"tall, memory", 1, 1 << 20, 0, 1, 900},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			src := image.NewGray(image.Rect(0, 0, tt.w, tt.h))
			for i := range src.Pix {
				src.Pix[i] = 200
			}
			var buf bytes.Buffer
			if tt.orientation == 0 {
				require.NoError(t, png.Encode(&buf, src))
			} else {
				require.NoError(t, jpeg.Encode(&buf, src, nil))
				buf = *bytes.NewBuffer(withExifOrientation(t, buf.Bytes(), binary.BigEndian, tt.orientation))
			}

			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			resized := resize(buf.Bytes(), 2400, 900)
			runtime.ReadMemStats(&after)
			assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(16<<20), "bytes allocated")

			img, format, err := image.Decode(bytes.NewReader(resized))
			require.NoError(t, err)
			assert.Equal(t, "png", format)
			require.Equal(t, image.Rect(0, 0, tt.resW, tt.resH), img.Bounds())
			for _, p := range []image.Point{{}, {X: tt.resW / 2, Y: tt.resH / 2}, {X: tt.resW - 1, Y: tt.resH - 1}} {
				assert.Equal(t, color.RGBA{R: 200, G: 200, B: 200, A: 255}, color.RGBAModel.Convert(img.At(p.X, p.Y)), "at %v", p)
			}
		})
	}
}

// a gif over the limit whose first frame is empty is kept as it is, as its other frames can show something
func TestService_resizeEmptyFrame(t *testing.T) {
	for _, tt := range []struct{ screenW, screenH, frameW, frameH int }{
		{3000, 16, 0, 0}, {3000, 16, 1, 0}, {3000, 16, 0, 1}, {3000, 16, 3000, 0},
		{16, 3000, 0, 0}, {16, 3000, 1, 0}, {16, 3000, 0, 1}, {16, 3000, 0, 3000},
	} {
		t.Run(fmt.Sprintf("%dx%d in %dx%d", tt.frameW, tt.frameH, tt.screenW, tt.screenH), func(t *testing.T) {
			data := gifWithFrame(t, tt.screenW, tt.screenH, image.Rect(0, 0, tt.frameW, tt.frameH))
			img, _, err := image.Decode(bytes.NewReader(data))
			require.NoError(t, err)
			require.True(t, img.Bounds().Empty())
			assert.Equal(t, data, resize(data, 2400, 900))
		})
	}
}

// every pixel of a picture takes part in the resized one, when that is at least a pixel wide and high
func TestService_resizeUsesEveryPixel(t *testing.T) {
	for _, tt := range []struct{ w, h, limit, resW, resH int }{
		{400, 400, 100, 100, 100},
		{400, 5, 100, 100, 1},
	} {
		t.Run(fmt.Sprintf("%dx%d", tt.w, tt.h), func(t *testing.T) {
			src := image.NewGray(image.Rect(0, 0, tt.w, tt.h))
			for i := range src.Pix {
				if i%tt.w%4 == 0 { // a white column in every four, which a filter that looks at the middle two misses
					src.Pix[i] = 255
				}
			}
			var buf bytes.Buffer
			require.NoError(t, png.Encode(&buf, src))
			img, _, err := image.Decode(bytes.NewReader(resize(buf.Bytes(), tt.limit, tt.limit)))
			require.NoError(t, err)
			require.Equal(t, image.Rect(0, 0, tt.resW, tt.resH), img.Bounds())
			got := color.GrayModel.Convert(img.At(tt.resW/2, tt.resH/2)).(color.Gray)
			assert.InDelta(t, 255/4, got.Y, 10, "the mean of the four columns")
		})
	}
}

// TestService_resizeTurnsJpegUpright resizes a jpeg with each EXIF orientation: the png it makes, which carries no
// orientation, shows the picture the way the jpeg was shown, and the fit is checked on that shown size
func TestService_resizeTurnsJpegUpright(t *testing.T) {
	red, green := color.RGBA{R: 255, A: 255}, color.RGBA{G: 255, A: 255}
	blue, white := color.RGBA{B: 255, A: 255}, color.RGBA{R: 255, G: 255, B: 255, A: 255}
	// 40x20, one color per quadrant
	src := image.NewRGBA(image.Rect(0, 0, 40, 20))
	for y := range 20 {
		for x := range 40 {
			c := map[[2]bool]color.RGBA{{false, false}: red, {true, false}: green, {false, true}: blue, {true, true}: white}[[2]bool{x >= 20, y >= 10}]
			src.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, src, &jpeg.Options{Quality: 100}))

	tbl := []struct {
		orientation uint16
		quadrants   [4]color.RGBA // top left, top right, bottom left, bottom right as shown
	}{
		{1, [4]color.RGBA{red, green, blue, white}},
		{2, [4]color.RGBA{green, red, white, blue}},
		{3, [4]color.RGBA{white, blue, green, red}},
		{4, [4]color.RGBA{blue, white, red, green}},
		{5, [4]color.RGBA{red, blue, green, white}},
		{6, [4]color.RGBA{blue, red, white, green}},
		{7, [4]color.RGBA{white, green, blue, red}},
		{8, [4]color.RGBA{green, white, red, blue}},
	}
	for _, tt := range tbl {
		t.Run(strconv.Itoa(int(tt.orientation)), func(t *testing.T) {
			out := resize(withExifOrientation(t, buf.Bytes(), binary.BigEndian, tt.orientation), 10, 10)
			require.NotNil(t, out)
			img, format, err := image.Decode(bytes.NewReader(out))
			require.NoError(t, err)
			require.Equal(t, "png", format)
			w, h := img.Bounds().Dx(), img.Bounds().Dy()
			if tt.orientation >= 5 {
				assert.Equal(t, [2]int{5, 10}, [2]int{w, h}, "turned a quarter, so shown tall")
			} else {
				assert.Equal(t, [2]int{10, 5}, [2]int{w, h})
			}
			near := func(a, b color.Color) bool {
				ar, ag, ab, _ := a.RGBA()
				br, bg, bb, _ := b.RGBA()
				d := func(x, y uint32) bool { return max(x, y)-min(x, y) < 0x4000 }
				return d(ar, br) && d(ag, bg) && d(ab, bb)
			}
			got := [4]color.Color{img.At(w/4, h/4), img.At(w*3/4, h/4), img.At(w/4, h*3/4), img.At(w*3/4, h*3/4)}
			for i, want := range tt.quadrants {
				assert.True(t, near(want, got[i]), "quadrant %d: want %v, got %v", i, want, got[i])
			}
		})
	}

	// a gif's first frame smaller than its screen is scaled by its own size, as before, not stretched to the screen's
	frame, _, err := image.DecodeConfig(bytes.NewReader(resize(gifWithFrame(t, 300, 100, image.Rect(0, 0, 100, 100)), 90, 90)))
	require.NoError(t, err)
	assert.Equal(t, [2]int{90, 90}, [2]int{frame.Width, frame.Height}, "gif frame smaller than its screen")

	// a picture that fits once turned is kept as it is, with its EXIF, as the browser turns it
	small := withExifOrientation(t, buf.Bytes(), binary.BigEndian, 6) // 40x20 shown as 20x40
	assert.Equal(t, small, resize(small, 25, 45), "fits as shown")
}

// TestService_resizeRejectsDecompressionBomb verifies the dimension-cap defense.
// Builds a tiny GIF that declares 65535x65535 (4 gigapixels) in its logical-screen
// header — image.DecodeConfig reads the dimensions, the int64 product overflows
// any 32-bit int wrap, and resize must refuse before image.Decode allocates ~17 GB
// of pixel memory.
func TestService_resizeRejectsDecompressionBomb(t *testing.T) {
	// minimal GIF87a header with 65535x65535 logical screen, no global color table.
	// Bytes 6-7 are the little-endian width, 8-9 are the little-endian height.
	bomb := []byte{
		'G', 'I', 'F', '8', '7', 'a',
		0xFF, 0xFF,
		0xFF, 0xFF,
		0x00,
		0x00,
		0x00,
		0x3B,
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(bomb))
	require.NoError(t, err, "bomb header must decode at the config level")
	assert.Equal(t, 65535, cfg.Width)
	assert.Equal(t, 65535, cfg.Height)

	assert.Nil(t, resize(bomb, 100, 100), "resize must refuse oversized dimensions before raster decode")
	assert.Nil(t, resize(bomb, 0, 0), "even with no-resize limits, oversized dims must be refused")

	// integration-level: SaveWithID must reject the same bomb without panicking
	// or allocating gigabytes of raster memory.
	store := StoreMock{SaveFunc: func(string, []byte) error { return nil }}
	svc := Service{store: &store, MaxSize: 1500}
	err = svc.SaveWithID("bomb_id", bytes.NewReader(bomb))
	require.Error(t, err, "SaveWithID must reject decompression bomb")
	assert.Equal(t, 0, len(store.SaveCalls()), "rejected bomb must not be stored")
}

// a pixel takes up more memory with 16 bits per channel and in an interlaced png, so such pictures may have fewer pixels
func TestService_tooManyPixels(t *testing.T) {
	const gray, rgb, rgba = 0, 2, 6
	tbl := []struct {
		name                        string
		w, h                        uint32
		depth, colorType, interlace byte
		refused                     bool
	}{
		{"the most pixels", 4096, 4096, 8, rgba, 0, false},
		{"one row more", 4096, 4097, 8, rgba, 0, true},
		{"the most pixels, 16 bits per channel", 4096, 4096, 16, rgba, 0, true},
		{"the most pixels, 16-bit gray", 4096, 4096, 16, gray, 0, true},
		{"the most pixels, interlaced", 4096, 4096, 8, rgba, 1, true},
		{"half of them, 16 bits per channel", 4096, 2048, 16, rgba, 0, false},
		{"half of them, interlaced", 4096, 2048, 8, rgb, 1, false},
		{"half of them, both", 4096, 2048, 16, rgba, 1, true},
		{"a quarter of them, both", 2048, 2048, 16, rgba, 1, false},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			data := pngHeader(tt.w, tt.h, tt.depth, tt.colorType, tt.interlace)
			cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
			require.NoError(t, err)
			assert.Equal(t, tt.refused, tooManyPixels(cfg, format, data))

			// no pixels follow the header, so the picture is refused either way, and the error tells the two apart
			svc := Service{store: &StoreMock{}, ServiceParams: ServiceParams{MaxSize: 1500}}
			err = svc.SaveWithID("id", bytes.NewReader(data))
			require.EqualError(t, err, "image rejected: malformed or exceeds 16777216-pixel safe limit")
			assert.Equal(t, tt.refused, errors.Is(err, ErrTooManyPixels))
		})
	}
}

// the header is not where it belongs, so the limit is the lowest one
func TestService_tooManyPixelsHeaderNotFirst(t *testing.T) {
	text := append([]byte("tEXt"), make([]byte, 20)...)
	chunk := binary.BigEndian.AppendUint32(append([]byte{0, 0, 0, 20}, text...), crc32.ChecksumIEEE(text))
	for _, tt := range []struct {
		h       uint32
		refused bool
	}{{2048, false}, {2049, true}} {
		data := pngHeader(2048, tt.h, 8, 6, 0)
		data = slices.Insert(data, len("\x89PNG\r\n\x1a\n"), chunk...)
		cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
		require.NoError(t, err)
		assert.Equal(t, tt.refused, tooManyPixels(cfg, format, data), "%dx%d", cfg.Width, cfg.Height)
	}
}

// a complete picture, which could be decoded, is refused by its pixels alone
func TestService_tooManyPixelsNotStored(t *testing.T) {
	store := StoreMock{SaveFunc: func(string, []byte) error { return nil }}
	svc := Service{store: &store, ServiceParams: ServiceParams{MaxSize: 1024 * 1024}}
	require.NoError(t, svc.SaveWithID("id", bytes.NewReader(png16(t, 4096, 2048))))
	assert.Len(t, store.SaveCalls(), 1)
	require.ErrorIs(t, svc.SaveWithID("id", bytes.NewReader(png16(t, 4096, 2049))), ErrTooManyPixels)
	assert.Len(t, store.SaveCalls(), 1)
}

// pngHeader returns the start of a png up to its first chunk, the header, which is all that image.DecodeConfig reads
func pngHeader(w, h uint32, depth, colorType, interlace byte) []byte {
	chunk := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32([]byte("IHDR"), w), h)
	chunk = append(chunk, depth, colorType, 0, 0, interlace)
	res := append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0d"), chunk...)
	return binary.BigEndian.AppendUint32(res, crc32.ChecksumIEEE(chunk))
}

// pictures are decoded and scaled one at a time, and garbage is collected after a large or a scaled one
func TestService_resizeOneAtATime(t *testing.T) {
	magic := "resizeOneAtATime" + rand.Text() // the first format registered for a signature is the one used, so each run has its own
	var size image.Point
	checks := 0
	locked := func() {
		checks++
		if decodeLock.TryLock() {
			decodeLock.Unlock()
			t.Error("another picture could be decoded now")
		}
	}
	image.RegisterFormat(magic, magic, func(io.Reader) (image.Image, error) {
		locked()
		return watchedImage{Uniform: image.NewUniform(color.White), size: size, watch: locked}, nil
	}, func(io.Reader) (image.Config, error) {
		return image.Config{ColorModel: color.RGBAModel, Width: size.X, Height: size.Y}, nil
	})
	collected := func(data []byte, limit int) uint32 {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		require.NotNil(t, resize(data, limit, limit))
		runtime.ReadMemStats(&after)
		require.True(t, decodeLock.TryLock(), "the next picture can be decoded")
		decodeLock.Unlock()
		return after.NumForcedGC - before.NumForcedGC
	}

	size = image.Pt(2048, 2048)
	assert.Zero(t, collected([]byte(magic), 0), "a quarter of the pixels a picture may have")
	size = image.Pt(2048, 2049)
	assert.Equal(t, uint32(1), collected([]byte(magic), 0))
	assert.Zero(t, collected(png16(t, 2048, 1024), 0), "a quarter of the pixels a png with 16 bits per channel may have")
	assert.Equal(t, uint32(1), collected(png16(t, 2048, 1025), 0))

	size, checks = image.Pt(8, 8), 0
	assert.Equal(t, uint32(1), collected([]byte(magic), 4), "scaled")
	assert.Greater(t, checks, 1, "seen while decoded and while scaled")
}

// png16 returns a complete black png with 16 bits per channel
func png16(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, image.NewGray16(image.Rect(0, 0, w, h))))
	return buf.Bytes()
}

// watchedImage is a picture of one color that calls watch when its size is asked for, as scaling does
type watchedImage struct {
	*image.Uniform
	size  image.Point
	watch func()
}

func (i watchedImage) Bounds() image.Rectangle {
	i.watch()
	return image.Rectangle{Max: i.size}
}

// TestService_resizeRejectsManyScanJPEG verifies the scan cap. A progressive jpeg may
// repeat a scan any number of times, a scan that adds nothing takes a dozen bytes, and
// image.Decode passes over every block of the picture for each of them, so resize must
// refuse the file before image.Decode spends that time.
func TestService_resizeRejectsManyScanJPEG(t *testing.T) {
	allowed, bomb := manyScanJPEG(maxJPEGScans), manyScanJPEG(maxJPEGScans+1)

	// sanity: both files are well-formed jpegs, only the number of scans gets one refused
	for _, data := range [][]byte{allowed, bomb} {
		_, format, err := image.Decode(bytes.NewReader(data))
		require.NoError(t, err, "the file must decode when the scan cap is not applied")
		require.Equal(t, "jpeg", format)
	}

	assert.Equal(t, allowed, resize(allowed, 100, 100), "jpeg with the allowed number of scans must pass")
	assert.Nil(t, resize(bomb, 100, 100), "resize must refuse a jpeg with too many scans")
	assert.Nil(t, resize(bomb, 0, 0), "even with no-resize limits, too many scans must be refused")

	// the scans are counted before the full decode: refusing a picture of the largest allowed size must not
	// allocate the memory a decode of it takes, 64 MB for the coefficients of a progressive 4096x4096 picture
	large := manyScanJPEGSized(maxJPEGScans+1, 4096, 4096)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	refused := resize(large, 100, 100)
	runtime.ReadMemStats(&after)
	assert.Nil(t, refused)
	assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(8<<20), "refused before the full decode starts")

	// integration-level: SaveWithID refuses the file with the error a client already gets
	// for a picture over the pixel limit, and stores nothing
	store := StoreMock{SaveFunc: func(string, []byte) error { return nil }}
	svc := Service{store: &store, MaxSize: 1500}
	err := svc.SaveWithID("bomb_id", bytes.NewReader(bomb))
	require.EqualError(t, err, "image rejected: malformed or exceeds 16777216-pixel safe limit")
	assert.Empty(t, store.SaveCalls(), "rejected file must not be stored")

	require.NoError(t, svc.SaveWithID("allowed_id", bytes.NewReader(allowed)))
	require.Len(t, store.SaveCalls(), 1)
	assert.Equal(t, allowed, store.SaveCalls()[0].Img)
}

// manyScanJPEG builds an 8x8 grayscale progressive jpeg with the given number of scans,
// each of them an AC refinement scan that changes nothing. The standard library can't
// encode a progressive jpeg, so the segments are written by hand.
func manyScanJPEG(scans int) []byte { return manyScanJPEGSized(scans, 8, 8) }

// manyScanJPEGSized is manyScanJPEG with the declared picture size set. The scans cover one
// block only, so a size above 8x8 gives a file whose header is right and whose scans are not
// enough for the picture.
func manyScanJPEGSized(scans, width, height int) []byte {
	segment := func(marker byte, payload ...byte) []byte {
		return append([]byte{0xff, marker, 0, byte(len(payload) + 2)}, payload...)
	}

	res := []byte{0xff, 0xd8} // SOI
	// DQT: 8-bit table 0, all ones
	res = append(res, segment(0xdb, append([]byte{0x00}, bytes.Repeat([]byte{1}, 64)...)...)...)
	// SOF2 (progressive): 8-bit samples, 8x8, one component without subsampling, table 0
	res = append(res, segment(0xc2, 8, byte(height>>8), byte(height), byte(width>>8), byte(width), 1, 1, 0x11, 0)...)
	// DHT: AC table 0, its only code is one bit long and means "end of band" for a run of blocks
	res = append(res, segment(0xc4, append(append([]byte{0x10, 1}, make([]byte, 15)...), 0xe0)...)...)
	for range scans {
		res = append(res, segment(0xda, 1, 1, 0x00, 1, 63, 0x10)...) // SOS: refine coefficients 1..63
		res = append(res, 0, 0)                                      // one end-of-band run, covers the only block
	}
	return append(res, 0xff, 0xd9) // EOI
}

// baselineJPEG encodes a 16x16 grayscale picture with the standard library encoder. The
// pattern is busy enough for the entropy-coded data to hold stuffed ff bytes.
func baselineJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, 16, 16))
	for i := range img.Pix {
		img.Pix[i] = byte(i * i * 37)
	}
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: 100}))
	require.True(t, bytes.Contains(buf.Bytes(), []byte{0xff, 0x00}), "the encoded file must hold a stuffed byte")
	return buf.Bytes()
}

func TestJpegScans(t *testing.T) {
	baseline := baselineJPEG(t)
	circles, err := os.ReadFile("testdata/circles.jpg")
	require.NoError(t, err)

	// a comment segment right after SOI with bytes that look like 200 scans and an end of image
	comment := append([]byte{0xff, 0xfe, 0x01, 0x94}, bytes.Repeat([]byte{0xff, 0xda}, 200)...)
	comment = append(comment, 0xff, 0xd9)
	commented := append([]byte{0xff, 0xd8}, append(comment, manyScanJPEG(3)[2:]...)...)

	// a scan header the walker skips by its length, so the bytes after it are entropy-coded data
	soi, sos, eoi := []byte{0xff, 0xd8}, []byte{0xff, 0xda, 0x00, 0x02}, []byte{0xff, 0xd9}
	join := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

	tbl := []struct {
		name  string
		data  []byte
		scans int
	}{
		{"baseline from the standard library encoder", baseline, 1},
		{"baseline file from another encoder", circles, 1},
		{"progressive with many scans", manyScanJPEG(42), 42},
		{"markers inside a comment segment are not counted", commented, 3},
		// what follows EOI reads as a segment of a length that fits and then as 200 scans, so only the stop at
		// EOI keeps them out of the count
		{"data after the end of image is not counted",
			append(append(manyScanJPEG(3), 0x00, 0x02), bytes.Repeat([]byte{0xff, 0xda, 0x00, 0x02}, 200)...), 3},
		{"stuffed byte in a scan", join(soi, sos, []byte{0x5a, 0xff, 0x00}, sos, eoi), 2},
		{"restart marker in a scan", join(soi, sos, []byte{0x5a, 0xff, 0xd0, 0x34}, sos, eoi), 2},
		{"fill bytes before a marker", join(soi, sos, []byte{0x5a, 0xff, 0xff}, sos, eoi), 2},
		{"extraneous bytes between segments", join(soi, []byte{0x01, 0x02}, sos, eoi), 1},
		{"segment length below two", join(soi, []byte{0xff, 0xda, 0x00, 0x00}, sos, sos, eoi), 1},
		{"segment length past the end", join(soi, []byte{0xff, 0xda, 0xff, 0xff}, sos, eoi), 1},
		{"cut in the segment length", join(soi, []byte{0xff, 0xda, 0x00}), 1},
		{"soi only", soi, 0},
		{"empty", nil, 0},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.scans, jpegScans(tt.data))
		})
	}

	// the segments the walker skips are skipped by the decoder too, the picture stays acceptable
	_, _, err = image.Decode(bytes.NewReader(commented))
	require.NoError(t, err)
	assert.Equal(t, commented, resize(commented, 100, 100), "marker-like bytes in a comment must not get a jpeg refused")
	assert.Equal(t, baseline, resize(baseline, 100, 100), "an ordinary baseline jpeg must pass")

	many := manyScanJPEG(200)
	assert.Zero(t, testing.AllocsPerRun(10, func() { jpegScans(many) }), "the walk must not allocate")
}

// TestJpegScansTruncated cuts valid files at every length. The walker must stop without a
// panic and never count more than the whole file holds, and resize must refuse every cut
// file: the walker passing a cut file does not get it stored, the full decode refuses it.
func TestJpegScansTruncated(t *testing.T) {
	files := map[string][]byte{
		"baseline":          baselineJPEG(t),
		"progressive":       manyScanJPEG(5),
		"over the scan cap": manyScanJPEG(maxJPEGScans + 1),
	}
	for name, data := range files {
		t.Run(name, func(t *testing.T) {
			full := jpegScans(data)
			for n := range len(data) {
				cut := data[:n]
				assert.LessOrEqual(t, jpegScans(cut), full, "cut at %d", n)
				assert.Nil(t, resize(cut, 100, 100), "cut at %d", n)
			}
		})
	}
}

func TestGetProportionalSizes(t *testing.T) {
	tbl := []struct {
		inpW, inpH     int
		limitW, limitH int
		resW, resH     int
	}{
		{10, 20, 50, 25, 10, 20},
		{400, 200, 50, 25, 50, 25},
		{100, 100, 50, 25, 25, 25},
		{100, 200, 50, 25, 12, 25},
		{100, 51, 50, 25, 50, 25}, // 25.5 high, which is rounded down to the limit
		{3000, 2, 2400, 900, 2400, 1},
		{3000, 1, 2400, 900, 2400, 0},
		{1, 1000, 2400, 900, 0, 900},
	}

	for i, tt := range tbl {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			resW, resH := getProportionalSizes(tt.inpW, tt.inpH, tt.limitW, tt.limitH)
			assert.Equal(t, tt.resW, resW, "width")
			assert.Equal(t, tt.resH, resH, "height")
		})
	}
}
