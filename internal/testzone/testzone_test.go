package testzone

import "testing"

func TestIsTestZone(t *testing.T) {
	for name, want := range map[string]bool{
		"extdns-test-0123456789ab.example":   true,
		"extdns-test-e2e-0123456789.example": true,
		"extdns-test-.example":               false,
		"extdns-test-a.b.example":            false,
		"sub.extdns-test-abc.example":        false,
		"extdns-test-abc.example.com":        false,
		"extdns-test-abc.example.":           false,
		"example.com":                        false,
		"nic.at":                             false,
		"":                                   false,
	} {
		if got := IsTestZone(name); got != want {
			t.Errorf("IsTestZone(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestDeleteZoneRefusesOtherZones(t *testing.T) {
	c := &Client{} // no token, no HTTP client: a request would panic
	for _, name := range []string{"nic.at", "example.com", "sub.extdns-test-abc.example"} {
		if err := c.deleteZone(t.Context(), name); err == nil {
			t.Errorf("deleteZone(%q) did not refuse", name)
		}
		if err := c.createZone(t.Context(), name); err == nil {
			t.Errorf("createZone(%q) did not refuse", name)
		}
	}
}
