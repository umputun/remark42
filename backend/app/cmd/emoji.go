package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"regexp"

	log "github.com/go-pkgz/lgr"
	"github.com/kyokomi/emoji/v2"

	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/webassets"
)

// emojiCode matches what the scanner of kyokomi/emoji takes for a code: a colon, one or more characters that are
// neither a colon nor space as unicode.IsSpace defines it, and a colon. Matches don't overlap. The scanner can start a
// code at the closing colon of one it doesn't know, which would put an emoji in an address such as https://host/:x:/
var emojiCode = regexp.MustCompile(`:[^:\s\v\x{85}\p{Z}]+:`)

// newEmojiConverter turns emoji codes into emoji. A name the table has gets the table's emoji, every other code is
// converted by kyokomi/emoji. A table emoji is followed by the library's padding, unless the library makes the same
// emoji without it, as it does for some flags
func newEmojiConverter(table map[string]string) store.CommentConverterFunc {
	return func(text string) string {
		return emojiCode.ReplaceAllStringFunc(text, func(code string) string {
			converted := emoji.Emojize(code)
			if e, ok := table[code[1:len(code)-1]]; ok && converted != e {
				return e + emoji.ReplacePadding
			}
			return converted
		})
	}
}

// emojiTable reads the emoji.json the comment form suggests emoji from, from where /web serves it: the web root
// when that directory exists, otherwise the frontend embedded in the binary, then the assets embedded in the
// binary. It is read once, at startup, so a table changed under a running server applies to stored comments after
// a restart. A table that can't be read or parsed is logged and leaves the conversion to kyokomi/emoji alone
func (s *ServerCommand) emojiTable() map[string]string {
	frontend := os.DirFS(s.WebRoot)
	if _, err := os.Stat(s.WebRoot); err != nil {
		frontend, _ = fs.Sub(webFS, "web") // can't fail for a constant valid path on an embed.FS
	}
	data, err := fs.ReadFile(frontend, "emoji.json")
	if errors.Is(err, fs.ErrNotExist) {
		data, err = fs.ReadFile(webassets.FS, "emoji.json")
	}
	table := map[string]string{}
	if err == nil {
		err = json.Unmarshal(bytes.TrimPrefix(data, []byte("\ufeff")), &table) // a browser's JSON parser skips a BOM too
	}
	if err != nil {
		log.Printf("[WARN] can't read the emoji table, emoji codes are converted by the library alone: %v", err)
		return nil
	}
	return table
}
