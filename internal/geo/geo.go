// Package geo turns free-text job locations ("Remote - EMEA", "Austin, TX",
// "Curitiba, PR") plus structured country codes into countries, regions and
// a remote flag, so the rules engine can apply profile_rules.yaml.
package geo

import (
	"regexp"
	"sort"
	"strings"

	"github.com/httpepo/kalico/internal/textutil"
)

type phrase struct {
	text string // normalized
	code string // ISO code, or "" for region tags
	tag  string // region tag
}

var (
	phrases         []phrase // longest first
	countryRegions  = map[string][]string{}
	countryNames    = map[string]string{} // normalized name -> code
	usStateCodes    = map[string]bool{}
	brStateCodes    = map[string]bool{}
	commaCodeRegexp = regexp.MustCompile(`,\s*([A-Z]{2})\b`)
)

func init() {
	for _, line := range strings.Split(strings.TrimSpace(countryData), "\n") {
		parts := strings.SplitN(line, "|", 3)
		if len(parts) != 3 {
			continue
		}
		code := parts[0]
		countryRegions[code] = strings.Split(parts[1], ",")
		for i, name := range strings.Split(parts[2], ";") {
			n := textutil.Normalize(name)
			phrases = append(phrases, phrase{text: n, code: code})
			if i == 0 {
				countryNames[n] = code
			}
		}
	}
	for _, entry := range strings.Split(usStates, ";") {
		entry = strings.TrimSpace(entry)
		code, name, _ := strings.Cut(entry, " ")
		usStateCodes[code] = true
		phrases = append(phrases, phrase{text: textutil.Normalize(name), code: "US"})
	}
	for _, c := range strings.Split(brStates, ";") {
		brStateCodes[c] = true
	}
	for tag, list := range regionPhrases {
		for _, p := range list {
			phrases = append(phrases, phrase{text: textutil.Normalize(p), tag: tag})
		}
	}
	sort.SliceStable(phrases, func(i, j int) bool { return len(phrases[i].text) > len(phrases[j].text) })
}

// Info is what a set of locations says about geography.
type Info struct {
	Countries map[string]bool // ISO 3166-1 alpha-2
	Regions   map[string]bool // europe, emea, latam, americas, north_america, apac, worldwide
	Remote    bool            // a remote keyword was present
}

// Parse analyzes location strings and structured country codes/names.
func Parse(locations []string, countries []string) Info {
	info := Info{Countries: map[string]bool{}, Regions: map[string]bool{}}
	for _, c := range countries {
		if code := CountryCode(c); code != "" {
			info.Countries[code] = true
		}
	}
	for _, loc := range locations {
		info.add(loc)
	}
	return info
}

func (info *Info) add(loc string) {
	if strings.TrimSpace(loc) == "" {
		return
	}
	padded := textutil.Padded(loc)
	for _, p := range remotePhrases {
		if textutil.ContainsPhrase(padded, p) {
			info.Remote = true
			break
		}
	}
	found := false
	for _, p := range phrases {
		needle := " " + p.text + " "
		if !strings.Contains(padded, needle) {
			continue
		}
		// consume the match so "porto alegre" does not also yield "porto"
		padded = strings.Replace(padded, needle, strings.Repeat(" ", len(needle)), 1)
		if p.code != "" {
			info.Countries[p.code] = true
			found = true
		} else {
			info.Regions[p.tag] = true
		}
	}
	// "Austin, TX" / "Curitiba, PR": two-letter codes after a comma
	for _, m := range commaCodeRegexp.FindAllStringSubmatch(loc, -1) {
		switch code := m[1]; {
		case usStateCodes[code] && !info.Countries["BR"]:
			info.Countries["US"] = true
		case brStateCodes[code] && !info.Countries["US"]:
			info.Countries["BR"] = true
		case !found && countryRegions[code] != nil:
			info.Countries[code] = true
		}
	}
}

// CountryCode maps a country name or ISO code to its ISO alpha-2 code.
func CountryCode(s string) string {
	s = strings.TrimSpace(s)
	if len(s) == 2 {
		up := strings.ToUpper(s)
		if up == "UK" {
			return "GB"
		}
		if countryRegions[up] != nil {
			return up
		}
	}
	n := textutil.Normalize(s)
	if code, ok := countryNames[n]; ok {
		return code
	}
	for _, p := range phrases {
		if p.code != "" && p.text == n {
			return p.code
		}
	}
	return ""
}

// Has reports whether the country code is present.
func (info Info) Has(code string) bool { return info.Countries[code] }

// Unspecified reports that no country or region was found.
func (info Info) Unspecified() bool { return len(info.Countries) == 0 && len(info.Regions) == 0 }

// InCountry matches a config country name ("Portugal", "United States").
func (info Info) InCountry(name string) bool {
	code := CountryCode(name)
	return code != "" && info.Countries[code]
}

// InRegion matches a config region name. Countries count toward the regions
// they belong to (Portugal is in Europe, Brazil is in LATAM and the Americas).
func (info Info) InRegion(region string) bool {
	tag := regionTag(region)
	switch tag {
	case "":
		return false
	case "worldwide":
		return info.Regions["worldwide"]
	case "emea":
		if info.Regions["emea"] || info.Regions["europe"] {
			return true
		}
		for c := range info.Countries {
			if inRegion(c, "europe") || inRegion(c, "emea") {
				return true
			}
		}
		return false
	}
	if info.Regions[tag] {
		return true
	}
	if tag == "europe" && info.Regions["emea"] && len(info.Countries) == 0 {
		return true // "EMEA" without countries includes Europe
	}
	for c := range info.Countries {
		if inRegion(c, tag) {
			return true
		}
	}
	return false
}

func regionTag(region string) string {
	switch textutil.Normalize(region) {
	case "europe", "eu", "european union":
		return "europe"
	case "worldwide", "anywhere", "global", "world":
		return "worldwide"
	case "latam", "latin america", "south america":
		return "latam"
	case "americas", "the americas":
		return "americas"
	case "north america":
		return "north_america"
	case "emea":
		return "emea"
	case "apac", "asia pacific":
		return "apac"
	}
	return ""
}

func inRegion(code, tag string) bool {
	for _, r := range countryRegions[code] {
		if r == tag {
			return true
		}
	}
	return false
}

// IsKnownRegion reports whether a config region name is understood.
func IsKnownRegion(region string) bool { return regionTag(region) != "" }

// HasRemoteWord reports whether free text mentions remote work.
func HasRemoteWord(s string) bool {
	_, ok := textutil.ContainsAnyPhrase(textutil.Padded(s), remotePhrases)
	return ok
}
