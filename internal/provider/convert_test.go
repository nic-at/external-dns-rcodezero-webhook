package provider

import (
	"strings"
	"testing"
)

func TestCanonicalTargetAndAPIContent(t *testing.T) {
	tests := []struct {
		recordType, in, canonical, content string
	}{
		{"A", " 192.0.2.1 ", "192.0.2.1", "192.0.2.1"},
		{"AAAA", "2001:0DB8:0000:0000:0000:0000:0000:0001", "2001:db8::1", "2001:db8::1"},
		{"CNAME", "Target.Example.com", "target.example.com", "target.example.com."},
		{"CNAME", "target.example.com.", "target.example.com", "target.example.com."},
		{"ALIAS", "target.example.com", "target.example.com", "target.example.com."},
		{"NS", "ns1.example.com.", "ns1.example.com", "ns1.example.com."},
		{"PTR", "host.example.com", "host.example.com", "host.example.com."},
		{"DNAME", "other.example.com", "other.example.com", "other.example.com."},
		{"MX", "10 Mail.example.com.", "10 mail.example.com", "10 mail.example.com."},
		{"MX", "10 mail.example.com", "10 mail.example.com", "10 mail.example.com."},
		{"MX", "0 .", "0 .", "0 ."},
		{"SRV", "10 5 443 srv.example.com", "10 5 443 srv.example.com.", "10 5 443 srv.example.com."},
		{"SRV", "10  5 443 SRV.example.com.", "10 5 443 srv.example.com.", "10 5 443 srv.example.com."},
		{"TXT", "v=spf1 -all", "v=spf1 -all", `"v=spf1 -all"`},
		{"TXT", `"v=spf1 -all"`, "v=spf1 -all", `"v=spf1 -all"`},
		{"TXT", `"part one" "part two"`, "part onepart two", `"part onepart two"`},
		{"TXT", `say "hi" \ bye`, `say "hi" \ bye`, `"say \\\"hi\\\" \\\\ bye"`},
		{"TXT", `"say \"hi\" \\ bye"`, `say "hi" \ bye`, `"say \\\"hi\\\" \\\\ bye"`},
		{"TXT", "ü", "ü", `"\195\188"`},
		{"TXT", `"\195\188"`, "ü", `"\195\188"`},
		{"TXT", `"unterminated`, `"unterminated`, `"\\\"unterminated"`},
		{"TXT", "", "", `""`},
		{"NAPTR", `100 10 "u" "E2U+sip" "!^.*$!sip:info@example.com!" .`, `100 10 "u" "E2U+sip" "!^.*$!sip:info@example.com!" .`, `100 10 "u" "E2U+sip" "!^.*$!sip:info@example.com!" .`},
		{"CAA", `0 issue "letsencrypt.org"`, `0 issue "letsencrypt.org"`, `0 issue "letsencrypt.org"`},
	}
	for _, tt := range tests {
		t.Run(tt.recordType+" "+tt.in, func(t *testing.T) {
			if got := canonicalTarget(tt.recordType, tt.in); got != tt.canonical {
				t.Errorf("canonicalTarget = %q, want %q", got, tt.canonical)
			}
			content := apiContent(tt.recordType, tt.in)
			if content != tt.content {
				t.Errorf("apiContent = %q, want %q", content, tt.content)
			}
			// What the API stores and returns must read back as the canonical form.
			stored := content
			if isTextType(tt.recordType) {
				stored = quoteTXT(tt.in, false)
			}
			if got := canonicalTarget(tt.recordType, stored); got != tt.canonical {
				t.Errorf("canonicalTarget(%q) = %q, want %q", stored, got, tt.canonical)
			}
		})
	}
}

func TestQuoteTXTSplitsLongText(t *testing.T) {
	text := strings.Repeat("a", 255) + strings.Repeat("b", 255) + "c"
	want := `"` + strings.Repeat("a", 255) + `" "` + strings.Repeat("b", 255) + `" "c"`
	if got := quoteTXT(text, false); got != want {
		t.Errorf("quoteTXT split wrong:\n got %q\nwant %q", got, want)
	}
	if got := unquoteTXT(want); got != text {
		t.Errorf("unquoteTXT did not restore the text")
	}
}

func TestFindZone(t *testing.T) {
	zones := []string{"sub.example.com", "example.com"}
	tests := []struct {
		name, zone string
		ok         bool
	}{
		{"example.com", "example.com", true},
		{"www.example.com", "example.com", true},
		{"a.sub.example.com", "sub.example.com", true},
		{"notexample.com", "", false},
		{"example.org", "", false},
	}
	for _, tt := range tests {
		zone, ok := findZone(zones, tt.name)
		if zone != tt.zone || ok != tt.ok {
			t.Errorf("findZone(%q) = %q, %v; want %q, %v", tt.name, zone, ok, tt.zone, tt.ok)
		}
	}
}
