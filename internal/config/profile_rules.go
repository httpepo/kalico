package config

import (
	"strings"
	"time"
)

// ProfileRules mirrors config/profile_rules.yaml (documentation §2.2).
type ProfileRules struct {
	Freshness      Freshness      `yaml:"freshness"`
	WorkplaceRules WorkplaceRules `yaml:"workplace_rules"`
	StackRules     StackRules     `yaml:"stack_rules"`
	SalaryFloor    SalaryFloor    `yaml:"salary_floor"`
	GeoReview      GeoReview      `yaml:"geo_review"`
	// IgnoredGaps are requirements the candidate does not care about: they
	// never count as gaps in the coverage or for the auditor.
	IgnoredGaps []string `yaml:"ignored_gaps"`
}

// GeoReview decides what happens to a strong match whose only doubt is the
// location or the work authorization (auditor REVISAO_MANUAL_GEO).
type GeoReview struct {
	// ApplyLanguages lists the posting languages applied to anyway, hoping
	// for visa sponsorship; any other language waits for a person.
	ApplyLanguages []string `yaml:"apply_languages"`
}

// SalaryFloor is the minimum annual salary per currency (ISO 4217 code),
// compared with the lower bound of the posted range. Hybrid counts as
// on-site; a currency without a floor is not filtered.
type SalaryFloor struct {
	Remote map[string]float64 `yaml:"remote"`
	Onsite map[string]float64 `yaml:"onsite"`
}

// For returns the annual floor in currency for a job accepted under region:
// the remote floors for "remote…" regions, the on-site ones otherwise.
func (f SalaryFloor) For(region, currency string) (float64, bool) {
	floors := f.Onsite
	if strings.HasPrefix(region, "remote") {
		floors = f.Remote
	}
	floor, ok := floors[currency]
	return floor, ok && floor > 0
}

// Freshness controls the recency rules.
type Freshness struct {
	SameDayOnly bool `yaml:"same_day_only"`
	// MaxAgeHours rejects postings older than this many hours (0 = no
	// limit). Without same_day_only it is the freshness window, for job
	// boards that list postings a day late.
	MaxAgeHours      float64 `yaml:"max_age_hours"`
	IdealMaxAgeHours float64 `yaml:"ideal_max_age_hours"`
	Timezone         string  `yaml:"timezone"`

	loc *time.Location
}

// Location is the parsed Timezone (UTC when unset).
func (f *Freshness) Location() *time.Location {
	if f.loc == nil {
		return time.UTC
	}
	return f.loc
}

// WorkplaceRules groups the on-site and remote rules.
type WorkplaceRules struct {
	OnsiteOrHybrid OnsiteRules `yaml:"onsite_or_hybrid"`
	Remote         RemoteRules `yaml:"remote"`
}

// OnsiteRules lists the only cities where on-site/hybrid work is accepted.
type OnsiteRules struct {
	Allowed []OnsiteCity `yaml:"allowed"`
}

// Visa check modes for OnsiteCity.VisaCheckMode.
const (
	VisaUSCISOrMention = "uscis_db_or_jd_mention"
	VisaUSCISOnly      = "uscis_db"
	VisaMentionOnly    = "jd_mention"
)

// OnsiteCity is an accepted on-site/hybrid location.
type OnsiteCity struct {
	// City empty with Country set accepts any city of that country.
	City                   string   `yaml:"city"`
	Aliases                []string `yaml:"aliases"`
	Country                string   `yaml:"country"`
	RequireVisaSponsorship bool     `yaml:"require_visa_sponsorship"`
	VisaCheckMode          string   `yaml:"visa_check_mode"`
	// BlockTerms reject the job ("US Citizen Only", "Security Clearance")
	// unless its description offers visa sponsorship.
	BlockTerms []string `yaml:"block_terms"`
}

// Names returns the city and its aliases.
func (c OnsiteCity) Names() []string { return append([]string{c.City}, c.Aliases...) }

// WholeCountry reports an entry without a city: any city of Country.
func (c OnsiteCity) WholeCountry() bool { return strings.TrimSpace(c.City) == "" }

// Label names the entry in the region of an accepted job.
func (c OnsiteCity) Label() string {
	if c.WholeCountry() {
		return c.Country
	}
	return c.City
}

// RemoteRules lists the regions/countries where remote jobs are accepted.
type RemoteRules struct {
	AllowedRegions []RemoteRegion `yaml:"allowed_regions"`
}

// RemoteRegion is one accepted remote market. Exactly one of Region or
// Country is set. Region understands "Europe", "Worldwide", "LATAM",
// "Americas", "North America" and "EMEA".
type RemoteRegion struct {
	Region                string   `yaml:"region"`
	Country               string   `yaml:"country"`
	AllowedLanguages      []string `yaml:"allowed_languages"`
	BlockTerms            []string `yaml:"block_terms"`
	OnlyLargeCompanies    bool     `yaml:"only_large_companies"`
	LargeCompanyWhitelist []string `yaml:"large_company_whitelist"`
}

// Label is "region:Europe" or "country:Portugal".
func (r RemoteRegion) Label() string {
	if r.Region != "" {
		return "remote:" + r.Region
	}
	return "remote:" + r.Country
}

// StackRules gate postings on technology.
type StackRules struct {
	MustHaveAny  []string `yaml:"must_have_any"`
	NegativeGate []string `yaml:"negative_gate"`
	// TitleMustHaveAny, when set, requires one of these in the job title, so
	// a backend or product role that merely mentions iOS stays out.
	TitleMustHaveAny []string `yaml:"title_must_have_any"`
	// TitleRejectAny rejects titles naming another platform or function
	// ("Android", "Product Manager"), unless the title also has one of
	// TitleKeepAny ("Mobile Engineer (iOS/Android)" stays).
	TitleRejectAny []string `yaml:"title_reject_any"`
	TitleKeepAny   []string `yaml:"title_keep_any"`
}

// LoadProfileRules reads and validates profile_rules.yaml.
func LoadProfileRules(path string) (*ProfileRules, error) {
	var r ProfileRules
	if err := decodeStrict(path, &r); err != nil {
		return nil, err
	}
	return &r, r.validate()
}

func (r *ProfileRules) validate() error {
	v := &validationErrors{file: ProfileRulesFile}
	f := &r.Freshness
	if f.IdealMaxAgeHours <= 0 {
		f.IdealMaxAgeHours = 4
	}
	switch {
	case f.MaxAgeHours < 0:
		v.addf("freshness.max_age_hours must be 0 or more")
	case !f.SameDayOnly && f.MaxAgeHours == 0:
		v.addf("freshness: set same_day_only or max_age_hours, otherwise postings of any age pass")
	}
	if f.Timezone == "" {
		f.Timezone = "UTC"
	}
	loc, err := time.LoadLocation(f.Timezone)
	if err != nil {
		v.addf("freshness.timezone %q: %v", f.Timezone, err)
	} else {
		f.loc = loc
	}
	for i, c := range r.WorkplaceRules.OnsiteOrHybrid.Allowed {
		if strings.TrimSpace(c.City) == "" && strings.TrimSpace(c.Country) == "" {
			v.addf("onsite_or_hybrid.allowed[%d] needs a city or a country", i)
		}
		if c.RequireVisaSponsorship {
			switch c.VisaCheckMode {
			case "":
				r.WorkplaceRules.OnsiteOrHybrid.Allowed[i].VisaCheckMode = VisaUSCISOrMention
			case VisaUSCISOrMention, VisaUSCISOnly, VisaMentionOnly:
			default:
				v.addf("onsite_or_hybrid.allowed[%d].visa_check_mode %q is unknown", i, c.VisaCheckMode)
			}
		}
	}
	for i, rr := range r.WorkplaceRules.Remote.AllowedRegions {
		if (rr.Region == "") == (rr.Country == "") {
			v.addf("remote.allowed_regions[%d] must set exactly one of region or country", i)
		}
		for _, l := range rr.AllowedLanguages {
			if len(l) != 2 {
				v.addf("remote.allowed_regions[%d].allowed_languages: %q is not an ISO 639-1 code", i, l)
			}
		}
		if rr.OnlyLargeCompanies && len(rr.LargeCompanyWhitelist) == 0 {
			v.addf("remote.allowed_regions[%d]: only_large_companies needs large_company_whitelist", i)
		}
	}
	if len(r.StackRules.MustHaveAny) == 0 {
		v.addf("stack_rules.must_have_any must list at least one technology")
	}
	return v.err()
}
