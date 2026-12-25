package image

import (
	"bytes"
	"encoding/binary"
)

// exifTags holds the EXIF tags that change how big a browser shows a picture; zero means absent
type exifTags struct {
	orientation             int // 1 to 8
	pixelWidth, pixelHeight int // PixelXDimension and PixelYDimension
}

// readExif reads the orientation from IFD0 of a TIFF structure, and the pixel dimensions from the Exif
// IFD it points to
func readExif(tiff []byte) (tags exifTags) {
	if len(tiff) < 8 {
		return tags
	}
	var order binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return tags
	}
	// value returns a single SHORT or LONG held in the value field of an entry, or 0. Browsers read
	// the orientation only as a single SHORT, so shortOnly leaves a LONG out.
	value := func(entry []byte, shortOnly bool) int {
		if order.Uint32(entry[4:]) != 1 {
			return 0
		}
		switch typ := order.Uint16(entry[2:]); {
		case typ == 3: // SHORT
			return int(order.Uint16(entry[8:]))
		case typ == 4 && !shortOnly: // LONG
			return int(order.Uint32(entry[8:]) & 0x7fffffff) // fits int on 32 bits
		}
		return 0
	}
	// entries calls fn for each 12-byte entry of the IFD at the given offset
	entries := func(offset int, fn func(tag uint16, entry []byte)) {
		if offset < 8 || offset > len(tiff)-2 {
			return
		}
		for e := range int(order.Uint16(tiff[offset:])) {
			at := offset + 2 + e*12
			if at+12 > len(tiff) {
				return
			}
			fn(order.Uint16(tiff[at:]), tiff[at:at+12])
		}
	}
	exifIFD := 0
	entries(int(order.Uint32(tiff[4:8])&0x7fffffff), func(tag uint16, entry []byte) {
		switch tag {
		case 0x0112: // orientation
			if v := value(entry, true); v >= 1 && v <= 8 {
				tags.orientation = v
			}
		case 0x8769: // pointer to the Exif IFD
			exifIFD = value(entry, false)
		}
	})
	entries(exifIFD, func(tag uint16, entry []byte) {
		switch tag {
		case 0xa002:
			tags.pixelWidth = value(entry, false)
		case 0xa003:
			tags.pixelHeight = value(entry, false)
		}
	})
	return tags
}

// pictureExif returns the EXIF TIFF structure of a jpeg, png or webp, or nil when it has none, and
// false when the file can't be walked to where its EXIF would be
func pictureExif(data []byte, format string) (tiff []byte, readable bool) {
	switch format {
	case "jpeg":
		return jpegExif(data)
	case "png":
		return pngExif(data), true
	case "webp":
		return webpExif(data), true
	}
	return nil, true
}

// jpegExif returns the TIFF structure of the first Exif APP1 segment of a jpeg, walking the segments
// before the first scan. It returns false at anything between segments other than fill bytes, which
// browsers differ on: some step over it to the EXIF after it, some stop there.
func jpegExif(data []byte) (tiff []byte, readable bool) {
	const (
		app1Marker = 0xe1
		sosMarker  = 0xda
		eoiMarker  = 0xd9
	)
	for i := 2; i+3 < len(data); {
		if data[i] != 0xff {
			return nil, false
		}
		marker := data[i+1]
		if marker == 0xff { // fill byte in front of a marker
			i++
			continue
		}
		if marker == sosMarker || marker == eoiMarker {
			return nil, true
		}
		n := int(data[i+2])<<8 | int(data[i+3])
		if n < 2 || n > len(data)-i-2 {
			return nil, false
		}
		if seg := data[i+4 : i+2+n]; marker == app1Marker && bytes.HasPrefix(seg, []byte("Exif\x00\x00")) {
			return seg[6:], true
		}
		i += 2 + n
	}
	return nil, true
}

// pngExif returns the eXIf chunk of a png, which counts only before IDAT
func pngExif(data []byte) []byte {
	for i := 8; i+8 <= len(data); { // chunks start after the signature
		n := int(binary.BigEndian.Uint32(data[i:]))
		kind := string(data[i+4 : i+8])
		if kind == "IDAT" || kind == "IEND" || n < 0 || n > len(data)-i-12 { // n < 0 when int is 32 bits
			return nil
		}
		if kind == "eXIf" {
			return data[i+8 : i+8+n]
		}
		i += 12 + n // length, type, data, crc
	}
	return nil
}

// webpExif returns the EXIF chunk of an extended webp, without the header some writers put in front
func webpExif(data []byte) []byte {
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return nil
	}
	for i := 12; i+8 <= len(data); {
		n := int(binary.LittleEndian.Uint32(data[i+4:]))
		if n < 0 || n > len(data)-i-8 { // n < 0 when int is 32 bits
			return nil
		}
		if string(data[i:i+4]) == "EXIF" {
			return bytes.TrimPrefix(data[i+8:i+8+n], []byte("Exif\x00\x00"))
		}
		i += 8 + n + n%2 // chunks are padded to an even size
	}
	return nil
}
