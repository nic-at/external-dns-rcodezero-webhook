package provider_test

import (
	"context"
	"slices"
	"testing"

	"sigs.k8s.io/external-dns/endpoint"
	"sigs.k8s.io/external-dns/plan"

	"github.com/nic-at/external-dns-rcodezero-webhook/internal/provider"
	"github.com/nic-at/external-dns-rcodezero-webhook/internal/rcodezero"
)

// recorder is an API that has one zone and records the changes it is sent.
type recorder struct {
	zone    string
	rrsets  []rcodezero.RRSet
	changes []rcodezero.RRSetChange
}

func (r *recorder) ListZones(context.Context) ([]rcodezero.Zone, error) {
	return []rcodezero.Zone{{Domain: r.zone, Type: rcodezero.ZoneTypeMaster}}, nil
}

func (r *recorder) ListRRSets(context.Context, string) ([]rcodezero.RRSet, error) {
	return r.rrsets, nil
}

func (r *recorder) PatchRRSets(_ context.Context, _ string, changes []rcodezero.RRSetChange) error {
	r.changes = append(r.changes, changes...)
	return nil
}

// TestChangesAreOrderedForPartialFailure checks the order of the changes to a
// zone. More than 1000 of them are sent as several requests, and if a later
// one fails, no ownership record may be left without its record: deletions
// come first, and within deletions, creations and updates the ownership
// records (TXT) come before the other records.
func TestChangesAreOrderedForPartialFailure(t *testing.T) {
	const zone = "example.test"
	ep := func(name, recordType, target string) *endpoint.Endpoint {
		return endpoint.NewEndpoint(name+"."+zone, recordType, target)
	}
	api := &recorder{zone: zone}
	// Names that sort before and after their ownership records.
	names := []string{"0old", "zold"}
	var changes plan.Changes
	for _, n := range names {
		api.rrsets = append(api.rrsets,
			rcodezero.RRSet{Name: n + "." + zone + ".", Type: "A"},
			rcodezero.RRSet{Name: "a._extdns." + n + "." + zone + ".", Type: "TXT"},
		)
		changes.Delete = append(changes.Delete, ep(n, "A", "192.0.2.1"), ep("a._extdns."+n, "TXT", "owner"))
	}
	for _, n := range []string{"0new", "znew"} {
		changes.Create = append(changes.Create, ep(n, "A", "192.0.2.1"), ep("a._extdns."+n, "TXT", "owner"))
	}
	for _, n := range []string{"0upd", "zupd"} {
		changes.UpdateNew = append(changes.UpdateNew, ep(n, "A", "192.0.2.1"), ep("a._extdns."+n, "TXT", "owner"))
	}

	p := provider.New(api, provider.Config{})
	if err := p.ApplyChanges(t.Context(), &changes); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range api.changes {
		if step := c.ChangeType + " " + c.Type; len(got) == 0 || got[len(got)-1] != step {
			got = append(got, step)
		}
	}
	want := []string{"delete TXT", "delete A", "add TXT", "add A", "update TXT", "update A"}
	if !slices.Equal(got, want) {
		t.Errorf("order of the changes is %v, want %v", got, want)
	}
	if len(api.changes) != 12 {
		t.Errorf("got %d changes, want 12", len(api.changes))
	}
}
