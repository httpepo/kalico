package db

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestParseUSCISYearlyCSV(t *testing.T) {
	in := "Fiscal Year,Employer,Initial Approval,Initial Denial,Continuing Approval,Continuing Denial,NAICS,Tax ID,State,City,ZIP\n" +
		"2023,STRIPE INC,\"1,050\",3,400,1,52,1234,CA,SAN FRANCISCO,94080\n" +
		"2023,,5,0,0,0,52,0,CA,X,0\n"
	got, err := ParseUSCIS(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "STRIPE INC" || got[0].Approvals != 1450 || got[0].Denials != 4 || got[0].FiscalYear != 2023 {
		t.Errorf("got %+v", got)
	}
}

func TestParseUSCISDataHubExportUTF16Tabs(t *testing.T) {
	text := "Line by line\tFiscal Year   \tEmployer (Petitioner) Name\tTax ID\tIndustry (NAICS) Code\tPetitioner City\tPetitioner State\t" +
		"Petitioner Zip Code\tNew Employment Approval\tNew Employment Denial\tContinuation Approval\tContinuation Denial\t" +
		"Change with Same Employer Approval\tChange with Same Employer Denial\n" +
		"1\t2025\tMeta Platforms, Inc.\t1111\t51\tMenlo Park\tCA\t94025\t900\t10\t1,200\t5\t300\t2\n"
	u := utf16.Encode([]rune(text))
	var b bytes.Buffer
	b.Write([]byte{0xFF, 0xFE})
	for _, r := range u {
		b.WriteByte(byte(r))
		b.WriteByte(byte(r >> 8))
	}
	got, err := ParseUSCIS(&b)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "Meta Platforms, Inc." || got[0].Approvals != 2400 || got[0].Denials != 17 || got[0].FiscalYear != 2025 {
		t.Errorf("got %+v", got)
	}
}
