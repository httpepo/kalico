package geo

import "testing"

func TestParse(t *testing.T) {
	cases := []struct {
		loc       string
		countries []string
		regions   []string
		remote    bool
	}{
		{"San Francisco, CA", []string{"US"}, nil, false},
		{"Austin, TX (Remote)", []string{"US"}, nil, true},
		{"Curitiba, PR, Brazil", []string{"BR"}, nil, false},
		{"Porto Alegre", []string{"BR"}, nil, false},
		{"Remote - EMEA", nil, []string{"emea"}, true},
		{"Remote, Europe", nil, []string{"europe"}, true},
		{"Lisbon or Remote (Portugal)", []string{"PT"}, nil, true},
		{"Anywhere in the World", nil, []string{"worldwide"}, true},
		{"London, UK", []string{"GB"}, nil, false},
		{"São Paulo", []string{"BR"}, nil, false},
		{"Remote - US & Canada", []string{"US", "CA"}, nil, true},
		{"Remote", nil, nil, true},
	}
	for _, c := range cases {
		info := Parse([]string{c.loc}, nil)
		if info.Remote != c.remote {
			t.Errorf("%q remote = %v", c.loc, info.Remote)
		}
		if len(info.Countries) != len(c.countries) {
			t.Errorf("%q countries = %v, want %v", c.loc, info.Countries, c.countries)
		}
		for _, code := range c.countries {
			if !info.Has(code) {
				t.Errorf("%q missing %s (%v)", c.loc, code, info.Countries)
			}
		}
		for _, r := range c.regions {
			if !info.Regions[r] {
				t.Errorf("%q missing region %s (%v)", c.loc, r, info.Regions)
			}
		}
	}
}

func TestRegionsAndCodes(t *testing.T) {
	pt := Parse([]string{"Porto, Portugal"}, nil)
	if !pt.InRegion("Europe") || !pt.InCountry("Portugal") || pt.InRegion("Worldwide") {
		t.Errorf("Portugal: %+v", pt)
	}
	br := Parse(nil, []string{"BR"})
	if !br.InRegion("LATAM") || !br.InRegion("Americas") || br.InRegion("Europe") {
		t.Errorf("Brazil: %+v", br)
	}
	emea := Parse([]string{"EMEA"}, nil)
	if !emea.InRegion("Europe") {
		t.Error("EMEA without countries should count as Europe")
	}
	for in, want := range map[string]string{"United States": "US", "us": "US", "Deutschland": "DE", "UK": "GB", "Brasil": "BR", "Narnia": ""} {
		if got := CountryCode(in); got != want {
			t.Errorf("CountryCode(%q) = %q, want %q", in, got, want)
		}
	}
	if !IsKnownRegion("Worldwide") || IsKnownRegion("Mars") {
		t.Error("IsKnownRegion")
	}
}
