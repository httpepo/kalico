// Certification vocabulary adapted from freehire
// (https://github.com/strelov1/freehire, internal/candidate/hardconstraint/credentials).
// Copyright (c) 2026 freehire contributors. MIT License.

package matcher

import (
	"strings"

	"github.com/httpepo/kalico/internal/textutil"
)

type credential struct {
	slug           string
	label          string
	aliases        []string
	proseAmbiguous bool
}

var credentials = []credential{
	{slug: "aws-solutions-architect", label: "AWS Certified Solutions Architect", aliases: []string{"aws certified solutions architect", "aws solutions architect", "aws sa", "saa c03"}},
	{slug: "aws-developer", label: "AWS Certified Developer", aliases: []string{"aws certified developer", "aws developer associate", "dva c02"}},
	{slug: "aws-sysops", label: "AWS Certified SysOps Administrator", aliases: []string{"aws certified sysops administrator", "aws sysops"}},
	{slug: "gcp-associate-cloud-engineer", label: "Google Associate Cloud Engineer", aliases: []string{"google associate cloud engineer", "gcp associate cloud engineer", "associate cloud engineer"}},
	{slug: "gcp-professional-cloud-architect", label: "Google Professional Cloud Architect", aliases: []string{"google professional cloud architect", "gcp professional cloud architect", "professional cloud architect"}},
	{slug: "azure-administrator", label: "Microsoft Azure Administrator", aliases: []string{"microsoft azure administrator", "azure administrator associate", "az 104"}},
	{slug: "azure-solutions-architect", label: "Azure Solutions Architect Expert", aliases: []string{"azure solutions architect expert", "az 305"}},
	{slug: "cka", label: "Certified Kubernetes Administrator (CKA)", aliases: []string{"certified kubernetes administrator", "cka"}},
	{slug: "ckad", label: "Certified Kubernetes Application Developer (CKAD)", aliases: []string{"certified kubernetes application developer", "ckad"}},
	{slug: "terraform-associate", label: "HashiCorp Certified: Terraform Associate", aliases: []string{"hashicorp certified terraform associate", "terraform associate"}},
	{slug: "comptia-security-plus", label: "CompTIA Security+", aliases: []string{"comptia security+", "security+", "sec+"}},
	{slug: "comptia-network-plus", label: "CompTIA Network+", aliases: []string{"comptia network+", "network+"}},
	{slug: "comptia-a-plus", label: "CompTIA A+", aliases: []string{"comptia a+", "a+"}, proseAmbiguous: true},
	{slug: "cissp", label: "CISSP", aliases: []string{"certified information systems security professional", "cissp"}},
	{slug: "cisa", label: "CISA (Certified Information Systems Auditor)", aliases: []string{"certified information systems auditor", "cisa"}},
	{slug: "cism", label: "CISM (Certified Information Security Manager)", aliases: []string{"certified information security manager", "cism"}},
	{slug: "ceh", label: "Certified Ethical Hacker (CEH)", aliases: []string{"certified ethical hacker", "ceh"}},
	{slug: "oscp", label: "OSCP (Offensive Security Certified Professional)", aliases: []string{"offensive security certified professional", "oscp"}},
	{slug: "pmp", label: "PMP (Project Management Professional)", aliases: []string{"project management professional", "pmp"}},
	{slug: "csm", label: "Certified ScrumMaster (CSM)", aliases: []string{"certified scrummaster", "certified scrum master", "csm"}, proseAmbiguous: true},
	{slug: "itil", label: "ITIL Foundation", aliases: []string{"itil foundation", "itil"}},
	{slug: "cpa", label: "CPA (Certified Public Accountant)", aliases: []string{"certified public accountant", "cpa"}, proseAmbiguous: true},
	{slug: "cfa", label: "CFA (Chartered Financial Analyst)", aliases: []string{"chartered financial analyst", "cfa"}},
	{slug: "pe-license", label: "Professional Engineer (PE) license", aliases: []string{"professional engineer license", "pe license"}},
	{slug: "cdl", label: "commercial driver's license (CDL)", aliases: []string{"commercial driver s license", "commercial drivers license", "cdl"}},
}

func scanJobCredentials(text string) []credential {
	return scanCredentials(text, false)
}

func scanCVCredentials(lines []string) map[string]bool {
	held := map[string]bool{}
	for _, line := range lines {
		for _, c := range scanCredentials(line, true) {
			held[c.slug] = true
		}
	}
	return held
}

func scanCredentials(text string, allowBareAcronyms bool) []credential {
	padded := textutil.Padded(text)
	var found []credential
	for _, c := range credentials {
		speltOutOnly := c.proseAmbiguous && !allowBareAcronyms
		for _, alias := range c.aliases {
			if speltOutOnly && !strings.Contains(alias, " ") {
				continue
			}
			if textutil.ContainsPhrase(padded, alias) {
				found = append(found, c)
				break
			}
		}
	}
	return found
}
