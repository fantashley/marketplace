package main

import (
	"html"
	"html/template"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// linkify HTML-escapes plain text (an item description or a comment) and
// turns the http(s) URLs in it into links that open in a new tab. Everything
// else stays text, so it's as safe to output as the escaped text was. It
// runs in time linear in the input.
func linkify(s string) template.HTML {
	var b strings.Builder
	last := 0 // s[last:] hasn't been written yet
	for i := 0; i < len(s); {
		n := schemeLen(s[i:])
		if n == 0 || !urlStartsAt(s, i) {
			_, size := utf8.DecodeRuneInString(s[i:])
			i += size
			continue
		}
		end := urlEnd(s, i+n)
		raw := s[i:end]
		// <https://...> is an explicit delimiter: keep everything inside.
		// Otherwise drop the punctuation that usually ends the sentence.
		if !(i > 0 && s[i-1] == '<' && end < len(s) && s[end] == '>') {
			raw = trimURL(raw)
		}
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
			// Left as text. Skip the whole token, so a run like
			// "https://(https://(..." isn't rescanned from every scheme.
			i = end
			continue
		}
		b.WriteString(html.EscapeString(s[last:i]))
		esc := html.EscapeString(raw)
		b.WriteString(`<a href="`)
		b.WriteString(esc)
		b.WriteString(`" target="_blank" rel="noopener noreferrer nofollow">`)
		b.WriteString(esc)
		b.WriteString(`</a>`)
		i += len(raw)
		last = i
	}
	b.WriteString(html.EscapeString(s[last:]))
	return template.HTML(b.String())
}

// schemeLen is the length of an "http://" or "https://" prefix of s, in any
// case, or 0.
func schemeLen(s string) int {
	for _, p := range []string{"https://", "http://"} {
		if len(s) >= len(p) && strings.EqualFold(s[:len(p)], p) {
			return len(p)
		}
	}
	return 0
}

// urlStartsAt reports whether a URL may start at s[i]. It may not when the
// character before it is an ASCII letter or digit or one that appears
// inside URLs, which keeps the middle of a token ("ftp://a/https://b",
// "xhttps://b") from becoming a link. Anything else may come before a link:
// spaces, brackets, quotes, an em dash, full-width punctuation, or CJK text
// written without a space ("詳細はhttps://...").
func urlStartsAt(s string, i int) bool {
	if i == 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(s[:i])
	if r >= utf8.RuneSelf {
		return true
	}
	return !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || strings.ContainsRune("/:.-_@%=&?#+~", r))
}

// urlEnd returns where a URL starting before s[i] ends: at Unicode
// whitespace (including non-breaking spaces), a control character, or a
// character that can't appear unescaped in a URL in text.
func urlEnd(s string, i int) int {
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		if unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune(`<>"`, r) || r == utf8.RuneError {
			return i
		}
		i += size
	}
	return i
}

// trimURL drops punctuation that usually ends the sentence rather than the
// URL: "see https://x.com/a." or "(https://x.com/a)". A closing bracket stays
// when the URL has a matching opener, as in Wikipedia's "Foo_(bar)" links.
// The brackets are counted once, so this is linear in len(u).
func trimURL(u string) string {
	parens := strings.Count(u, "(") - strings.Count(u, ")")
	squares := strings.Count(u, "[") - strings.Count(u, "]")
	curlies := strings.Count(u, "{") - strings.Count(u, "}")
	for len(u) > 0 {
		switch u[len(u)-1] {
		case '.', ',', ';', ':', '!', '?', '\'', '*':
		case ')':
			if parens >= 0 {
				return u
			}
			parens++
		case ']':
			if squares >= 0 {
				return u
			}
			squares++
		case '}':
			if curlies >= 0 {
				return u
			}
			curlies++
		default:
			return u
		}
		u = u[:len(u)-1]
	}
	return u
}
