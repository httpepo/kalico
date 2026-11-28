// Package textutil holds the text helpers shared by the collectors, the rules
// engine and the matcher: HTML to plain text, accent folding, normalization
// for phrase matching, tokenization and e-mail extraction.
package textutil

import (
	"html"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	xhtml "golang.org/x/net/html"
	"golang.org/x/text/unicode/norm"
)

// blockTags end the current line when they open or close.
var blockTags = map[string]bool{
	"p": true, "div": true, "br": true, "li": true, "ul": true, "ol": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"tr": true, "table": true, "section": true, "article": true, "header": true,
	"footer": true, "blockquote": true, "pre": true, "hr": true, "dd": true, "dt": true,
}

// HTMLToText converts an HTML fragment into readable plain text. Block
// elements become line breaks, list items are prefixed with "- " and runs of
// blank lines are collapsed. Script and style contents are dropped.
func HTMLToText(s string) string {
	if !strings.ContainsAny(s, "<&") {
		return CleanLines(s)
	}
	z := xhtml.NewTokenizer(strings.NewReader(s))
	var b strings.Builder
	skip := 0
	for {
		tt := z.Next()
		switch tt {
		case xhtml.ErrorToken:
			return dropBlankLines(CleanLines(b.String()))
		case xhtml.TextToken:
			if skip == 0 {
				b.WriteString(strings.ReplaceAll(string(z.Text()), "\n", " "))
			}
		case xhtml.StartTagToken, xhtml.SelfClosingTagToken:
			name, _ := z.TagName()
			tag := string(name)
			switch {
			case tag == "script" || tag == "style":
				if tt == xhtml.StartTagToken {
					skip++
				}
			case tag == "li":
				b.WriteString("\n- ")
			case blockTags[tag]:
				b.WriteString("\n")
			}
		case xhtml.EndTagToken:
			name, _ := z.TagName()
			tag := string(name)
			if (tag == "script" || tag == "style") && skip > 0 {
				skip--
			} else if blockTags[tag] {
				b.WriteString("\n")
			}
		}
	}
}

// dropBlankLines removes empty lines: in HTML every block boundary already
// produced a line break, so blank lines carry no meaning.
func dropBlankLines(s string) string {
	lines := strings.Split(s, "\n")
	out := lines[:0]
	for _, l := range lines {
		if l != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// UnescapedHTMLToText handles sources (Greenhouse) whose HTML arrives
// entity-escaped, e.g. "&lt;p&gt;Hello&lt;/p&gt;".
func UnescapedHTMLToText(s string) string {
	if strings.Contains(s, "&lt;") {
		s = html.UnescapeString(s)
	}
	return HTMLToText(s)
}

// CleanLines trims every line, collapses inner whitespace and keeps at most one
// blank line between paragraphs.
func CleanLines(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r", ""), "\n")
	out := make([]string, 0, len(lines))
	blank := false
	for _, l := range lines {
		l = strings.Join(strings.Fields(strings.ReplaceAll(l, " ", " ")), " ")
		if l == "" || l == "-" {
			if !blank && len(out) > 0 {
				out = append(out, "")
			}
			blank = true
			continue
		}
		blank = false
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// specialFold covers letters that Unicode normalization does not decompose.
var specialFold = strings.NewReplacer("ß", "ss", "ø", "o", "Ø", "O", "æ", "ae", "Æ", "AE",
	"œ", "oe", "Œ", "OE", "ł", "l", "Ł", "L", "đ", "d", "Đ", "D", "ı", "i", "þ", "th")

// Fold removes diacritics ("São Paulo" -> "Sao Paulo").
func Fold(s string) string {
	s = specialFold.Replace(s)
	if isASCII(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range norm.NFD.String(s) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// Normalize folds accents, lowercases and replaces every character that is
// not a letter, digit, '+' or '#' with a single space. Both texts and phrases
// are normalized the same way so that phrase matching is a substring search:
// "Node.js" -> "node js", "CI/CD" -> "ci cd", "C++" -> "c++".
func Normalize(s string) string {
	s = strings.ToLower(Fold(s))
	var b strings.Builder
	b.Grow(len(s))
	space := true
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '+' || r == '#' {
			b.WriteRune(r)
			space = false
			continue
		}
		if !space {
			b.WriteByte(' ')
			space = true
		}
	}
	return strings.TrimSpace(b.String())
}

// Padded returns " " + Normalize(s) + " ", ready for ContainsPhrase.
func Padded(s string) string { return " " + Normalize(s) + " " }

// ContainsPhrase reports whether the padded normalized text contains the
// phrase as whole words. padded must come from Padded.
func ContainsPhrase(padded, phrase string) bool {
	p := Normalize(phrase)
	if p == "" {
		return false
	}
	return strings.Contains(padded, " "+p+" ")
}

// ContainsAnyPhrase returns the first phrase found in the padded text.
func ContainsAnyPhrase(padded string, phrases []string) (string, bool) {
	for _, p := range phrases {
		if ContainsPhrase(padded, p) {
			return p, true
		}
	}
	return "", false
}

// stopwords are dropped by Words; they carry no matching signal.
var stopwords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`a an and are as at be been but by for from has have
		he her his i if in into is it its of on or our ours she so than that the their them
		then there these they this to was we were what when where which who will with you
		your yours e o os as de da do das dos em um uma para com por que se na no nas nos
		la el los las y en der die das und mit fur zu von ein eine`) {
		stopwords[w] = true
	}
}

// Words returns the normalized tokens of s without stopwords.
func Words(s string) []string {
	f := strings.Fields(Normalize(s))
	out := f[:0]
	for _, w := range f {
		if !stopwords[w] {
			out = append(out, w)
		}
	}
	return out
}

// Truncate cuts s to at most n runes, appending "…" when it had to cut.
func Truncate(s string, n int) string {
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n])) + "…"
}

var (
	emailRe = regexp.MustCompile(`(?i)[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}`)
	// "jobs [at] acme [dot] com", "jobs (at) acme.com"
	bracketAtRe = regexp.MustCompile(`(?i)\b([a-z0-9._%+\-]+)\s*(?:\[at\]|\(at\)|\{at\}|<at>)\s*([a-z0-9\-]+(?:(?:\s*(?:\[dot\]|\(dot\)|\{dot\})\s*|\s+dot\s+|\.)[a-z0-9\-]+)+)\b`)
	// "jobs at acme dot com" — the plain word "at" only counts when the domain
	// is spelled with "dot", otherwise "apply at jobs.acme.com" would match.
	wordAtRe = regexp.MustCompile(`(?i)\b([a-z0-9._%+\-]+)\s+at\s+([a-z0-9\-]+(?:(?:\s*(?:\[dot\]|\(dot\)|\{dot\})\s*|\s+dot\s+)[a-z0-9\-]+)+)\b`)
	dotRe    = regexp.MustCompile(`(?i)\s*(?:\[dot\]|\(dot\)|\{dot\})\s*|\s+dot\s+`)
)

// ignoredEmailParts filters addresses that are never a hiring contact.
var ignoredEmailParts = []string{"example.", "noreply", "no-reply", "donotreply", "@sentry", "@email.com", ".png", ".jpg", "privacy@", "abuse@", "@greenhouse.io", "@lever.co"}

// ExtractEmails finds e-mail addresses in plain text, including the common
// obfuscations used in Hacker News posts, deduplicated in order of appearance.
func ExtractEmails(text string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(e string) {
		e = strings.ToLower(strings.Trim(e, ".,;:()[]<> "))
		if !emailRe.MatchString(e) || seen[e] {
			return
		}
		for _, bad := range ignoredEmailParts {
			if strings.Contains(e, bad) {
				return
			}
		}
		seen[e] = true
		out = append(out, e)
	}
	for _, m := range emailRe.FindAllString(text, -1) {
		add(m)
	}
	for _, re := range []*regexp.Regexp{bracketAtRe, wordAtRe} {
		for _, m := range re.FindAllStringSubmatch(text, -1) {
			domain := dotRe.ReplaceAllString(m[2], ".")
			if strings.Contains(domain, ".") {
				add(m[1] + "@" + domain)
			}
		}
	}
	return out
}

// ExtractLinks returns the href values of anchors in an HTML fragment.
func ExtractLinks(s string) []string {
	z := xhtml.NewTokenizer(strings.NewReader(s))
	var out []string
	seen := map[string]bool{}
	for {
		switch z.Next() {
		case xhtml.ErrorToken:
			return out
		case xhtml.StartTagToken, xhtml.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			if string(name) != "a" || !hasAttr {
				continue
			}
			for {
				k, v, more := z.TagAttr()
				if string(k) == "href" {
					href := strings.TrimSpace(html.UnescapeString(string(v)))
					if href != "" && !seen[href] {
						seen[href] = true
						out = append(out, href)
					}
				}
				if !more {
					break
				}
			}
		}
	}
}

// UniqueSorted returns the distinct non-empty values of in, sorted.
func UniqueSorted(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
