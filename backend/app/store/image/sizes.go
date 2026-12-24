package image

import (
	"bytes"
	"encoding/binary"
	"image"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// SizedClass marks an image SetSizes gave its width and height to, so the widget can tell it
// from one whose commenter set a size
const SizedClass = "sized"

// maxSizedPictures caps how many different pictures SetSizes reads from the store for one comment, so
// a comment pointing at many big uploads can't make it read them all on every preview
const maxSizedPictures = 32

// SetSizes gives every image in the comment html that is in the store its width and height as a browser
// shows it, so the widget can reserve its space before loading it and the text below doesn't move when
// it loads. The widget scales a sized image down to its own limits when it draws the comment.
//
// Uploaded images are in the store from the upload on; a proxied one only once SubmitExternal has fetched it for
// a posted or previewed comment, which needs CacheExternal. An image with a width or height of its own is left as
// it is, and so is any picture past the first maxSizedPictures different ones.
func (s *Service) SetSizes(commentHTML string) string {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(commentHTML))
	if err != nil {
		return commentHTML
	}
	type size struct {
		width, height int
		ok            bool
	}
	sizes := map[string]size{} // a comment can show one picture many times, so each is read once
	doc.Find("img").Each(func(_ int, sl *goquery.Selection) {
		src, ok := sl.Attr("src")
		// a picture url anywhere else in src, such as in the query of an external thumbnail, is not the image loaded
		if !ok || (!strings.HasPrefix(src, s.ImageAPI) && !strings.HasPrefix(src, s.ProxyAPI+"?")) {
			return
		}
		if _, ok = sl.Attr("width"); ok {
			return
		}
		if _, ok = sl.Attr("height"); ok {
			return
		}
		for _, id := range s.srcImageIDs(src, true) {
			sz, seen := sizes[id]
			if !seen && len(sizes) >= maxSizedPictures {
				return
			}
			if !seen {
				sz.width, sz.height, sz.ok = s.shownSize(id)
				sizes[id] = sz
			}
			if !sz.ok {
				continue
			}
			w, h := sz.width, sz.height
			sl.SetAttr("width", strconv.Itoa(w))
			sl.SetAttr("height", strconv.Itoa(h))
			// the sanitizer keeps no other class on an image, and drops a class attribute holding more than this one
			sl.SetAttr("class", SizedClass)
			return
		}
	})
	res, err := doc.Find("body").Html()
	if err != nil {
		return commentHTML
	}
	return res
}

// shownSize returns the size of the stored image with the given id as a browser shows it, turned by the
// EXIF orientation of a jpeg. An image some browser may draw at another size than the one in its file
// is not sized: a png or webp whose EXIF orientation turns it a quarter, as browsers differ on whether
// they turn it; a jpeg or png whose EXIF pixel dimensions differ from its size, which browsers may take
// as a density to scale it by; a jpeg whose segments can't be walked to its EXIF; and a gif whose first
// frame doesn't cover its logical screen, which some browsers draw at the frame's size.
func (s *Service) shownSize(id string) (width, height int, ok bool) {
	data, err := s.store.Load(id)
	if err != nil {
		return 0, 0, false
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, false
	}
	width, height = cfg.Width, cfg.Height
	if format == "gif" && !gifFrameCoversScreen(data, width, height) {
		return 0, 0, false
	}
	tiff, readable := pictureExif(data, format)
	if !readable {
		return 0, 0, false
	}
	tags := readExif(tiff)
	if (format == "jpeg" || format == "png") && (tags.pixelWidth > 0 || tags.pixelHeight > 0) &&
		(tags.pixelWidth != width || tags.pixelHeight != height) && (tags.pixelWidth != height || tags.pixelHeight != width) {
		return 0, 0, false
	}
	if tags.orientation >= 5 { // 5 to 8 turn the picture by a quarter
		if format != "jpeg" {
			return 0, 0, false
		}
		width, height = height, width
	}
	return width, height, true
}

// gifFrameCoversScreen reports whether the first frame of a gif covers its logical screen of the given
// size, which is what browsers agree to draw it at. It reads the frame's place from the image
// descriptor, stepping over the color table and extensions before it, and decodes no pixels.
func gifFrameCoversScreen(data []byte, width, height int) bool {
	const (
		headerLen      = 6 + 7 // signature and version, logical screen descriptor
		extensionIntro = 0x21
		imageSeparator = 0x2c
	)
	if len(data) < headerLen {
		return false
	}
	i := headerLen
	if flags := data[10]; flags&0x80 != 0 { // global color table
		i += 3 << (flags&0x07 + 1)
	}
	for i < len(data) {
		switch data[i] {
		case imageSeparator:
			if i+9 > len(data) {
				return false
			}
			le := binary.LittleEndian
			left, top := int(le.Uint16(data[i+1:])), int(le.Uint16(data[i+3:]))
			w, h := int(le.Uint16(data[i+5:])), int(le.Uint16(data[i+7:]))
			return left == 0 && top == 0 && w == width && h == height
		case extensionIntro: // introducer, label, then data sub-blocks up to an empty one
			i += 2
			for i < len(data) && data[i] != 0 {
				i += 1 + int(data[i])
			}
			i++
		default:
			return false
		}
	}
	return false
}
