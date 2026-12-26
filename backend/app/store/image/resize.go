package image

import (
	"bytes"
	"fmt"
	"image"
	_ "image/gif"  // register gif decoder
	_ "image/jpeg" // register jpeg decoder
	"image/png"
	"io"
	"net/http"
	"runtime"
	"sync"

	log "github.com/go-pkgz/lgr"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // register webp decoder so DecodeConfig accepts what readAndValidateImage allows
)

// maxImagePixels caps the declared pixel count of an image before any raster decode
// is allowed. Without this, a tiny compressed "decompression bomb" image declaring
// e.g. 65535x65535 px would force image.Decode to allocate gigabytes of pixel memory
// and OOM the service on a single comment upload. 16 MP covers any realistic image
// (~4096x4096) while keeping peak allocation bounded.
const maxImagePixels = 16 * 1024 * 1024

// ErrTooManyPixels is returned for a picture with more pixels than pixelLimit. A malformed one is refused with the same text
// and another error
var ErrTooManyPixels = fmt.Errorf("image rejected: malformed or exceeds %d-pixel safe limit", maxImagePixels)

// decodeLock lets one picture be decoded and scaled at a time, so the memory this takes does not add up
var decodeLock sync.Mutex

// maxJPEGScans caps the number of scans of a jpeg before the full decode is allowed.
// The pixel cap bounds memory, not time: a progressive jpeg may carry any number of
// scans, the decoder passes over every block of the picture for each of them, and a
// scan that adds nothing takes a few dozen bytes, so a 5 MB upload declaring 4096x4096
// px would keep a core busy for hours. Encoders write about ten scans.
const maxJPEGScans = 32

// prepareImage calls readAndValidateImage and resize on provided image.
func (s *Service) prepareImage(r io.Reader) ([]byte, error) {
	data, err := readAndValidateImage(r, s.MaxSize)
	if err != nil {
		return nil, fmt.Errorf("can't load image: %w", err)
	}

	resized := resize(data, s.MaxWidth, s.MaxHeight)
	if resized == nil {
		if cfg, format, e := image.DecodeConfig(bytes.NewReader(data)); e == nil && tooManyPixels(cfg, format, data) {
			return nil, ErrTooManyPixels
		}
		return nil, fmt.Errorf("image rejected: malformed or exceeds %d-pixel safe limit", maxImagePixels)
	}
	return resized, nil
}

// resize validates an image and, if needed, re-encodes it to fit within the given
// pixel limits preserving aspect ratio. Returns nil for malformed input or for
// declared dimensions exceeding maxImagePixels so attacker payloads (decompression
// bombs) never reach the store, and for a jpeg with more than maxJPEGScans scans, which
// would keep the decoder busy instead. With limit <= 0 or when the image already fits,
// the original bytes are returned verbatim so animated GIFs and other multi-frame
// formats round-trip without being flattened to one frame.
//
// Validation uses image.DecodeConfig (cheap — declares dimensions, allocates nothing)
// before any full image.Decode, so a 100 KB compressed image declaring 65535x65535 px
// is rejected without ever materializing the raster.
func resize(data []byte, limitW, limitH int) []byte {
	if len(data) == 0 {
		return nil
	}

	// validate format and dimensions without allocating pixel memory.
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		log.Printf("[WARN] can't decode image config, %s", err)
		return nil
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || tooManyPixels(cfg, format, data) {
		log.Printf("[WARN] %s image of %dx%d exceeds safe limit", format, cfg.Width, cfg.Height)
		return nil
	}
	if format == "jpeg" {
		if scans := jpegScans(data); scans > maxJPEGScans {
			log.Printf("[WARN] jpeg with %d scans exceeds safe limit", scans)
			return nil
		}
	}

	// dimensions are bounded — full decode is now safe to allocate. Decode also
	// validates the raster body: a header that DecodeConfig accepts but with a
	// corrupt or truncated payload would slip through if we returned early on the
	// no-resize path without ever touching the pixels. Decode unconditionally,
	// then either return the original bytes (no resize needed, multi-frame intact)
	// or the re-encoded result.
	large := int64(cfg.Width)*int64(cfg.Height) > pixelLimit(format, data)/4
	decodeLock.Lock()
	defer func() {
		if large {
			runtime.GC() // the next picture would otherwise add to the memory of this one
		}
		decodeLock.Unlock()
	}()
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		log.Printf("[WARN] can't decode image after dim-check, %s", err)
		return nil
	}

	// a jpeg's EXIF orientation turns or mirrors it as shown, which the png made below has no place for: the
	// fit is checked on the picture as shown, and a resized one is turned upright first
	orientation := 1
	if format == "jpeg" {
		if tiff, readable := jpegExif(data); readable {
			if o := readExif(tiff).orientation; o >= 2 && o <= 8 {
				orientation = o
			}
		}
	}
	shownW, shownH := cfg.Width, cfg.Height
	if orientation >= 5 { // 5 to 8 turn the picture by a quarter
		shownW, shownH = shownH, shownW
	}
	if limitW <= 0 || limitH <= 0 || (shownW <= limitW && shownH <= limitH) {
		return data // the original keeps its EXIF, so it is shown turned as before
	}
	if src.Bounds().Empty() {
		return data // the first frame of a gif can be empty, and the frames after it are not decoded
	}

	// scaled as stored to the size it is shown at, turned by a quarter when the orientation does, and then turned
	// upright, which is cheap at the new size. The size is the decoded picture's, as a gif's first frame can be
	// smaller than its screen
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	if orientation >= 5 {
		w, h = h, w
	}
	newW, newH := getProportionalSizes(w, h, limitW, limitH)
	scaler := draw.Interpolator(draw.CatmullRom)
	if newW == 0 || newH == 0 {
		// thinner than a pixel at the new size: it keeps one, and a simpler filter limits the memory scaling takes
		newW, newH = max(newW, 1), max(newH, 1)
		scaler = draw.ApproxBiLinear
	}
	if orientation >= 5 {
		newW, newH = newH, newW
	}
	large = true // scaling can take more memory than the picture itself
	m := image.NewRGBA(image.Rect(0, 0, newW, newH))
	scaler.Scale(m, m.Bounds(), src, src.Bounds(), draw.Src, nil)
	m = orient(m, orientation)

	var out bytes.Buffer
	if err = png.Encode(&out, m); err != nil {
		log.Printf("[WARN] can't encode resized image to png, %s", err)
		return data // fall back to the validated original
	}
	return out.Bytes()
}

// tooManyPixels reports whether a picture has more pixels than pixelLimit
func tooManyPixels(cfg image.Config, format string, data []byte) bool {
	// in int64, as on 32-bit builds the int product of the dimensions can wrap below the limit
	return int64(cfg.Width)*int64(cfg.Height) > pixelLimit(format, data)
}

// pixelLimit returns how many pixels a picture may have: maxImagePixels, and half of it for a png with 16 bits per
// channel and for an interlaced one, as a pixel of these takes twice the memory while the picture is decoded
func pixelLimit(format string, data []byte) int64 {
	limit := int64(maxImagePixels)
	if format == "png" {
		// the header is the first chunk of a png; the decoder takes one with another chunk before it, and that one gets
		// the lowest limit
		header := len(data) > 28 && string(data[12:16]) == "IHDR"
		if !header || data[24] == 16 { // bits per channel
			limit /= 2
		}
		if !header || data[28] != 0 { // interlace method
			limit /= 2
		}
	}
	return limit
}

// orient returns the picture as its EXIF orientation shows it: 2 to 8 mirror it, turn it, or both, and 1 or any
// other value returns it as it is
func orient(in *image.RGBA, orientation int) *image.RGBA {
	if orientation < 2 || orientation > 8 {
		return in
	}
	w, h := in.Bounds().Dx(), in.Bounds().Dy()

	dw, dh := w, h
	if orientation >= 5 {
		dw, dh = h, w
	}
	out := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := range dh {
		for x := range dw {
			var sx, sy int // the source pixel shown at x, y
			switch orientation {
			case 2: // mirrored left to right
				sx, sy = w-1-x, y
			case 3: // turned half a turn
				sx, sy = w-1-x, h-1-y
			case 4: // mirrored top to bottom
				sx, sy = x, h-1-y
			case 5: // mirrored along the main diagonal
				sx, sy = y, x
			case 6: // turned a quarter clockwise
				sx, sy = y, h-1-x
			case 7: // mirrored along the other diagonal
				sx, sy = w-1-y, h-1-x
			case 8: // turned a quarter counterclockwise
				sx, sy = w-1-y, x
			}
			si, di := in.PixOffset(sx, sy), out.PixOffset(x, y)
			copy(out.Pix[di:di+4], in.Pix[si:si+4])
		}
	}
	return out
}

// jpegScans returns the number of scans (SOS segments) image.Decode would process in a
// jpeg, without decoding anything. It follows the segments the way the decoder does: a
// segment is skipped by its declared length, entropy-coded data up to the next marker,
// and nothing after EOI is read, so marker-like bytes in metadata, in an embedded
// thumbnail or past the end of the image are not counted. Every step moves forward by at
// least one byte, so the walk is linear in the size of data. On input the decoder
// refuses, such as a file cut short, it returns the count up to that point: the full
// decode that follows refuses that file anyway.
func jpegScans(data []byte) (scans int) {
	const (
		rst0Marker = 0xd0 // restart markers RST0..RST7 have no length and no payload
		rst7Marker = 0xd7
		eoiMarker  = 0xd9
		sosMarker  = 0xda
	)

	for i := 2; i+1 < len(data); { // starts after SOI
		marker := data[i+1]
		switch {
		case data[i] != 0xff: // entropy-coded data of a scan, or extraneous bytes
			i++
		case marker == 0xff: // fill byte in front of a marker
			i++
		case marker == 0x00 || (marker >= rst0Marker && marker <= rst7Marker): // stuffed ff in a scan, restart
			i += 2
		case marker == eoiMarker:
			return scans
		default:
			if marker == sosMarker {
				scans++
			}
			if i+3 >= len(data) { // the segment length is cut off
				return scans
			}
			// the length counts its own two bytes; the decoder refuses a shorter one or a
			// segment that runs past the end of data
			n := int(data[i+2])<<8 | int(data[i+3])
			if n < 2 || n > len(data)-i-2 {
				return scans
			}
			i += 2 + n
		}
	}
	return scans
}

// getProportionalSizes returns width and height resized by both dimensions proportionally, 0 for a side below one pixel
func getProportionalSizes(srcW, srcH, limitW, limitH int) (resW, resH int) {
	if srcW <= limitW && srcH <= limitH {
		return srcW, srcH
	}

	ratioW := float64(srcW) / float64(limitW)
	propH := float64(srcH) / ratioW

	ratioH := float64(srcH) / float64(limitH)
	propW := float64(srcW) / ratioH

	if propH >= float64(limitH)+1 { // as a float, since an int of a 32-bit build can be too small for it
		return int(propW), limitH
	}

	return limitW, int(propH)
}

// check if file f is a valid image format, i.e. gif, png, jpeg or webp and reads up to maxSize.
func readAndValidateImage(r io.Reader, maxSize int) ([]byte, error) {
	isValidImage := func(b []byte) bool {
		ct := http.DetectContentType(b)
		return ct == "image/gif" || ct == "image/png" || ct == "image/jpeg" || ct == "image/webp"
	}

	lr := io.LimitReader(r, int64(maxSize)+1)
	data, err := io.ReadAll(lr)
	if err != nil {
		return nil, err
	}

	if len(data) > maxSize {
		return nil, fmt.Errorf("file is too large (limit=%d)", maxSize)
	}

	// read header first to check the format. http.DetectContentType inspects up
	// to the first 512 bytes, but a smaller body is fine — pass the whole slice
	// rather than panicking on a fixed-size sub-slice.
	header := data
	if len(header) > 512 {
		header = header[:512]
	}
	if !isValidImage(header) {
		return nil, fmt.Errorf("file format not allowed")
	}

	return data, nil
}
