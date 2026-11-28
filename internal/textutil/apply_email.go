package textutil

import (
	"regexp"
	"sort"
	"strings"
)

// applyCueRe marks the sentence that invites candidates to write: "send your
// CV to", "apply by e-mail", "candidaturas para", "Bewerbung an"...
var applyCueRe = regexp.MustCompile(`(?i)(\bapply\b|\bapplying\b|\bapplications?\b|\bsend (us )?(your |a |an )?(cv|resume|résumé|portfolio|application)|\be-?mail (us|your|me)\b|\bwrite to us\b|\breach out\b|\bget in touch\b|\binterested\?|\bcandidat\w*|\benvi[ea]\w*|\bcurr[ií]culo|\bcv\b|\bresum[eé]\b|\brésumé\b|\bbewerb\w*|\bpostul\w*)`)

// applicationLocalRe are mailbox names that only exist to receive
// applications (jobs@, careers@, vagas@...): no cue is needed for them.
var applicationLocalRe = regexp.MustCompile(`^(jobs?|careers?|hiring|recruit\w*|talent\w*|hr|rh|people|vagas|emprego|empleo|karriere|bewerbung\w*|apply|join\w*|work)([._+-].*)?$`)

// notApplicationLocal are mailbox names that never receive applications
// even when a cue word is nearby ("questions about your application data:
// privacy@acme.com").
var notApplicationLocal = []string{"privacy", "gdpr", "dpo", "dataprotection", "data-protection", "data.protection",
	"accommodation", "accessibility", "accessible", "fraud", "abuse", "legal", "compliance", "ethics", "whistle",
	"security", "press", "media", "marketing", "sales", "billing", "invoice", "support", "help", "unsubscribe",
	"noreply", "no-reply", "donotreply", "postmaster", "webmaster"}

// ApplicationEmail returns the address a posting asks candidates to send
// their application to, or "" when no address appears right after an
// application cue in the same paragraph. Privacy, accessibility, fraud and
// support mailboxes are never returned.
func ApplicationEmail(text string) string {
	type hit struct {
		start int
		email string
	}
	var hits []hit
	for _, loc := range emailRe.FindAllStringIndex(text, -1) {
		hits = append(hits, hit{loc[0], text[loc[0]:loc[1]]})
	}
	for _, re := range []*regexp.Regexp{bracketAtRe, wordAtRe} {
		for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
			domain := dotRe.ReplaceAllString(text[m[4]:m[5]], ".")
			if strings.Contains(domain, ".") {
				hits = append(hits, hit{m[0], text[m[2]:m[3]] + "@" + domain})
			}
		}
	}
	sort.SliceStable(hits, func(i, k int) bool { return hits[i].start < hits[k].start })
	for _, h := range hits {
		e := strings.ToLower(strings.Trim(h.email, ".,;:()[]<> "))
		if !emailRe.MatchString(e) || ignoredEmail(e) {
			continue
		}
		local, _, _ := strings.Cut(e, "@")
		if containsAny(local, notApplicationLocal) {
			continue
		}
		if applicationLocalRe.MatchString(local) {
			return e
		}
		window := text[max(0, h.start-160):h.start]
		if i := strings.LastIndex(window, "\n\n"); i >= 0 {
			window = window[i:] // stay in the paragraph of the address
		}
		if applyCueRe.MatchString(window) {
			return e
		}
	}
	return ""
}

func ignoredEmail(e string) bool { return containsAny(e, ignoredEmailParts) }

func containsAny(s string, parts []string) bool {
	for _, p := range parts {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}
