package store

import (
	"bytes"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Depado/bfchroma/v3"
	"github.com/PuerkitoBio/goquery"
	"github.com/alecthomas/chroma/v3/formatters/html"
	log "github.com/go-pkgz/lgr"
	bf "github.com/russross/blackfriday/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/webassets"
)

type mockConverter struct{}

func (m mockConverter) Convert(text string) string { return text + "!converted" }

func TestFormatter_FormatText(t *testing.T) {
	tbl := []struct {
		in, out string
		name    string
	}{
		{"", "!converted", "empty"},
		{"12345 abc", "<p>12345 abc</p>\n!converted", "simple"},
		{"**xyz** _aaa_ - \"sfs\"", "<p><strong>xyz</strong> <em>aaa</em> – «sfs»</p>\n!converted", "format"},
		{
			"http://127.0.0.1/some-long-link/12345/678901234567890",
			"<p><a href=\"http://127.0.0.1/some-long-link/12345/678901234567890\" rel=\"nofollow\">http://127.0.0." +
				"1/some-long-link/12345/6789012...</a></p>\n!converted", "links",
		},
		{
			"something https://amp.dw.com/ru/илон-маск-купил-twitter/a-61590911",
			"<p>something <a href=\"https://amp.dw.com/ru/%D0%B8%D0%BB%D0%BE%D0%BD-%D0%BC%D0%B0%D1%81%D0%BA-%D0%BA%D1%83%D0%BF%D0%B8%D0%BB-twitter/a-61590911\" rel=\"nofollow\">https://amp.dw.com/ru/илон-маск-купил-twitter...</a></p>\n!converted", "links",
		},
		{
			"hacked\n\nhttps://discuss.hashicorp.com/t/hcsec-2026-64-security-update-regarding-hashicorp-ci-systems-updated-december-9-2026/78844",
			"<p>hacked</p>\n\n<p><a href=\"https://discuss.hashicorp.com/t/hcsec-2026-64-security-update-regarding-hashicorp-ci-systems-updated-december-9-2026/78844\" rel=\"nofollow\">" +
				"https://discuss.hashicorp.com/t/hcsec-2026-64...</a></p>\n!converted",
			"address with digits around a slash, not a fraction, and shortened",
		},
		{
			"see https://example.com/a--b/1/2 \"now\" 1/2",
			"<p>see <a href=\"https://example.com/a--b/1/2\" rel=\"nofollow\">https://example.com/a--b/1/2</a> «now» <sup>1</sup>⁄<sub>2</sub></p>\n!converted",
			"address as written, the text around it typeset",
		},
		{
			"<https://example.com/a--b/2026/78844>",
			"<p><a href=\"https://example.com/a--b/2026/78844\" rel=\"nofollow\">https://example.com/a--b/2026/78844</a></p>\n!converted",
			"address in angle brackets",
		},
		{
			"[https://example.com/a--b](https://example.com/a--b)",
			"<p><a href=\"https://example.com/a--b\" rel=\"nofollow\">https://example.com/a--b</a></p>\n!converted",
			"link whose text is its address",
		},
		{
			"https://example.com/?a=1&b=2--3",
			"<p><a href=\"https://example.com/?a=1&amp;b=2--3\" rel=\"nofollow\">https://example.com/?a=1&amp;b=2--3</a></p>\n!converted",
			"address with an ampersand, escaped",
		},
		{
			"https://console.example.com/ec2?tab=1&region=us-east-1&copy=2",
			"<p><a href=\"https://console.example.com/ec2?tab=1®ion=us-east-1©=2\" rel=\"nofollow\">" +
				"https://console.example.com/ec2?tab=1&amp;region=us-east-1&amp;copy=2</a></p>\n!converted",
			"address with query parameters that read as entities without a semicolon",
		},
		{
			"<john--doe@example.com>",
			"<p><a href=\"mailto:john--doe@example.com\" rel=\"nofollow\">john--doe@example.com</a></p>\n!converted",
			"email address",
		},
		{
			"\"https://example.com/a--b\"\n\n\"`x`\"",
			"<p>«<a href=\"https://example.com/a--b%22\" rel=\"nofollow\">https://example.com/a—b»</a></p>\n\n<p>«<code>x</code>»</p>\n!converted",
			"quoted address typeset as before, the quotes after it too",
		},
		{
			"see 'https://example.com/a--b' here",
			"<p>see ‘<a href=\"https://example.com/a--b&#39;\" rel=\"nofollow\">https://example.com/a—b’</a> here</p>\n!converted",
			"address in single quotes",
		},
		{
			"read 'https://example.com/Ender's_Game' first\n\n'`x`'",
			"<p>read ‘<a href=\"https://example.com/Ender&#39;s_Game&#39;\" rel=\"nofollow\">https://example.com/Ender’s_Game’</a> first</p>\n\n<p>‘<code>x</code>’</p>\n!converted",
			"single-quoted address with an apostrophe typeset as before",
		},
		{
			"see &quot;https://example.com/a--b&quot; here",
			"<p>see «<a href=\"https://example.com/a--b%22\" rel=\"nofollow\">https://example.com/a—b»</a> here</p>\n!converted",
			"address in &quot; entities typeset as before",
		},
		{
			"\"see https://example.com/a\"b\n\n\"`x`\"",
			"<p>«see <a href=\"https://example.com/a%22b\" rel=\"nofollow\">https://example.com/a»b</a></p>\n\n<p>«<code>x</code>»</p>\n!converted",
			"address with a quote inside typeset as before, the quotes after it too",
		},
		{
			"Did you mean \"https://example.com/a--b\"?",
			"<p>Did you mean «<a href=\"https://example.com/a--b%22?\" rel=\"nofollow\">https://example.com/a—b»?</a></p>\n!converted",
			"quoted address with punctuation after it typeset as before",
		},
		{
			"see https://example.com/a``b`` and ``x''",
			"<p>see <a href=\"https://example.com/a%60%60b%60%60\" rel=\"nofollow\">https://example.com/a”b”</a> and “x”</p>\n!converted",
			"address with double backticks typeset as before",
		},
		{
			"[a \"quoted\" 1/2 -- text](https://example.com/x)",
			"<p><a href=\"https://example.com/x\" rel=\"nofollow\">a «quoted» <sup>1</sup>⁄<sub>2</sub> — text</a></p>\n!converted",
			"link text other than its address typeset",
		},
		{
			"something <img src=\"some.png\"/>  _aaa_",
			"<p>something <img src=\"some.png\" loading=\"lazy\"/>  <em>aaa</em></p>\n!converted",
			"lazy image",
		},
		{"&mdash; not translated #354", "<p>— not translated #354</p>\n!converted", "mdash"},
		{"`&mdash;` in code", "<p><code>—</code> in code</p>\n!converted", "mdash in code"},
		{`no_smartpants "quoted" text`, "<p>no_smartpants &#34;quoted&#34; text</p>\n!converted", "normal quotes without smartpants"},
		{`"quoted" text`, "<p>«quoted» text</p>\n!converted", "normal quotes with smartpants"},
		{`no_smartpants “quoted” text`, "<p>no_smartpants “quoted” text</p>\n!converted", "curly quotes without smartpants"},
		{`“quoted” text`, "<p>“quoted” text</p>\n!converted", "curly quotes with smartpants"},
		{`no_smartpants «quoted» text`, "<p>no_smartpants «quoted» text</p>\n!converted", "French guillemets without smartpants"},
		{`«quoted» text`, "<p>«quoted» text</p>\n!converted", "French guillemets with smartpants"},
		{"smth\n```go\nfunc main(aa string) int {return 0}\n```", `<p>smth</p>
<pre class="chroma"><code><span class="line"><span class="cl"><span class="kd">func</span><span class="w"> </span><span class="nf">main</span><span class="p">(</span><span class="nx">aa</span><span class="w"> </span><span class="kt">string</span><span class="p">)</span><span class="w"> </span><span class="kt">int</span><span class="w"> </span><span class="p">{</span><span class="k">return</span><span class="w"> </span><span class="mi">0</span><span class="p">}</span><span class="w">
</span></span></span></code></pre>!converted`, "code with language"},
		{"```\ntest_code\n```", `<pre class="chroma"><code><span class="line"><span class="cl">test_code
</span></span></code></pre>!converted`, "code without language"},
	}
	f := NewCommentFormatter(mockConverter{})
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			raw := strings.HasPrefix(tt.in, `no_smartpants`)
			t.Logf("raw: %v", raw)
			assert.Equal(t, tt.out, f.FormatText(tt.in, raw))
		})
	}
}

func TestFormatter_FormatTextPanic(t *testing.T) {
	// the raku lexer and the markdown parser itself panic on such text
	tbl := []struct {
		name, in, out string
	}{
		{"raku pod", "```raku\n=begin pod\n```", "<pre><code>=begin pod\n</code></pre>\n"},
		{
			"text around code", "before **b**\n\n```raku\n=begin pod\n```\n\n```go\nx := 1\n```\n\nafter",
			"<p>before <strong>b</strong></p>\n\n<pre><code>=begin pod\n</code></pre>\n" +
				`<pre class="chroma"><code><span class="line"><span class="cl"><span class="nx">x</span><span class="w"> </span>` +
				`<span class="o">:=</span><span class="w"> </span><span class="mi">1</span><span class="w">` + "\n" +
				"</span></span></span></code></pre>\n<p>after</p>\n",
		},
		{"link reference", "[0]:<", "<p>[0]:&lt;</p>\n"},
		{"link reference with text", "<b>some</b> **text**\n[0]:<", "<p>&lt;b&gt;some&lt;/b&gt; **text**<br/>\n[0]:&lt;</p>\n"},
	}
	f := NewCommentFormatter()
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			var out string
			require.NotPanics(t, func() { out = f.FormatText(tt.in, false) })
			assert.Equal(t, tt.out, out)
		})
	}
}

func TestFormatter_FormatTextLogsFailedHighlighting(t *testing.T) {
	logs := &bytes.Buffer{}
	log.Setup(log.Out(logs), log.Err(logs))
	t.Cleanup(func() { log.Setup() })
	// the raku lexer panics on this block, and chroma's HTML formatter returns the panic as an error
	assert.Equal(t, "<pre><code>=begin pod\n</code></pre>\n", NewCommentFormatter().FormatText("```raku\n=begin pod\n```", false))
	assert.Contains(t, logs.String(), "can't highlight code block, rendered it plain")
}

func TestFormatter_FormatTextZeroWidthLexer(t *testing.T) {
	// the lexers of these languages have rules matching the empty string, which on such text
	// neither consume it nor move on to another rule
	tbl := []struct {
		name, in, out string
	}{
		{
			"jsonata", "```jsonata\n~\n```",
			`<pre class="chroma"><code><span class="line"><span class="cl"><span class="err">~</span><span class="n"></span>` +
				"\n</span></span></code></pre>",
		},
		{
			"jungle", "```jungle\n1\n```",
			`<pre class="chroma"><code><span class="line"><span class="cl"><span class="err">1</span>` + "\n</span></span></code></pre>",
		},
	}
	f := NewCommentFormatter()
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			done := make(chan string, 1)
			go func() { done <- f.FormatText(tt.in, false) }()
			select {
			case out := <-done:
				assert.Equal(t, tt.out, out)
			case <-time.After(5 * time.Second):
				t.Fatal("formatting did not finish in 5s")
			}
		})
	}
}

// panicsAtEnd writes the start of a highlighted block and panics where the block ends
type panicsAtEnd struct{}

func (panicsAtEnd) Start(bool, string) string { return "<pre>written before the panic" }
func (panicsAtEnd) End(bool) string           { panic("highlighting failed halfway") }

func TestFormatter_plainCodeOnPanicWritesNothingHalfway(t *testing.T) {
	base := bf.NewHTMLRenderer(bf.HTMLRendererParameters{})
	rend := plainCodeOnPanic{bfchroma.NewRenderer(bfchroma.Extend(base),
		bfchroma.ChromaOptions(html.WithClasses(true), html.WithPreWrapper(panicsAtEnd{})))}
	var res string
	require.NotPanics(t, func() {
		res = string(bf.Run([]byte("```go\nx := 1\n```\n"), bf.WithExtensions(bf.FencedCode), bf.WithRenderer(rend)))
	})
	assert.Equal(t, "<pre><code class=\"language-go\">x := 1\n</code></pre>\n", res,
		"the block is plain, with nothing of the highlighting that failed halfway")
}

func TestFormatter_FormatTextNoConverter(t *testing.T) {
	f := NewCommentFormatter()
	assert.Equal(t, "<p>12345</p>\n", f.FormatText("12345", false))
}

func TestFormatter_FormatTextConverterFunc(t *testing.T) {
	fn := CommentConverterFunc(func(text string) string { return "zz!" + text })
	f := NewCommentFormatter(fn)
	assert.Equal(t, "zz!<p>12345</p>\n", f.FormatText("12345", false))
}

// TestFormatter_ConvertersSeeStoredImages checks that a converter finding images with an HTML parser sees every
// image the stored text holds. Each comment hides an image where the parser reads text and the sanitizer, which
// has the last word on what is stored, reads a tag; the converter marks every image it finds.
func TestFormatter_ConvertersSeeStoredImages(t *testing.T) {
	mark := CommentConverterFunc(func(text string) string {
		doc, err := goquery.NewDocumentFromReader(strings.NewReader(text))
		require.NoError(t, err)
		doc.Find("img").Each(func(_ int, s *goquery.Selection) { s.SetAttr("src", "https://remark42.example/seen.png") })
		res, err := doc.Find("body").Html()
		require.NoError(t, err)
		return res
	})
	f := NewCommentFormatter(mark)
	for name, hidden := range map[string]string{
		"svg title":     `<svg><title><!-- </title><img src="http://attacker.example/hidden.png" --></title></svg>`,
		"svg style":     `<svg><style><!-- </style><img src="http://attacker.example/hidden.png" --></style></svg>`,
		"svg textarea":  `<svg><textarea><!-- </textarea><img src="http://attacker.example/hidden.png" --></textarea></svg>`,
		"math title":    `<math><title><!-- </title><img src="http://attacker.example/hidden.png" --></title></math>`,
		"nested deeply": strings.Repeat("<b>", 520) + `<img src="http://attacker.example/hidden.png">`,
	} {
		t.Run(name, func(t *testing.T) {
			c := Comment{Text: f.FormatText(`plain <img src="http://attacker.example/plain.png"> `+hidden, false)}
			c.Sanitize()
			assert.NotContains(t, c.Text, "attacker.example", "an image the converter did not see is stored")
			assert.Equal(t, strings.Count(c.Text, "<img"), strings.Count(c.Text, `loading="lazy"`), "every stored image is lazy")
		})
	}
}

func TestFormatter_FormatComment(t *testing.T) {
	comment := Comment{
		Text:      "blah\n\nxyz",
		User:      User{ID: "username"},
		ParentID:  "p123",
		ID:        "123",
		Locator:   Locator{SiteID: "site", URL: "http://example.com?foo=bar&x=123"},
		Score:     10,
		Pin:       true,
		Deleted:   true,
		Timestamp: time.Date(2018, 1, 1, 9, 30, 0, 0, time.UTC),
		Votes:     map[string]bool{"uu": true},
	}

	f := NewCommentFormatter(mockConverter{})
	exp := comment
	exp.Text = "<p>blah</p>\n\n<p>xyz</p>\n!converted"
	assert.Equal(t, exp, f.Format(comment, false))
}

// TestFormatter_CollapsedSection covers <details> and <summary>, the HTML the Markdown help page tells
// commenters to write. The first case is that page's own example, read from the page, so the two
// cannot drift apart: what the page shows has to come out of the Markdown renderer and the sanitizer
// with both tags in place and the text between them rendered.
func TestFormatter_CollapsedSection(t *testing.T) {
	page, err := webassets.FS.Open("markdown-help.html")
	require.NoError(t, err)
	defer page.Close()
	doc, err := goquery.NewDocumentFromReader(page)
	require.NoError(t, err)
	example := doc.Find("pre#details-example").Text()
	require.NotEmpty(t, example, "the help page has no collapsed section example")

	tbl := []struct {
		name, in, out string
	}{
		{name: "the example on the help page", in: example,
			out: "<p></p><details><summary>Spoiler</summary><p></p>\n\n<p>The folded text, with <strong>Markdown</strong> in it.</p>" +
				"\n\n<p></p></details><p></p>\n"},
		{name: "on one line", in: "<details><summary>Spoiler</summary>folded</details>",
			out: "<p></p><details><summary>Spoiler</summary>folded</details><p></p>\n"},
		{name: "open from the start", in: "<details open><summary>Spoiler</summary>folded</details>",
			out: "<p></p><details open=\"\"><summary>Spoiler</summary>folded</details><p></p>\n"},
		{name: "an unknown tag keeps its text only", in: "<spoiler>folded</spoiler>", out: "<p>folded</p>\n"},
	}

	f := NewCommentFormatter()
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			c := Comment{Text: f.FormatText(tt.in, false)}
			c.Sanitize()
			assert.Equal(t, tt.out, c.Text)
		})
	}
}

func TestFormatter_ShortenAutoLinks(t *testing.T) {
	f := NewCommentFormatter(nil)
	tbl := []struct {
		max     int
		in, out string
	}{
		{32, "", ""},
		{32, "text", "text"},
		{32, "<p>asd</p>", "<p>asd</p>"},
		{5, `<a href="incorrect-url">incorrect-url</a>`, `<a href="incorrect-url">incorrect-url</a>`},
		{32, `<a href="https://blah.com">some text, not href</a>`, `<a href="https://blah.com">some text, not href</a>`},
		{
			32,
			`<a href="https://blah.com/a/b/c/d?g=123#anc">https://blah.com/a/b/c/d?g=123#anc</a>`,
			`<a href="https://blah.com/a/b/c/d?g=123#anc">https://blah.com/a/b/c/d?g=123#anc</a>`,
		},
		{
			31,
			`<a href="https://blah.com/a/b/c/d?g=123#anc">https://blah.com/a/b/c/d?g=123#anc</a>`,
			`<a href="https://blah.com/a/b/c/d?g=123#anc">https://blah.com/a/b/c/d?g=1...</a>`,
		},
		{
			15,
			`<a href="https://blah.com/a/b/c/d?g=123#anc">https://blah.com/a/b/c/d?g=123#anc</a>`,
			`<a href="https://blah.com/a/b/c/d?g=123#anc">https://blah.com...</a>`,
		},
		{
			3,
			`<a href="https://blah.com/a/b/c/d?g=123#anc">https://blah.com/a/b/c/d?g=123#anc</a>`,
			`<a href="https://blah.com/a/b/c/d?g=123#anc">https://blah.com...</a>`,
		},
		{ // 52 bytes, 36 runes: longer than the limit in bytes, shorter in runes
			45,
			`<a href="https://example.com/яяяяяяяяяяяяяяяя">https://example.com/яяяяяяяяяяяяяяяя</a>`,
			`<a href="https://example.com/яяяяяяяяяяяяяяяя">https://example.com/яяяяяяяяяяяяяяяя</a>`,
		},
		{
			25,
			`<a href="https://example.com/яяяяяяяяяяяяяяяя">https://example.com/яяяяяяяяяяяяяяяя</a>`,
			`<a href="https://example.com/яяяяяяяяяяяяяяяя">https://example.com/яя...</a>`,
		},
		{
			-1,
			`<a href="https://blah.com/a/b/c/d?g=123#anc">https://blah.com/a/b/c/d?g=123#anc</a>`,
			`<a href="https://blah.com/a/b/c/d?g=123#anc">https://blah.com/a/b/c/d?g=123#anc</a>`,
		},
	}

	for n, tt := range tbl {
		got := f.shortenAutoLinks(tt.in, tt.max)
		assert.Equalf(t, tt.out, got, "check #%d", n)
	}
}

func TestStripImages(t *testing.T) {
	tbl := []struct {
		name, in, out string
	}{
		{"empty", "", ""},
		{"no image", "<p>text</p>\n", "<p>text</p>\n"},
		{"external image", `<p>before <img src="https://example.com/a.png" alt="a"> after</p>` + "\n", "<p>before  after</p>\n"},
		{"lazy image", `<p>x <img src="https://example.com/a.png" loading="lazy"></p>` + "\n", "<p>x </p>\n"},
		{"uploaded image only", `<p><img src="/api/v1/picture/user/id.png" alt=""></p>` + "\n", "\n"},
		{"proxied image only", `<p><img src="/api/v1/img?src=aHR0cDovL2E" alt=""></p>` + "\n", "\n"},
		{"linked image only", `<p><a href="https://example.com"><img src="a.png"></a></p>` + "\n", "\n"},
		{"linked image with text", `<p><a href="https://example.com">text <img src="a.png"></a></p>` + "\n", `<p><a href="https://example.com">text </a></p>` + "\n"},
		{"several images", `<p><img src="a.png"></p><p>keep</p><p><img src="b.png"></p>`, "<p>keep</p>"},
		{"image markup shown as code", "<pre><code>&lt;img src=x&gt;</code></pre>\n", "<pre><code>&lt;img src=x&gt;</code></pre>\n"},
		{"empty link kept without image", `<p><a href="https://example.com"></a>text</p>` + "\n", `<p><a href="https://example.com"></a>text</p>` + "\n"},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.out, StripImages(tt.in))
		})
	}
}

func TestFormatter_StripImagesConverter(t *testing.T) {
	f := NewCommentFormatter(CommentConverterFunc(StripImages))

	t.Run("markdown image", func(t *testing.T) {
		res := f.FormatText("hello ![pic](https://example.com/a.png) world", false)
		assert.NotContains(t, res, "<img")
		assert.Contains(t, res, "hello")
		assert.Contains(t, res, "world")
	})

	t.Run("raw html image", func(t *testing.T) {
		res := f.FormatText(`hello <img src="https://example.com/a.png" onerror="x()"> world`, false)
		assert.NotContains(t, res, "<img")
	})

	t.Run("image only leaves no content", func(t *testing.T) {
		res := f.FormatText("![pic](https://example.com/a.png)", false)
		assert.Empty(t, strings.TrimSpace(res))
	})
}

func TestCommentFormatter_lazyImage(t *testing.T) {
	tbl := []struct {
		inp, out string
	}{
		{"", ""},
		{`blah <img src="some.png" />`, `blah <img src="some.png" loading="lazy"/>`},
		{`blah <img src="some.png" loading="lazy"/>`, `blah <img src="some.png" loading="lazy"/>`},
		{`blah <img src="some.png"/> ххх <img src=http://example.com/pp2.jpg>`, `blah <img src="some.png" loading="lazy"/> ххх <img src="http://example.com/pp2.jpg" loading="lazy"/>`},
	}

	f := NewCommentFormatter(nil)
	for i, tt := range tbl {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			assert.Equal(t, tt.out, f.lazyImage(tt.inp))
		})
	}
}

func TestFormatter_FormatWithin(t *testing.T) {
	converted := 0
	f := NewCommentFormatter(CommentConverterFunc(func(text string) string {
		converted++
		return text + "<b>added</b>"
	}))
	const markdown, formatted = "<p>text</p>\n", "<p>text</p>\n<b>added</b>"

	res, fits := f.FormatWithin(Comment{Text: "text", ID: "id"}, false, len(formatted))
	assert.True(t, fits)
	assert.Equal(t, Comment{Text: formatted, ID: "id"}, res)
	assert.Equal(t, 1, converted)

	_, fits = f.FormatWithin(Comment{Text: "text"}, false, len(formatted)-1)
	assert.False(t, fits, "what the converters add counts")
	assert.Equal(t, 2, converted)

	_, fits = f.FormatWithin(Comment{Text: "text"}, false, len(markdown)-1)
	assert.False(t, fits)
	assert.Equal(t, 2, converted, "text too large before the converters is not processed further")
}
