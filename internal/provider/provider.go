// Package provider implements the external-dns provider interface on top of
// the RcodeZero DNS API.
package provider

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	log "github.com/sirupsen/logrus"
	"sigs.k8s.io/external-dns/endpoint"
	"sigs.k8s.io/external-dns/plan"
	extprovider "sigs.k8s.io/external-dns/provider"

	"github.com/nic-at/external-dns-rcodezero-webhook/internal/rcodezero"
)

// DefaultTTL is used for records external-dns does not request a TTL for.
const DefaultTTL = 300

const recordTypeSOA = "SOA"

// PropertyDisabled is the provider specific property of record sets that have
// disabled records. Its value lists their targets. Desired endpoints never
// have it, so external-dns updates the record sets it owns, which enables or
// removes those records, and leaves the ones of others alone.
const PropertyDisabled = "rcodezero/disabled"

// API is the part of the RcodeZero client the provider uses.
type API interface {
	ListZones(ctx context.Context) ([]rcodezero.Zone, error)
	ListRRSets(ctx context.Context, zone string) ([]rcodezero.RRSet, error)
	PatchRRSets(ctx context.Context, zone string, changes []rcodezero.RRSetChange) error
}

// Config holds the provider settings.
type Config struct {
	// DomainFilter limits the zones and record names that are managed.
	DomainFilter *endpoint.DomainFilter
	// DefaultTTL is applied to records without a TTL. Zero means DefaultTTL.
	DefaultTTL int64
	// DryRun logs changes instead of applying them.
	DryRun bool
}

// Provider is an external-dns provider for RcodeZero.
type Provider struct {
	extprovider.BaseProvider

	api          API
	domainFilter *endpoint.DomainFilter
	defaultTTL   int64
	dryRun       bool
}

var _ extprovider.Provider = (*Provider)(nil)

// New returns a provider using the given API client.
func New(api API, cfg Config) *Provider {
	p := &Provider{
		api:          api,
		domainFilter: cfg.DomainFilter,
		defaultTTL:   cfg.DefaultTTL,
		dryRun:       cfg.DryRun,
	}
	if p.domainFilter == nil {
		p.domainFilter = endpoint.NewDomainFilter(nil)
	}
	if p.defaultTTL <= 0 {
		p.defaultTTL = DefaultTTL
	}
	p.defaultTTL = max(p.defaultTTL, rcodezero.MinTTL)
	return p
}

// GetDomainFilter returns the configured domain filter.
func (p *Provider) GetDomainFilter() endpoint.DomainFilterInterface {
	return p.domainFilter
}

// Records returns the records of all managed zones.
func (p *Provider) Records(ctx context.Context) ([]*endpoint.Endpoint, error) {
	zones, err := p.managedZones(ctx)
	if err != nil {
		return nil, err
	}
	var endpoints []*endpoint.Endpoint
	for _, zone := range zones {
		rrsets, err := p.api.ListRRSets(ctx, zone)
		if err != nil {
			return nil, wrap(fmt.Errorf("list records of zone %s: %w", zone, err))
		}
		for _, rrset := range rrsets {
			if ep := p.toEndpoint(zone, rrset); ep != nil {
				endpoints = append(endpoints, ep)
			}
		}
	}
	log.Debugf("found %d records in %d zones", len(endpoints), len(zones))
	return endpoints, nil
}

// toEndpoint converts an RRset of zone, returning nil for sets that are not managed.
func (p *Provider) toEndpoint(zone string, rrset rcodezero.RRSet) *endpoint.Endpoint {
	recordType := strings.ToUpper(rrset.Type)
	name := normalizeName(rrset.Name)
	if recordType == recordTypeSOA || !p.domainFilter.Match(name) {
		return nil
	}
	// The NS records of the zone itself belong to RcodeZero. Reporting them
	// would also keep external-dns from creating a CNAME (ALIAS) on the
	// apex, because it sees the name as taken by records it does not own.
	if recordType == endpoint.RecordTypeNS && name == zone {
		return nil
	}
	// An ALIAS stands in for a CNAME. external-dns gets one on the zone
	// apex, where a CNAME is not allowed, by asking for a CNAME there. Below
	// the apex it never creates one, but others can. Those are reported as
	// CNAME as well: external-dns does not know the type ALIAS, and a record
	// set it does not see is a free name to it, next to which it would put
	// its own records.
	if recordType == recordTypeALIAS {
		recordType = endpoint.RecordTypeCNAME
	}
	// Disabled records are reported as well: a record set that is hidden
	// from external-dns could be overwritten although it is not owned.
	var targets, disabled []string
	for _, r := range rrset.Records {
		t := canonicalTarget(recordType, r.Content)
		if slices.Contains(targets, t) {
			continue
		}
		targets = append(targets, t)
		if r.Disabled {
			disabled = append(disabled, t)
		}
	}
	if len(targets) == 0 {
		return nil
	}
	ep := endpoint.NewEndpointWithTTL(name, recordType, endpoint.TTL(rrset.TTL), targets...)
	if ep != nil && len(disabled) > 0 {
		sort.Strings(disabled)
		ep.WithProviderSpecific(PropertyDisabled, strings.Join(disabled, ","))
	}
	return ep
}

// AdjustEndpoints rewrites the desired endpoints into the form Records()
// reports them in, so that external-dns only plans real changes.
func (p *Provider) AdjustEndpoints(endpoints []*endpoint.Endpoint) ([]*endpoint.Endpoint, error) {
	for _, ep := range endpoints {
		ep.DNSName = normalizeName(ep.DNSName)

		targets := make(endpoint.Targets, 0, len(ep.Targets))
		for _, t := range ep.Targets {
			if t = canonicalTarget(ep.RecordType, t); !slices.Contains(targets, t) {
				targets = append(targets, t)
			}
		}
		ep.Targets = targets

		if ep.RecordTTL.IsConfigured() && int64(ep.RecordTTL) < rcodezero.MinTTL {
			ep.RecordTTL = endpoint.TTL(rcodezero.MinTTL)
		}

		// RcodeZero has no provider specific properties. The "alias"
		// annotation has no effect either: a CNAME becomes an ALIAS exactly
		// when it is on the zone apex.
		ep.ProviderSpecific = nil
	}
	return endpoints, nil
}

type rrsetKey struct {
	name       string // fully qualified, with trailing dot
	recordType string
}

type zoneChanges struct {
	deletes map[rrsetKey]struct{}
	updates map[rrsetKey]*rcodezero.RRSetChange
}

// ApplyChanges applies the planned changes.
func (p *Provider) ApplyChanges(ctx context.Context, changes *plan.Changes) error {
	if changes == nil || !changes.HasChanges() {
		return nil
	}
	zones, err := p.managedZones(ctx)
	if err != nil {
		return err
	}

	perZone := map[string]*zoneChanges{}
	forZone := func(ep *endpoint.Endpoint) (*zoneChanges, rrsetKey, bool) {
		name := normalizeName(ep.DNSName)
		zone, ok := findZone(zones, name)
		if !ok || !p.domainFilter.Match(name) {
			log.Warnf("skipping %s %s: no managed zone for this name", ep.RecordType, ep.DNSName)
			return nil, rrsetKey{}, false
		}
		recordType := strings.ToUpper(ep.RecordType)
		// The SOA and NS records of the zone itself belong to RcodeZero.
		// Changing them would break the delegation of the zone; the API
		// also rejects some of these changes and with them the whole batch.
		if recordType == recordTypeSOA || (recordType == endpoint.RecordTypeNS && name == zone) {
			log.Warnf("skipping %s %s: the SOA and NS records of a zone are maintained by RcodeZero", ep.RecordType, ep.DNSName)
			return nil, rrsetKey{}, false
		}
		zc := perZone[zone]
		if zc == nil {
			zc = &zoneChanges{deletes: map[rrsetKey]struct{}{}, updates: map[rrsetKey]*rcodezero.RRSetChange{}}
			perZone[zone] = zc
		}
		if recordType == endpoint.RecordTypeCNAME && name == zone {
			recordType = recordTypeALIAS
		}
		return zc, rrsetKey{name: name + ".", recordType: recordType}, true
	}

	// An update replaces the RRset of its name and type, so only real
	// deletions remove RRsets.
	for _, ep := range changes.Delete {
		if zc, key, ok := forZone(ep); ok {
			zc.deletes[key] = struct{}{}
		}
	}
	// Creations are sent as "add", which the API rejects if the record set
	// exists. Someone may have created it after external-dns read the
	// records; "update" would overwrite it. The rejection fails the request,
	// and the next run of external-dns sees the record set and leaves it be.
	for _, set := range []struct {
		endpoints  []*endpoint.Endpoint
		changeType string
	}{
		{changes.Create, rcodezero.ChangeTypeAdd},
		{changes.UpdateNew, rcodezero.ChangeTypeUpdate},
	} {
		for _, ep := range set.endpoints {
			zc, key, ok := forZone(ep)
			if !ok {
				continue
			}
			if len(ep.Targets) == 0 {
				log.Warnf("skipping %s %s: no targets", ep.RecordType, ep.DNSName)
				continue
			}
			delete(zc.deletes, key)
			change := zc.updates[key]
			if change == nil {
				change = &rcodezero.RRSetChange{Name: key.name, Type: key.recordType, ChangeType: set.changeType}
				zc.updates[key] = change
			}
			change.TTL = p.ttl(ep)
			for _, t := range ep.Targets {
				content := apiContent(key.recordType, t)
				if !slices.ContainsFunc(change.Records, func(r rcodezero.Record) bool { return r.Content == content }) {
					change.Records = append(change.Records, rcodezero.Record{Content: content})
				}
			}
		}
	}

	var errs []error
	for _, zone := range sortedKeys(perZone) {
		if err := p.applyZone(ctx, zone, perZone[zone]); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (p *Provider) applyZone(ctx context.Context, zone string, zc *zoneChanges) error {
	// The API rejects the whole request if an RRset to delete does not exist,
	// so only RRsets that are really there are deleted.
	existing := map[rrsetKey]struct{}{}
	if len(zc.deletes) > 0 {
		rrsets, err := p.api.ListRRSets(ctx, zone)
		if err != nil {
			return wrap(fmt.Errorf("list records of zone %s: %w", zone, err))
		}
		for _, rrset := range rrsets {
			existing[rrsetKey{name: fqdn(rrset.Name), recordType: strings.ToUpper(rrset.Type)}] = struct{}{}
		}
	}

	// Deletions go first: the API checks the changes in order, and a CNAME
	// can only be added once the other records of its name are gone.
	//
	// The client sends more than rcodezero.MaxRRSetsPerPatch changes as
	// several requests, of which a later one can fail. The order makes sure
	// that this never leaves an ownership record (TXT) of external-dns
	// without its record: whoever creates that record by hand later would
	// lose it to external-dns. So ownership records are deleted before and
	// created before the records they stand for. What can be left over is a
	// record without ownership record, which external-dns does not touch.
	isTXT := func(key rrsetKey) bool { return key.recordType == endpoint.RecordTypeTXT }
	var batch []rcodezero.RRSetChange
	deletes, updates := sortedKeys(zc.deletes), sortedKeys(zc.updates)
	for _, txt := range []bool{true, false} {
		for _, key := range deletes {
			if _, ok := existing[key]; ok && isTXT(key) == txt {
				batch = append(batch, rcodezero.RRSetChange{Name: key.name, Type: key.recordType, ChangeType: rcodezero.ChangeTypeDelete})
			}
		}
	}
	for _, changeType := range []string{rcodezero.ChangeTypeAdd, rcodezero.ChangeTypeUpdate} {
		for _, txt := range []bool{true, false} {
			for _, key := range updates {
				if c := zc.updates[key]; c.ChangeType == changeType && isTXT(key) == txt {
					batch = append(batch, *c)
				}
			}
		}
	}
	if len(batch) == 0 {
		return nil
	}

	for _, c := range batch {
		log.WithFields(log.Fields{
			"zone": zone, "name": c.Name, "type": c.Type, "ttl": c.TTL, "change": c.ChangeType,
			"records": len(c.Records), "dryRun": p.dryRun,
		}).Info("applying change")
	}
	if p.dryRun {
		return nil
	}
	if err := p.api.PatchRRSets(ctx, zone, batch); err != nil {
		return wrap(fmt.Errorf("update zone %s: %w", zone, err))
	}
	return nil
}

func (p *Provider) ttl(ep *endpoint.Endpoint) int64 {
	if !ep.RecordTTL.IsConfigured() {
		return p.defaultTTL
	}
	return max(int64(ep.RecordTTL), rcodezero.MinTTL)
}

// managedZones returns the zones the provider may write to, longest name first.
func (p *Provider) managedZones(ctx context.Context) ([]string, error) {
	all, err := p.api.ListZones(ctx)
	if err != nil {
		return nil, wrap(fmt.Errorf("list zones: %w", err))
	}
	zones := []string{}
	for _, z := range all {
		name := normalizeName(z.Domain)
		switch {
		case !strings.EqualFold(z.Type, rcodezero.ZoneTypeMaster):
			log.Debugf("ignoring zone %s: type %s is not writable", name, z.Type)
		case !p.domainFilter.Match(name) && !p.domainFilter.MatchParent(name):
			log.Debugf("ignoring zone %s: excluded by the domain filter", name)
		default:
			zones = append(zones, name)
		}
	}
	sort.Slice(zones, func(i, j int) bool {
		if len(zones[i]) != len(zones[j]) {
			return len(zones[i]) > len(zones[j])
		}
		return zones[i] < zones[j]
	})
	return zones, nil
}

// findZone returns the longest zone that contains name. zones must be sorted
// longest first.
func findZone(zones []string, name string) (string, bool) {
	for _, zone := range zones {
		if name == zone || strings.HasSuffix(name, "."+zone) {
			return zone, true
		}
	}
	return "", false
}

// wrap marks errors that can go away on their own as soft, so that
// external-dns retries instead of exiting.
func wrap(err error) error {
	if rcodezero.IsTemporary(err) {
		return extprovider.NewSoftError(err)
	}
	return err
}

func sortedKeys[K rrsetKey | string, V any](m map[K]V) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return fmt.Sprint(keys[i]) < fmt.Sprint(keys[j]) })
	return keys
}
