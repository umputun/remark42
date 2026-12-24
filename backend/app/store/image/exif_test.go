package image

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/jpeg"
	"image/png"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPNGAndWebPOrientation(t *testing.T) {
	webpOrientation := func(data []byte) int { return readExif(webpExif(data)).orientation }
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, image.NewGray(image.Rect(0, 0, 8, 8))))
	plain := buf.Bytes()
	assert.Equal(t, 0, readExif(pngExif(plain)).orientation, "no eXIf")
	turned := withPNGExifOrientation(t, plain, 6)
	_, format, err := image.DecodeConfig(bytes.NewReader(turned))
	require.NoError(t, err, "the chunk leaves a valid png")
	assert.Equal(t, 6, pictureExifTags(turned, format).orientation)
	late := append(append(append([]byte{}, plain[:len(plain)-12]...), pngChunk("eXIf", exifTIFF(binary.BigEndian, 6))...), plain[len(plain)-12:]...)
	assert.Equal(t, 0, readExif(pngExif(late)).orientation, "eXIf after IDAT does not count")

	riff := func(chunks ...[]byte) []byte {
		body := []byte("WEBP")
		for _, c := range chunks {
			body = append(body, c...)
		}
		return append(binary.LittleEndian.AppendUint32([]byte("RIFF"), uint32(len(body))), body...) //nolint:gosec // a few bytes
	}
	chunk := func(kind string, data []byte) []byte {
		c := binary.LittleEndian.AppendUint32([]byte(kind), uint32(len(data))) //nolint:gosec // a few bytes
		c = append(c, data...)
		if len(data)%2 == 1 {
			c = append(c, 0)
		}
		return c
	}
	assert.Equal(t, 0, webpOrientation(riff(chunk("VP8X", make([]byte, 10)))), "no EXIF")
	assert.Equal(t, 8, webpOrientation(riff(chunk("VP8X", make([]byte, 10)), chunk("ICCP", []byte{1, 2, 3}),
		chunk("EXIF", exifTIFF(binary.LittleEndian, 8)))), "after an odd-sized chunk")
	assert.Equal(t, 6, webpOrientation(riff(chunk("EXIF", append([]byte("Exif\x00\x00"), exifTIFF(binary.BigEndian, 6)...)))),
		"with the jpeg-style header")
	full := riff(chunk("EXIF", exifTIFF(binary.BigEndian, 6)))
	for n := range len(turned) - 1 { // a file cut anywhere is read without a panic
		_ = webpOrientation(full[:min(n, len(full))])
		_ = readExif(pngExif(turned[:n])).orientation
	}
}

func TestJpegOrientation(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, 8, 8)), nil))
	plain := buf.Bytes()
	assert.Equal(t, 0, jpegExifTags(plain).orientation, "no exif")
	for _, o := range []uint16{1, 5, 6, 8} {
		assert.Equal(t, int(o), jpegExifTags(withExifOrientation(t, plain, binary.BigEndian, o)).orientation, "big endian %d", o)
		assert.Equal(t, int(o), jpegExifTags(withExifOrientation(t, plain, binary.LittleEndian, o)).orientation, "little endian %d", o)
	}
	assert.Equal(t, 0, jpegExifTags(withExifOrientation(t, plain, binary.BigEndian, 9)).orientation, "out of range")
	tags := jpegExifTags(withExifTIFF(t, plain, exifTIFFWithPixels(binary.BigEndian, 8, 70000, 300)))
	assert.Equal(t, exifTags{orientation: 8, pixelWidth: 70000, pixelHeight: 300}, tags, "big endian, LONG and SHORT")
	tags = jpegExifTags(withExifTIFF(t, plain, exifTIFFWithPixels(binary.LittleEndian, 3, 640, 480)))
	assert.Equal(t, exifTags{orientation: 3, pixelWidth: 640, pixelHeight: 480}, tags, "little endian")
	assert.Equal(t, 0, readExif(exifTIFFOrientationAs(binary.BigEndian, 4, 1)).orientation, "LONG")
	assert.Equal(t, 0, readExif(exifTIFFOrientationAs(binary.LittleEndian, 3, 2)).orientation, "two SHORTs")
	assert.Equal(t, 6, readExif(exifTIFFOrientationAs(binary.LittleEndian, 3, 1)).orientation, "one SHORT")
	full := exifTIFFWithPixels(binary.LittleEndian, 3, 640, 480)
	for n := range len(full) { // a structure cut anywhere is read without a panic
		readExif(full[:n])
	}
	turned := withExifOrientation(t, plain, binary.BigEndian, 6)
	for n := range len(turned) - 1 { // a file cut anywhere is read without a panic
		_ = jpegExifTags(turned[:n]).orientation
	}
}

// jpegExifTags reads the EXIF tags of a jpeg
func jpegExifTags(data []byte) exifTags {
	tiff, _ := jpegExif(data)
	return readExif(tiff)
}

// pictureExifTags reads the EXIF tags of a picture
func pictureExifTags(data []byte, format string) exifTags {
	tiff, _ := pictureExif(data, format)
	return readExif(tiff)
}

// exifTIFF returns a TIFF structure with IFD0 holding one orientation entry
func exifTIFF(order binary.AppendByteOrder, orientation uint16) []byte {
	tiff := []byte("II")
	if order == binary.AppendByteOrder(binary.BigEndian) {
		tiff = []byte("MM")
	}
	tiff = order.AppendUint16(tiff, 42)
	tiff = order.AppendUint32(tiff, 8)           // IFD0 right after the header
	tiff = order.AppendUint16(tiff, 1)           // one entry
	tiff = order.AppendUint16(tiff, 0x0112)      // orientation
	tiff = order.AppendUint16(tiff, 3)           // SHORT
	tiff = order.AppendUint32(tiff, 1)           // one value
	tiff = order.AppendUint16(tiff, orientation) // the value, left-justified in four bytes
	return append(tiff, 0, 0, 0, 0, 0, 0)        // padding, then no next IFD
}

// exifTIFFWithPixels returns a TIFF structure with IFD0 holding the orientation and a pointer to an Exif
// IFD holding PixelXDimension as a LONG and PixelYDimension as a SHORT
func exifTIFFWithPixels(order binary.AppendByteOrder, orientation uint16, pixW uint32, pixH uint16) []byte {
	tiff := []byte("II")
	if order == binary.AppendByteOrder(binary.BigEndian) {
		tiff = []byte("MM")
	}
	tiff = order.AppendUint16(tiff, 42)
	tiff = order.AppendUint32(tiff, 8)
	tiff = order.AppendUint16(tiff, 2)
	tiff = order.AppendUint16(tiff, 0x0112) // orientation, SHORT
	tiff = order.AppendUint16(tiff, 3)
	tiff = order.AppendUint32(tiff, 1)
	tiff = order.AppendUint16(tiff, orientation)
	tiff = append(tiff, 0, 0)
	tiff = order.AppendUint16(tiff, 0x8769) // Exif IFD pointer, LONG
	tiff = order.AppendUint16(tiff, 4)
	tiff = order.AppendUint32(tiff, 1)
	tiff = order.AppendUint32(tiff, 8+2+2*12+4) // right after IFD0 and its next-IFD offset
	tiff = append(tiff, 0, 0, 0, 0)
	tiff = order.AppendUint16(tiff, 2)
	tiff = order.AppendUint16(tiff, 0xa002) // PixelXDimension, LONG
	tiff = order.AppendUint16(tiff, 4)
	tiff = order.AppendUint32(tiff, 1)
	tiff = order.AppendUint32(tiff, pixW)
	tiff = order.AppendUint16(tiff, 0xa003) // PixelYDimension, SHORT
	tiff = order.AppendUint16(tiff, 3)
	tiff = order.AppendUint32(tiff, 1)
	tiff = order.AppendUint16(tiff, pixH)
	return append(tiff, 0, 0, 0, 0, 0, 0)
}

// exifTIFFOrientationAs returns a TIFF structure with IFD0 holding orientation 6 as an entry of the
// given type and count, the value in the first two or four bytes of the value field
func exifTIFFOrientationAs(order binary.AppendByteOrder, typ uint16, count uint32) []byte {
	const value = 6
	tiff := []byte("II")
	if order == binary.AppendByteOrder(binary.BigEndian) {
		tiff = []byte("MM")
	}
	tiff = order.AppendUint16(tiff, 42)
	tiff = order.AppendUint32(tiff, 8)
	tiff = order.AppendUint16(tiff, 1)
	tiff = order.AppendUint16(tiff, 0x0112)
	tiff = order.AppendUint16(tiff, typ)
	tiff = order.AppendUint32(tiff, count)
	if typ == 4 {
		tiff = order.AppendUint32(tiff, value)
	} else {
		tiff = order.AppendUint16(tiff, value)
		tiff = append(tiff, 0, 0)
	}
	return append(tiff, 0, 0, 0, 0)
}

// withExifTIFF returns the jpeg with an Exif APP1 segment holding the TIFF structure put in after SOI
func withExifTIFF(t *testing.T, jpg, tiff []byte) []byte {
	t.Helper()
	seg := append([]byte("Exif\x00\x00"), tiff...)
	require.True(t, bytes.HasPrefix(jpg, []byte{0xff, 0xd8}))
	res := append([]byte{0xff, 0xd8, 0xff, 0xe1, byte((len(seg) + 2) >> 8), byte(len(seg) + 2)}, seg...)
	return append(res, jpg[2:]...)
}

// withExifOrientation returns the jpeg with an Exif APP1 segment holding the orientation put in after SOI
func withExifOrientation(t *testing.T, jpg []byte, order binary.AppendByteOrder, orientation uint16) []byte {
	t.Helper()
	seg := append([]byte("Exif\x00\x00"), exifTIFF(order, orientation)...)
	require.True(t, bytes.HasPrefix(jpg, []byte{0xff, 0xd8}))
	res := append([]byte{0xff, 0xd8, 0xff, 0xe1, byte((len(seg) + 2) >> 8), byte(len(seg) + 2)}, seg...)
	return append(res, jpg[2:]...)
}

// pngChunk returns a png chunk with its length and crc
func pngChunk(kind string, data []byte) []byte {
	c := binary.BigEndian.AppendUint32(nil, uint32(len(data))) //nolint:gosec // a few bytes
	c = append(append(c, kind...), data...)
	return binary.BigEndian.AppendUint32(c, crc32.ChecksumIEEE(c[4:]))
}

// withPNGExif returns the png with an eXIf chunk holding the TIFF structure put in after IHDR
func withPNGExif(t *testing.T, img, tiff []byte) []byte {
	t.Helper()
	ihdrEnd := 8 + 8 + 13 + 4 // signature, IHDR length and type, its data, its crc
	require.Equal(t, "IHDR", string(img[12:16]))
	return append(append(append([]byte{}, img[:ihdrEnd]...), pngChunk("eXIf", tiff)...), img[ihdrEnd:]...)
}

// withPNGExifOrientation returns the png with an eXIf chunk holding the orientation put in after IHDR
func withPNGExifOrientation(t *testing.T, img []byte, orientation uint16) []byte {
	t.Helper()
	return withPNGExif(t, img, exifTIFF(binary.BigEndian, orientation))
}
