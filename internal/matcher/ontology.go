package matcher

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/textutil"
)

// vocabulary is the built-in skill ontology: canonical name followed by its
// synonyms, centered on the Apple ecosystem (SPM <-> Swift Package Manager,
// AppKit <-> macOS, Swift Concurrency <-> async/await) plus the stacks that
// matter for gating (React Native, Flutter, Kotlin...). Entries prefixed with
// "=" are matched case-sensitively on the original text because their
// lowercase form is an ordinary word ("Combine", "Realm", "React").
var vocabulary = []string{
	"Swift|swift 5|swift 6", "Objective-C|objective c|objc|obj c", "SwiftUI", "UIKit", "AppKit|macos development",
	"iOS|iphone os", "iPadOS|ipados", "macOS|mac os|mac os x|os x|osx", "watchOS|apple watch", "tvOS|apple tv", "visionOS|vision pro",
	"Mac Catalyst|catalyst", "=Combine", "Swift Concurrency|async await|structured concurrency|swift actors",
	"Grand Central Dispatch|gcd", "Core Data|coredata", "SwiftData", "Core Animation", "Core Graphics|coregraphics",
	"Core ML|coreml", "Create ML", "Core Location|corelocation", "AVFoundation|avkit", "ARKit", "RealityKit", "SceneKit",
	"SpriteKit", "=Metal", "MapKit", "HealthKit", "CloudKit", "StoreKit|in app purchase|in app purchases",
	"WidgetKit|widgets", "App Intents", "SiriKit", "HomeKit", "CallKit", "PushKit", "Push Notifications|apns|push notification",
	"WebKit|wkwebview", "Core Bluetooth|corebluetooth|bluetooth le|ble", "Core NFC|nfc", "Keychain", "Face ID|touch id|biometric authentication",
	"XCTest", "XCUITest", "Swift Testing", "Snapshot Testing|snapshot tests", "Unit Testing|unit tests|unit test",
	"UI Testing|ui tests", "TDD|test driven development", "Xcode", "=Instruments", "Swift Package Manager|spm",
	"CocoaPods", "Carthage", "Fastlane", "TestFlight", "App Store Connect", "Tuist", "XcodeGen", "Bazel", "SwiftLint",
	"CI/CD|continuous integration|continuous delivery|continuous deployment", "GitHub Actions", "Bitrise", "Xcode Cloud",
	"Jenkins", "CircleCI", "REST|restful|rest api|rest apis", "GraphQL", "gRPC", "JSON", "WebSockets|websocket",
	"Firebase|crashlytics", "=Realm", "SQLite", "MVVM", "MVC", "VIPER", "The Composable Architecture|tca|composable architecture",
	"Clean Architecture", "Coordinator Pattern|coordinators", "Redux", "RxSwift", "Alamofire", "SnapKit", "Lottie",
	"Accessibility|voiceover|a11y", "Localization|internationalization|i18n|l10n", "Dependency Injection",
	"Modularization|modular architecture", "Memory Management|automatic reference counting", "Sentry",
	"Kotlin", "Java", "Android", "Jetpack Compose", "React Native", "Flutter", "=Dart", "Ionic", "Xamarin",
	"Kotlin Multiplatform|kmp|kmm", "JavaScript", "TypeScript", "=React|reactjs|react js", "Node.js|nodejs|node js",
	"Python", "Golang", "Ruby", "Ruby on Rails|rails", "C++", "C#", "Rust", "PHP", "Scala", "AWS|amazon web services",
	"Google Cloud|gcp", "Azure", "Docker", "Kubernetes|k8s", "Terraform", "SQL", "PostgreSQL|postgres", "MySQL",
	"MongoDB|mongo", "Redis", "Git", "GitHub", "GitLab", "Agile|scrum|kanban", "Figma", "Design Systems|design system",
	"Machine Learning", "GraphQL Apollo|apollo graphql",
	// Names that are also ordinary words ("a solid foundation", "cursor-based
	// pagination", "dry run"): matched only as written.
	"=Foundation", "=Foundation Models", "=Cursor", "=DRY",
}

// Ontology maps skill phrases to canonical skill names.
type Ontology struct {
	phrases   []phrase                  // normalized, longest first
	exact     map[string]*regexp.Regexp // case-sensitive canonical skills
	canonical map[string]string         // normalized phrase -> canonical
	sorted    bool
}

type phrase struct {
	text      string // normalized
	canonical string
}

// NewOntology builds the built-in vocabulary plus the master CV skills and
// their aliases (mapped onto built-in canonicals when they overlap).
func NewOntology(cv *config.MasterCV) *Ontology {
	o := &Ontology{exact: map[string]*regexp.Regexp{}, canonical: map[string]string{}}
	for _, entry := range vocabulary {
		names := strings.Split(entry, "|")
		canon := names[0]
		if strings.HasPrefix(canon, "=") {
			canon = canon[1:]
			o.exact[canon] = regexp.MustCompile(`\b` + regexp.QuoteMeta(canon) + `\b`)
			names = names[1:]
		}
		o.add(canon, names...)
	}
	if cv != nil {
		for _, s := range cv.Skills {
			names := append([]string{s.Name}, s.Aliases...)
			canon := s.Name
			for _, n := range names {
				if c, ok := o.Canonical(n); ok {
					canon = c
					break
				}
			}
			o.add(canon, names...)
		}
	}
	return o
}

func (o *Ontology) add(canonical string, names ...string) {
	for _, n := range append([]string{canonical}, names...) {
		norm := textutil.Normalize(n)
		if norm == "" {
			continue
		}
		if _, dup := o.canonical[norm]; dup {
			continue
		}
		if _, cs := o.exact[canonical]; cs && norm == textutil.Normalize(canonical) {
			continue // matched by the case-sensitive regexp only
		}
		o.canonical[norm] = canonical
		o.phrases = append(o.phrases, phrase{text: norm, canonical: canonical})
	}
	o.sorted = false
}

// AddSynonyms registers more names for a canonical skill.
func (o *Ontology) AddSynonyms(canonical string, names ...string) { o.add(canonical, names...) }

// Canonical resolves any known name of a skill.
func (o *Ontology) Canonical(name string) (string, bool) {
	n := textutil.Normalize(name)
	if c, ok := o.canonical[n]; ok {
		return c, true
	}
	for c := range o.exact {
		if textutil.Normalize(c) == n {
			return c, true
		}
	}
	return "", false
}

// Extract returns canonical skill -> occurrences in text. Longer phrases are
// matched first and consumed, so "Swift Package Manager" does not also count
// as "Swift".
func (o *Ontology) Extract(text string) map[string]int {
	if !o.sorted {
		sort.SliceStable(o.phrases, func(i, j int) bool { return len(o.phrases[i].text) > len(o.phrases[j].text) })
		o.sorted = true
	}
	out := map[string]int{}
	padded := textutil.Padded(text)
	for _, p := range o.phrases {
		needle := " " + p.text + " "
		for {
			i := strings.Index(padded, needle)
			if i < 0 {
				break
			}
			out[p.canonical]++
			padded = padded[:i] + strings.Repeat(" ", len(needle)) + padded[i+len(needle):]
		}
	}
	for canon, re := range o.exact {
		if n := len(re.FindAllStringIndex(text, -1)); n > 0 {
			out[canon] += n
		}
	}
	return out
}

// Set returns the canonical skills present in text.
func (o *Ontology) Set(text string) map[string]bool {
	out := map[string]bool{}
	for s := range o.Extract(text) {
		out[s] = true
	}
	return out
}

// LoadESCO enriches synonyms from the ESCO v1.2.1 skills CSV
// (skills_en.csv: preferredLabel, altLabels separated by newlines). A concept
// is used only when its preferred label, ignoring a trailing qualifier such as
// "(computer programming)", already names a known skill; its alternative
// labels then become synonyms of that skill. Umbrella concepts that merely list
// a known skill among their alternative labels ("tools for software
// configuration management": Git, CFEngine, Rundeck...) are ignored, and every
// concept is judged against the vocabulary as it was before loading, so labels
// taken from one concept never pull in another. Synonyms only, never related
// skills: a JD asking for PRINCE2 must not count as Agile (§3, zero false
// positives).
func (o *Ontology) LoadESCO(path string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	header, err := r.Read()
	if err != nil {
		return 0, err
	}
	pref, alt := -1, -1
	for i, h := range header {
		switch strings.TrimSpace(strings.TrimPrefix(h, "\ufeff")) {
		case "preferredLabel":
			pref = i
		case "altLabels":
			alt = i
		}
	}
	if pref < 0 || alt < 0 {
		return 0, fmt.Errorf("esco: %s lacks preferredLabel/altLabels columns", path)
	}
	type synonym struct{ canonical, label string }
	var found []synonym
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, err
		}
		if pref >= len(rec) || alt >= len(rec) {
			continue
		}
		canon, ok := o.Canonical(rec[pref])
		if !ok {
			canon, ok = o.Canonical(escoQualifier.ReplaceAllString(rec[pref], ""))
		}
		if !ok {
			continue
		}
		for _, l := range append([]string{rec[pref]}, strings.Split(rec[alt], "\n")...) {
			if l = strings.TrimSpace(l); l != "" && len(l) <= 60 {
				found = append(found, synonym{canon, l})
			}
		}
	}
	added := 0
	for _, s := range found {
		if _, known := o.canonical[textutil.Normalize(s.label)]; !known {
			o.add(s.canonical, s.label)
			added++
		}
	}
	return added, nil
}

// escoQualifier is the disambiguating suffix of ESCO preferred labels:
// "Swift (computer programming)", "Jenkins (tools for software configuration
// management)".
var escoQualifier = regexp.MustCompile(`\s*\([^()]*\)\s*$`)
