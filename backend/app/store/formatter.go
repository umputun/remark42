package store

import (
	"bytes"
	"html/template"
	"io"
	"math"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/Depado/bfchroma/v3"
	"github.com/PuerkitoBio/goquery"
	"github.com/alecthomas/chroma/v3/formatters/html"
	log "github.com/go-pkgz/lgr"
	bf "github.com/russross/blackfriday/v2"
	xhtml "golang.org/x/net/html"

	"github.com/umputun/remark42/backend/app/store/internal/markdown"
)

// CommentFormatter implements all generic formatting ops on comment
type CommentFormatter struct {
	converters []CommentConverter
}

// CommentConverter defines interface to convert some parts of commentHTML
// Passed at creation time and does client-defined conversions, like image proxy link change
type CommentConverter interface {
	Convert(text string) string
}

// CommentConverterFunc functional struct implementing CommentConverter
type CommentConverterFunc func(text string) string

// Convert calls func for given text
func (f CommentConverterFunc) Convert(text string) string {
	return f(text)
}

// NewCommentFormatter makes CommentFormatter
func NewCommentFormatter(converters ...CommentConverter) *CommentFormatter {
	return &CommentFormatter{converters: converters}
}

// Format comment fields
func (f *CommentFormatter) Format(c Comment, raw bool) Comment {
	c.Text = f.FormatText(c.Text, raw)
	return c
}

// FormatWithin formats comment fields as Format does, and reports whether the text takes maxSize bytes at most.
// One the markdown processor has already made larger is not processed further, as sanitizing it takes the most time
func (f *CommentFormatter) FormatWithin(c Comment, raw bool, maxSize int) (res Comment, fits bool) {
	c.Text, fits = f.formatText(c.Text, raw, maxSize)
	return c, fits
}

// FormatText converts text with markdown processor, applies external converters and shortens links
//
// raw=true disables SmartyPants for HTML rendering (replacement of quotes, dashes, fractions, etc).
//
// A code block that can't be highlighted is rendered as plain code. Text the markdown processor
// panics on is returned HTML-escaped, as a paragraph with line breaks.
func (f *CommentFormatter) FormatText(txt string, raw bool) (res string) {
	res, _ = f.formatText(txt, raw, math.MaxInt)
	return res
}

func (f *CommentFormatter) formatText(txt string, raw bool, maxSize int) (res string, fits bool) {
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("[WARN] can't format comment text, returned it escaped, %v", rec)
			res = "<p>" + strings.ReplaceAll(template.HTMLEscapeString(txt), "\n", "<br/>\n") + "</p>\n"
			fits = len(res) <= maxSize
		}
	}()
	mdExt, rend := GetMdExtensionsAndRenderer(raw)
	res = string(bf.Run([]byte(txt), bf.WithExtensions(mdExt), bf.WithRenderer(addressAsWritten{
		Renderer: plainCodeOnPanic{rend},
		plain:    bf.NewHTMLRenderer(bf.HTMLRendererParameters{}),
	})))
	if len(res) > maxSize {
		return "", false
	}
	res = f.FormatHTML(strings.ReplaceAll(res, "&amp;mdash;", "—"))
	return res, len(res) <= maxSize
}

// FormatHTML shortens the links of text that is already HTML, sanitizes it, applies external converters and
// marks its images lazy.
//
// The converters and lazyImage find images with an HTML parser, while the sanitizer reads tags one at a time,
// and the two can disagree: an <img> inside an HTML comment within an SVG <title> is comment text to the parser
// and a tag to the sanitizer. Sanitizing first gives the converters the tags that are stored. Links are
// shortened before that, as the sanitizer can re-encode a link's href so that it no longer equals its text.
func (f *CommentFormatter) FormatHTML(commentHTML string) (res string) {
	res = f.shortenAutoLinks(commentHTML, shortURLLen)
	res = sanitizeBalanced(res)
	for _, conv := range f.converters {
		res = conv.Convert(res)
	}
	res = f.lazyImage(res)
	return res
}

// Shortens all the automatic links in HTML: auto link has equal "href" and "text" attributes.
func (f *CommentFormatter) shortenAutoLinks(commentHTML string, maximum int) (resHTML string) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(commentHTML))
	if err != nil {
		return commentHTML
	}
	doc.Find("a").Each(func(_ int, s *goquery.Selection) {
		if href, ok := s.Attr("href"); ok {
			// the link is cut by runes below, so its length is counted in runes too
			if href != s.Text() || utf8.RuneCountInString(href) < maximum+3 || maximum < 3 {
				return
			}
			commentURL, e := url.Parse(href)
			if e != nil {
				return
			}
			commentURL.Path, commentURL.RawQuery, commentURL.Fragment = "", "", ""
			host := commentURL.String()
			if host == "" {
				return
			}

			short := string([]rune(href)[:maximum-3])
			if len(short) < len(host) {
				short = host
			}
			s.SetText(short + "...")
		}
	})
	resHTML, err = doc.Find("body").Html()
	if err != nil {
		return commentHTML
	}
	return resHTML
}

// lazyImage adds loading=“lazy” attribute to all images
func (f *CommentFormatter) lazyImage(commentHTML string) (resHTML string) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(commentHTML))
	if err != nil {
		return commentHTML
	}
	doc.Find("img").Each(func(_ int, s *goquery.Selection) {
		s.SetAttr("loading", "lazy")
	})
	resHTML, err = doc.Find("body").Html()
	if err != nil {
		return commentHTML
	}
	return resHTML
}

// StripImages removes all images from the comment HTML, together with the links and paragraphs
// left holding nothing but the removed image. Used as a CommentConverter when images are disabled.
// Unlike lazyImage it fails closed: if the result can't be produced, nothing is returned rather than
// the input, so an image can't slip through.
func StripImages(commentHTML string) string {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(commentHTML))
	if err != nil {
		return ""
	}
	images := doc.Find("img")
	if images.Length() == 0 {
		return commentHTML
	}
	// the links and paragraphs around each image are noted, every image goes, and then each of them is checked once,
	// the inner ones first, so a comment of thousands of images, linked or not, costs a single walk over it
	wrappers := map[*xhtml.Node]bool{}
	images.Each(func(_ int, img *goquery.Selection) {
		for p := img.Parent(); p.Length() > 0 && p.Is("a, p") && !wrappers[p.Get(0)]; p = p.Parent() {
			wrappers[p.Get(0)] = true
		}
	})
	images.Remove()
	// walked from the end of the document, the elements inside a wrapper come before it
	candidates := doc.Find("a, p")
	for i := candidates.Length() - 1; i >= 0; i-- {
		if c := candidates.Eq(i); wrappers[c.Get(0)] && isEmptyWrapper(c) {
			c.Remove()
		}
	}
	resHTML, err := doc.Find("body").Html()
	if err != nil {
		return ""
	}
	return resHTML
}

// isEmptyWrapper reports whether the selection is a link or paragraph with no text and no child elements
func isEmptyWrapper(s *goquery.Selection) bool {
	if s.Length() == 0 || !s.Is("a, p") {
		return false
	}
	return strings.TrimSpace(s.Text()) == "" && s.Children().Length() == 0
}

// GetMdExtensionsAndRenderer returns blackfriday extensions and renderer used for rendering markdown
// within store module.
//
// raw=true disables SmartyPants for HTML rendering (replacement of quotes, dashes, fractions, etc).
func GetMdExtensionsAndRenderer(raw bool) (bf.Extensions, *bfchroma.Renderer) {
	flags := bf.HTMLFlags(0)
	if !raw {
		flags = bf.Smartypants | bf.SmartypantsFractions | bf.SmartypantsDashes | bf.SmartypantsAngledQuotes
	}

	rend := bf.NewHTMLRenderer(bf.HTMLRendererParameters{Flags: flags})

	extRend := bfchroma.NewRenderer(bfchroma.Extend(rend), bfchroma.ChromaOptions(html.WithClasses(true)))
	return markdown.Extensions, extRend
}

// addressAsWritten renders the text of a link that shows its own address, such as a URL typed on its own,
// without SmartyPants: an address is not prose, and the typography would change what it reads. The digits
// around a slash, as in ".../2026/78844", would become a fraction, and two hyphens a dash. Such text is
// rendered as written, escaped as other text is, and it stays equal to the link's address, which is how
// shortenAutoLinks finds the links to shorten.
//
// An address that holds a quote is typeset as before. SmartyPants pairs quotes across the whole comment,
// so leaving one out would change how the quotes after the link are typeset, and the autolinker takes the
// quote closing a quoted URL into the link, with any punctuation after it, where only SmartyPants pairs it
// with the opening one.
type addressAsWritten struct {
	bf.Renderer
	plain bf.Renderer // the renderer without SmartyPants
}

// RenderNode satisfies the Renderer interface
func (r addressAsWritten) RenderNode(w io.Writer, node *bf.Node, entering bool) bf.WalkStatus {
	if node.Type != bf.Text || !isLinkAddress(node) || hasQuote(node.Literal) {
		return r.Renderer.RenderNode(w, node, entering)
	}
	// escaped as text outside a link is: blackfriday's escaping of link text decodes the entities in it
	// first, and some need no semicolon, so "&region=" in an address would show as "®ion="
	text := bf.NewNode(bf.Text)
	text.Literal, text.Parent = node.Literal, bf.NewNode(bf.Paragraph)
	return r.plain.RenderNode(w, text, entering)
}

// hasQuote reports whether the text holds a quote SmartyPants pairs across the comment: a straight quote,
// an apostrophe, the &quot; entity or two backticks
func hasQuote(text []byte) bool {
	return bytes.ContainsAny(text, `"'`) || bytes.Contains(text, []byte("&quot;")) || bytes.Contains(text, []byte("``"))
}

// isLinkAddress reports whether the text node is the whole text of a link and reads as the link's address,
// with the mailto: scheme of an email link left out
func isLinkAddress(node *bf.Node) bool {
	link := node.Parent
	if link == nil || link.Type != bf.Link || link.FirstChild != node || node.Next != nil {
		return false
	}
	text := string(node.Literal)
	dest := string(link.Destination)
	return text == dest || "mailto:"+text == dest
}

// plainCodeOnPanic renders a code block as plain code when its highlighting fails or panics, and writes
// nothing of the highlighting that failed halfway. The lexer is picked by the language the commenter
// names after the fence, and some of chroma's lexers panic on some input; chroma's HTML formatter
// returns such a panic as an error.
type plainCodeOnPanic struct {
	*bfchroma.Renderer
}

// RenderNode satisfies the Renderer interface
func (r plainCodeOnPanic) RenderNode(w io.Writer, node *bf.Node, entering bool) bf.WalkStatus {
	if node.Type != bf.CodeBlock {
		return r.Renderer.RenderNode(w, node, entering)
	}
	var buf bytes.Buffer // nothing reaches w if the highlighting panics halfway
	if !r.highlight(&buf, node) {
		return r.Base.RenderNode(w, node, entering)
	}
	_, _ = buf.WriteTo(w)
	return bf.SkipChildren
}

// highlight writes the code block highlighted by chroma to w and reports whether it succeeded
func (r plainCodeOnPanic) highlight(w io.Writer, node *bf.Node) (ok bool) {
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("[WARN] can't highlight code block, rendered it plain, %v", rec)
			ok = false
		}
	}()
	if err := r.RenderWithChroma(w, node.Literal, node.CodeBlockData); err != nil {
		log.Printf("[WARN] can't highlight code block, rendered it plain, %v", err)
		return false
	}
	return true
}
