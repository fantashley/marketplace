package main

import (
	"strings"
	"testing"
	"time"
)

func TestLinkify(t *testing.T) {
	a := func(u string) string {
		return `<a href="` + u + `" target="_blank" rel="noopener noreferrer nofollow">` + u + `</a>`
	}
	for _, tc := range []struct{ in, want string }{
		{"no links here", "no links here"},
		{"see https://example.com/a", "see " + a("https://example.com/a")},
		{"http://example.com works too", a("http://example.com") + " works too"},
		// Sentence punctuation and a wrapping bracket stay outside the link.
		{"Retails for $330 (https://www.amazon.com/dp/B07WYY6KKC).", "Retails for $330 (" + a("https://www.amazon.com/dp/B07WYY6KKC") + ")."},
		{"go to https://example.com/x, then", "go to " + a("https://example.com/x") + ", then"},
		// A balanced bracket is part of the URL.
		{"https://en.wikipedia.org/wiki/Foo_(bar)", a("https://en.wikipedia.org/wiki/Foo_(bar)")},
		// Query strings are escaped in both the href and the text.
		{"https://example.com/?a=1&b=2", a("https://example.com/?a=1&amp;b=2")},
		// Text around links is escaped; HTML in it never becomes markup.
		{`<script>alert(1)</script> https://example.com`, "&lt;script&gt;alert(1)&lt;/script&gt; " + a("https://example.com")},
		// The URL stops at characters that would break out of the attribute.
		{`https://example.com/"onmouseover="x`, a("https://example.com/") + "&#34;onmouseover=&#34;x"},
		// Only http(s) with a host become links.
		{"javascript:alert(1) and ftp://example.com and https:// alone", "javascript:alert(1) and ftp://example.com and https:// alone"},
		{"line one\nhttps://example.com\nline three", "line one\n" + a("https://example.com") + "\nline three"},
		// Schemes are case-insensitive.
		{"manual: HTTPS://example.com/manual", "manual: " + a("HTTPS://example.com/manual")},
		// A non-breaking space ends the link like any other space.
		{"https://example.com/manual here", a("https://example.com/manual") + " here"},
		// Inside <...> the whole URL is kept, trailing punctuation included.
		{"<https://example.com/search?q=Hello!>", "&lt;" + a("https://example.com/search?q=Hello!") + "&gt;"},
		// Links only start at a word boundary, not in the middle of a token.
		{"ftp://example.com/https://example.org and xhttps://example.org", "ftp://example.com/https://example.org and xhttps://example.org"},
		// A port without a hostname isn't a link.
		{"https://:443/path", "https://:443/path"},
		// Prose punctuation and CJK text can come right before a link.
		{"Manual—https://example.com/manual", "Manual—" + a("https://example.com/manual")},
		{"取扱説明書：https://example.com/manual", "取扱説明書：" + a("https://example.com/manual")},
		{"詳細はhttps://example.com/jp", "詳細は" + a("https://example.com/jp")},
		// Curly braces are balanced like the other brackets.
		{"{https://example.com/a}", "{" + a("https://example.com/a") + "}"},
		{"https://example.com/{id}", a("https://example.com/{id}")},
	} {
		if got := string(linkify(tc.in)); got != tc.want {
			t.Errorf("linkify(%q)\n got %q\nwant %q", tc.in, got, tc.want)
		}
	}
}

// Unmatched closing brackets used to make trimming quadratic; a huge
// description must still render quickly.
func TestLinkifyIsLinear(t *testing.T) {
	long := "https://example.com/" + strings.Repeat(")", 200_000) + // trimmed: unmatched (
		" https://example.com/" + strings.Repeat("]", 200_000) + // trimmed: unmatched [
		" " + strings.Repeat("https://[", 50_000) // invalid (unclosed IPv6 host), nested in one token
	start := time.Now()
	got := string(linkify(long))
	if d := time.Since(start); d > time.Second {
		t.Fatalf("linkify took %v on %d bytes", d, len(long))
	}
	if !strings.HasPrefix(got, `<a href="https://example.com/"`) {
		t.Fatalf("unexpected output prefix %q", got[:80])
	}
}

func TestItemPageLinksDescriptionsAndComments(t *testing.T) {
	e := newTestEnv(t)
	_, c := e.user(adminEmail, "Admin")
	res := e.exec(`INSERT INTO items(title, description, mode, status, published_at, created_at) VALUES('Lamp',?, 'fcfs','open',?,?)`,
		"Brass lamp (https://example.com/lamp). <b>not bold</b>", time.Now().Unix(), time.Now().Unix())
	id, _ := res.LastInsertId()
	e.exec(`INSERT INTO comments(item_id, user_id, body, created_at) VALUES(?, 1, 'Manual: https://example.com/manual.pdf', ?)`, id, time.Now().Unix())

	body := e.do("GET", itemURL(id), c, nil).Body.String()
	for _, want := range []string{
		`(<a href="https://example.com/lamp" target="_blank" rel="noopener noreferrer nofollow">https://example.com/lamp</a>).`,
		`&lt;b&gt;not bold&lt;/b&gt;`,
		`<a href="https://example.com/manual.pdf" target="_blank" rel="noopener noreferrer nofollow">https://example.com/manual.pdf</a>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("item page is missing %s", want)
		}
	}
	if strings.Contains(body, "<b>not bold</b>") {
		t.Error("HTML in a description was rendered as markup")
	}
}
