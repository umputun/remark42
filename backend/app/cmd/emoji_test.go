package cmd

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/kyokomi/emoji/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/webassets"
)

// emojiOnlyInForm lists the names the comment form suggests from emoji.json that kyokomi/emoji does not convert,
// with the emoji the form shows
var emojiOnlyInForm = []struct{ name, emoji string }{
	{"face_with_finger_covering_closed_lips", "\U0001f92b"},
	{"face_with_one_eyebrow_raised", "\U0001f928"},
	{"face_with_open_mouth_vomiting", "\U0001f92e"},
	{"grinning_face_with_one_large_and_one_small_eye", "\U0001f92a"},
	{"grinning_face_with_star_eyes", "\U0001f929"},
	{"hand_with_index_and_middle_fingers_crossed", "\U0001f91e"},
	{"lightning_cloud", "\U0001f329\ufe0f"},
	{"man-with-bunny-ears-partying", "\U0001f46f\u200d\u2642\ufe0f"},
	{"mother_christmas", "\U0001f936"},
	{"reversed_hand_with_middle_finger_extended", "\U0001f595"},
	{"serious_face_with_symbols_covering_mouth", "\U0001f92c"},
	{"shocked_face_with_exploding_head", "\U0001f92f"},
	{"smiling_face_with_smiling_eyes_and_hand_covering_mouth", "\U0001f92d"},
	{"staff_of_aesculapius", "\u2695\ufe0f"},
	{"sun_small_cloud", "\U0001f324\ufe0f"},
	{"tornado_cloud", "\U0001f32a\ufe0f"},
	{"woman-with-bunny-ears-partying", "\U0001f46f\u200d\u2640\ufe0f"},
}

// emojiDiffering lists the names emoji.json and kyokomi/emoji both have but map to different emoji: the one the
// comment form shows, and the one the library converts the code to
var emojiDiffering = []struct{ name, form, library string }{
	{"bow", "\U0001f647\u200d\u2642\ufe0f", "\U0001f647"},
	{"envelope", "\u2709\ufe0f", "\u2709"},
	{"m", "\u24c2\ufe0f", "\u24dc\ufe0f"},
	{"pencil", "\U0001f4dd", "\u270f"},
	{"running", "\U0001f3c3\u200d\u2642\ufe0f", "\U0001f3c3"},
	{"sun_behind_cloud", "\U0001f325\ufe0f", "\u26c5"},
	{"sun_behind_rain_cloud", "\U0001f326\ufe0f", "\U0001f326"},
	{"telephone", "\u260e\ufe0f", "\u260e"},
}

// emojiFormatter makes the comment formatter of a server with the given emoji setting and web root
func emojiFormatter(t *testing.T, enabled bool, webRoot string) *store.CommentFormatter {
	t.Helper()
	cmd := ServerCommand{RemarkURL: "https://remark42.example.com", EnableEmoji: enabled, WebRoot: webRoot}
	cmd.Image.Type = "fs"
	cmd.Image.FS.Path, cmd.Image.FS.Staging, cmd.Image.FS.Partitions = t.TempDir(), t.TempDir(), 100
	imageService, _, err := cmd.makePicturesStore()
	require.NoError(t, err)
	_, formatter := cmd.makeCommentFormatter(imageService)
	return formatter
}

// formTable is the emoji.json embedded in the binary, the table the comment form suggests from by default
func formTable(t *testing.T) map[string]string {
	t.Helper()
	data, err := fs.ReadFile(webassets.FS, "emoji.json")
	require.NoError(t, err)
	table := map[string]string{}
	require.NoError(t, json.Unmarshal(data, &table))
	return table
}

// TestServerCommand_makeCommentFormatterEmoji formats comments the way the server stores them with EMOJI=true: a code
// the comment form suggests is stored as the emoji the form showed, and every other code as kyokomi/emoji converts it
func TestServerCommand_makeCommentFormatterEmoji(t *testing.T) {
	formatter := emojiFormatter(t, true, "")
	for _, tt := range []struct{ name, text, want string }{
		{"a name only the form's table has", ":staff_of_aesculapius: ", "<p>\u2695\ufe0f </p>\n"},
		{"a name only the library has", "a :piñata: here", "<p>a \U0001fa85  here</p>\n"},
		{"a name the two map to different emoji", ":pencil: ", "<p>\U0001f4dd </p>\n"},
		{"a flag the library makes without padding", ":flag-de: :smile:", "<p>\U0001f1e9\U0001f1ea \U0001f604 </p>\n"},
		{"a code in an address", "[a](https://example.com/:x:/a) ", "<p><a href=\"https://example.com/:x:/a\" rel=\"nofollow\">a</a></p>\n"},
		{"text with no emoji", "at 10:30:45 :not_an_emoji: or ::", "<p>at 10:30:45 :not_an_emoji: or ::</p>\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, formatter.FormatText(tt.text, false))
		})
	}

	t.Run("names the library does not convert", func(t *testing.T) {
		table := formTable(t)
		for _, e := range emojiOnlyInForm {
			code := ":" + e.name + ":"
			assert.Equal(t, code, emoji.Sprint(code), "the library converts %s", code)
			assert.Equal(t, e.emoji, table[e.name], "the form shows another emoji for %s", code)
			assert.Equal(t, "<p>"+e.emoji+" </p>\n", formatter.FormatText(code+" ", false), code)
		}
	})

	t.Run("names the library converts to another emoji", func(t *testing.T) {
		table := formTable(t)
		for _, e := range emojiDiffering {
			code := ":" + e.name + ":"
			assert.Equal(t, e.library+emoji.ReplacePadding, emoji.Sprint(code), "the library's emoji for %s", code)
			assert.Equal(t, e.form, table[e.name], "the form shows another emoji for %s", code)
			assert.Equal(t, "<p>"+e.form+" </p>\n", formatter.FormatText(code+" ", false), code)
		}
	})

	t.Run("disabled", func(t *testing.T) {
		assert.Equal(t, "<p>:pencil: :piñata:</p>\n", emojiFormatter(t, false, "").FormatText(":pencil: :piñata:", false))
	})
}

// TestNewEmojiConverter_FormTable converts every name of the form's table to the form's emoji, and every code of the
// library the table does not have to what the library converts it to
func TestNewEmojiConverter_FormTable(t *testing.T) {
	table := formTable(t)
	conv := newEmojiConverter(table)
	for name, e := range table {
		code := ":" + name + ":"
		if got := conv(code); got != e+emoji.ReplacePadding {
			assert.Equal(t, e, got, "%s is not converted to the form's emoji", code)
		}
	}
	for code := range emoji.CodeMap() {
		if _, ok := table[code[1:len(code)-1]]; !ok {
			assert.Equal(t, emoji.Sprint(code), conv(code), code)
		}
	}
}

// TestNewEmojiConverter_Tokens checks that with no table the converter is the library's own: it finds the same codes
// in text, the ones next to each other, colons and space as the library's scanner does, except for a code that starts
// at the closing colon of an unknown one
func TestNewEmojiConverter_Tokens(t *testing.T) {
	conv := newEmojiConverter(nil)
	check := func(text string) { assert.Equal(t, emoji.Sprint(text), conv(text), "%+q", text) }
	for _, text := range []string{"", "no emoji", ":smile:", "::smile:", ":a b:smile:", ":x:smile:", "10:30:45", ":smile", "smile:",
		":smile::+1:", "x :piñata: y", ":flag-de::flag-zz:", ":pencil:\n:pencil:", "<p>:smile:</p>"} {
		check(text)
	}
	assert.Equal(t, "12:30:smile:", conv("12:30:smile:"))
	for _, space := range []string{"\t", "\n", "\v", "\f", "\r", " ", "\u0085", "\u00a0", "\u1680", "\u2000", "\u2028",
		"\u202f", "\u205f", "\u3000"} {
		check(":smile" + space + ":pencil:")
		check(":pen" + space + "cil:")
	}
	for code := range emoji.CodeMap() {
		check(code)
		check("a" + code + "b")
	}
}

// TestServerCommand_emojiTable checks that the server reads the emoji table from where /web serves it to the form
func TestServerCommand_emojiTable(t *testing.T) {
	embedded := formTable(t)

	t.Run("no web root", func(t *testing.T) {
		cmd := ServerCommand{WebRoot: filepath.Join(t.TempDir(), "absent")}
		assert.Equal(t, embedded, cmd.emojiTable())
	})

	t.Run("web root without the table", func(t *testing.T) {
		cmd := ServerCommand{WebRoot: t.TempDir()}
		assert.Equal(t, embedded, cmd.emojiTable())
	})

	t.Run("web root with its own table", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "emoji.json"), []byte(`{"pencil":"\u270d","own_name":"\ud83e\udd84"}`), 0o600))
		cmd := ServerCommand{WebRoot: dir}
		assert.Equal(t, map[string]string{"pencil": "\u270d", "own_name": "\U0001f984"}, cmd.emojiTable())
		assert.Equal(t, "<p>\u270d  \U0001f984  \U0001f604 </p>\n",
			emojiFormatter(t, true, dir).FormatText(":pencil: :own_name: :smile:", false))
	})

	t.Run("web root with a table starting with a byte order mark", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "emoji.json"), []byte("\ufeff"+`{"pencil":"\u270d"}`), 0o600))
		cmd := ServerCommand{WebRoot: dir}
		assert.Equal(t, map[string]string{"pencil": "\u270d"}, cmd.emojiTable())
	})

	t.Run("web root with a broken table", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "emoji.json"), []byte(`["pencil"]`), 0o600))
		cmd := ServerCommand{WebRoot: dir}
		assert.Nil(t, cmd.emojiTable())
		assert.Equal(t, "<p>\u270f  :staff_of_aesculapius:</p>\n",
			emojiFormatter(t, true, dir).FormatText(":pencil: :staff_of_aesculapius:", false))
	})
}
