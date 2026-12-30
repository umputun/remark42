// Package logtext keeps client input on one line in logs.
package logtext

import "strings"

var lineBreaks = strings.NewReplacer(
	"\n", " ", // LF
	"\r", " ", // CR
	"\v", " ", // vertical tab
	"\f", " ", // form feed
	"\u0085", " ", // NEL
	"\u2028", " ", // line separator
	"\u2029", " ", // paragraph separator
)

// OneLine replaces each line break in s with a space.
func OneLine(s string) string { return lineBreaks.Replace(s) }
