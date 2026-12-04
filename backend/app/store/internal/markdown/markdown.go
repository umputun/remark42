// Package markdown holds the Markdown syntax of comments, shared by their validation and rendering
package markdown

import bf "github.com/russross/blackfriday/v2"

// Extensions are the blackfriday extensions comments are parsed with
const Extensions = bf.NoIntraEmphasis | bf.Tables | bf.FencedCode |
	bf.Strikethrough | bf.SpaceHeadings | bf.HardLineBreak |
	bf.BackslashLineBreak | bf.Autolink
