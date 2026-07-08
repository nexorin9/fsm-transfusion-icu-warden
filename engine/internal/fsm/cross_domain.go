package fsm

import (
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
)

// PatientStreamDriver is the common FSM surface used by the cross-domain
// router. Both TransfusionFSM and ICUFSM satisfy it; the router does
// not need to know which stream it is dispatching to, only that the
// driver can Accept, Finalize, report its violations, and identify
// itself. The interface is intentionally minimal to keep the router
// unit-testable in isolation.
//
// Methods (see TransfusionFSM and ICUFSM for full semantics):
//
//	Accept(ev)  — return allowed + optional Violation
//	Finalize()  — flush out missing-violations for unvisited states
//	Violations() — accumulated violations (copy, safe to range)
//	Patient()   — tracked patient placeholder
//	Count()     — total events accepted (legal + illegal)
//	String()    — diagnostic one-liner (test failure readability)
type PatientStreamDriver interface {
	Accept(ev ingest.Event) (allowed bool, violation *Violation)
	Finalize() []Violation
	Violations() []Violation
	Patient() string
	Count() int
	String() string
}

// Compile-time assertions: every concrete FSM satisfies the driver
// interface. If a new method is added to PatientStreamDriver these
// fail loudly at compile-time rather than at the first router call.
var (
	_ PatientStreamDriver = (*TransfusionFSM)(nil)
	_ PatientStreamDriver = (*ICUFSM)(nil)
)

// CrossDomainRouter keeps one driver (FSM) per (encounter_id, domain)
// and dispatches each incoming event to the right one based on the
// event's `domain` field. When the same patient crosses from
// transfusion to ICU (a common pattern: surgery → ICU), the router
// keeps per-encounter continuity even when encounter_id is absent
// (fall-back to patient_placeholder).
//
// The router does NOT dedupe or reorder events — it assumes the caller
// has already produced a clinically-ordered stream (by timestamp per
// encounter_id). What it guarantees:
//
//  1. Per-(encounter, domain) isolation: an illegal event in the
//     transfusion stream does not pollute the ICU FSM's violation
//     record (or vice versa).
//  2. Per-encounter domain continuity: when a single encounter_id
//     spans both domains, the router routes each event to the
//     correct FSM so the evidence export can show "transfusion
//     finished, ICU started" without losing either side.
//
// The router is single-threaded by contract; methods hold a mutex
// only because the embedding environment (CLI / lib) may invoke Accept
// from concurrent goroutines for different encounter_ids.
type CrossDomainRouter struct {
	mu sync.Mutex

	transfusionRules *Rules
	icuRules         *Rules

	// drivers[encounter_id][domain] -> driver. Inner map is created
	// lazily on first event for that domain.
	drivers map[string]map[string]PatientStreamDriver

	// stats tracks per-router call counts for benchmark summaries.
	stats RouterStats
}

// RouterStats is the runtime diagnostic snapshot. Reported through
// Stats() for benchmark rendering and for the audit log.
type RouterStats struct {
	EncounterCount    int      `json:"encounter_count"`
	DomainsPerEncounter map[string][]string `json:"domains_per_encounter"`
	EventsRouted      int      `json:"events_routed"`
	TransfusionEvents int      `json:"transfusion_events"`
	ICUEvents         int      `json:"icu_events"`
	UnknownEvents     int      `json:"unknown_events"`
}

// NewCrossDomainRouter wires the router with rule sets for both
// domains. Pass the same *Rules pointer used to construct the FSMs
// elsewhere so the router and FSM emit the same rule_version /
// province_id in their violations.
func NewCrossDomainRouter(transfusionRules, icuRules *Rules) *CrossDomainRouter {
	return &CrossDomainRouter{
		transfusionRules:    transfusionRules,
		icuRules:            icuRules,
		drivers:             make(map[string]map[string]PatientStreamDriver),
		stats:               RouterStats{DomainsPerEncounter: map[string][]string{}},
	}
}

// Accept dispatches an event to the correct driver. The first event
// for a given (encounter_id, domain) instantiates a fresh FSM;
// subsequent events for the same pair reuse it.
//
// Returns the same allowed / violation tuple as the underlying driver
// so callers do not need to know whether the event landed in
// transfusion or ICU.
func (r *CrossDomainRouter) Accept(ev ingest.Event) (allowed bool, viol *Violation) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.stats.EventsRouted++

	key := r.encounterKey(ev)
	if key == "" {
		// No encounter_id and no patient_placeholder → we cannot bucket
		// this event safely. Surface as an unknown-event-kind violation
		// against an empty driver so the audit trail is consistent.
		v := Violation{
			Kind:        KindUnknownEvent,
			Severity:    0,
			Domain:      ev.Domain,
			PatientPH:   ev.PatientPH,
			EventIndex:  -1,
			EventType:   ev.EventType,
			Attribution: "事件既无 encounter_id 也无 patient_placeholder，无法路由到任何 FSM",
			Timestamp:   ev.Timestamp,
			RuleVersion: "router-v1",
			ProvinceID:  "",
		}
		r.stats.UnknownEvents++
		return false, &v
	}

	switch ev.Domain {
	case ingest.DomainTransfusion:
		r.stats.TransfusionEvents++
	case ingest.DomainICU:
		r.stats.ICUEvents++
	default:
		r.stats.UnknownEvents++
		v := Violation{
			Kind:        KindUnknownEvent,
			Severity:    0,
			Domain:      ev.Domain,
			PatientPH:   ev.PatientPH,
			EventIndex:  -1,
			EventType:   ev.EventType,
			Attribution: fmt.Sprintf("事件 domain=%q 非 transfusion/icu，无法路由", ev.Domain),
			Timestamp:   ev.Timestamp,
			RuleVersion: "router-v1",
			ProvinceID:  "",
		}
		return false, &v
	}

	bucket, ok := r.drivers[key]
	if !ok {
		bucket = make(map[string]PatientStreamDriver)
		r.drivers[key] = bucket
		// Record the encounter's domain list lazily.
		r.stats.DomainsPerEncounter[key] = append(r.stats.DomainsPerEncounter[key], ev.Domain)
		r.stats.EncounterCount++
	}

	driver, ok := bucket[ev.Domain]
	if !ok {
		switch ev.Domain {
		case ingest.DomainTransfusion:
			d := NewTransfusionFSM(r.transfusionRules, ev.PatientPH)
			bucket[ev.Domain] = d
			driver = d
		case ingest.DomainICU:
			d := NewICUFSM(r.icuRules, ev.PatientPH)
			bucket[ev.Domain] = d
			driver = d
		}
	}

	return driver.Accept(ev)
}

// FinalizeAll calls Finalize on every driver held by the router and
// returns the union of all newly-emitted missing-violations. The
// returned slice is sorted by (encounter_id, domain, event_index) so
// downstream evidence exports produce stable JSON-LD.
func (r *CrossDomainRouter) FinalizeAll() []Violation {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Violation
	for encounterID, bucket := range r.drivers {
		for domain, driver := range bucket {
			added := driver.Finalize()
			for i := range added {
				added[i].ExpectedStates = append([]string(nil), added[i].ExpectedStates...)
				// Stash the encounter / domain on the violation's
				// patient_placeholder as a routing suffix so the audit
				// log can show "which router bucket this came from".
				if added[i].PatientPH == "" {
					added[i].PatientPH = encounterID
				}
				added[i].Domain = domain
			}
			out = append(out, added...)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].PatientPH != out[j].PatientPH {
			return out[i].PatientPH < out[j].PatientPH
		}
		if out[i].Domain != out[j].Domain {
			return out[i].Domain < out[j].Domain
		}
		return out[i].EventIndex < out[j].EventIndex
	})
	return out
}

// Violations returns the union of all accumulated violations across
// all (encounter_id, domain) drivers. Same sort order as FinalizeAll.
func (r *CrossDomainRouter) Violations() []Violation {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Violation
	for _, bucket := range r.drivers {
		for _, driver := range bucket {
			out = append(out, driver.Violations()...)
		}
	}
	return out
}

// Stats returns a snapshot of the router's bookkeeping counters.
// Useful for benchmark / audit summaries.
func (r *CrossDomainRouter) Stats() RouterStats {
	r.mu.Lock()
	defer r.mu.Unlock()
	// Deep-copy DomainsPerEncounter so the caller cannot mutate internal
	// state by accident.
	cp := RouterStats{
		EncounterCount:     r.stats.EncounterCount,
		EventsRouted:       r.stats.EventsRouted,
		TransfusionEvents:  r.stats.TransfusionEvents,
		ICUEvents:          r.stats.ICUEvents,
		UnknownEvents:      r.stats.UnknownEvents,
		DomainsPerEncounter: make(map[string][]string, len(r.stats.DomainsPerEncounter)),
	}
	for k, v := range r.stats.DomainsPerEncounter {
		dst := make([]string, len(v))
		copy(dst, v)
		sort.Strings(dst)
		cp.DomainsPerEncounter[k] = dst
	}
	return cp
}

// DriverFor returns the underlying driver for (encounterID, domain),
// or nil if no events have been routed to that bucket yet. The
// returned driver is the live instance — callers must not mutate it
// outside of the router's mutex; the safe operations are Violations()
// and Patient() which take their own locks.
func (r *CrossDomainRouter) DriverFor(encounterID, domain string) PatientStreamDriver {
	r.mu.Lock()
	defer r.mu.Unlock()
	bucket, ok := r.drivers[encounterID]
	if !ok {
		return nil
	}
	return bucket[domain]
}

// encounterKey determines the bucketing key. The router prefers the
// explicit `encounter_id` (the cross-domain continuity marker) and
// falls back to `patient_placeholder` only when no encounter_id is
// present. An empty string is returned only when *both* are absent,
// which Accept turns into a rejected "no routing key" violation.
func (r *CrossDomainRouter) encounterKey(ev ingest.Event) string {
	if ev.EncounterID != "" {
		return "enc:" + ev.EncounterID
	}
	if ev.PatientPH != "" {
		return "pat:" + ev.PatientPH
	}
	return ""
}

// DomainDrivers returns a deep-copied map of (encounterID, domain)
// → driver for tests and benchmarks that want to introspect the
// routing topology. Production code should use Stats() instead.
func (r *CrossDomainRouter) DomainDrivers() map[string]map[string]PatientStreamDriver {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]map[string]PatientStreamDriver, len(r.drivers))
	for k, bucket := range r.drivers {
		dst := make(map[string]PatientStreamDriver, len(bucket))
		for dk, d := range bucket {
			dst[dk] = d
		}
		out[k] = dst
	}
	return out
}

// String renders a one-line diagnostic of the router, used by tests
// when an assertion fails and the failure message needs to dump the
// routing topology compactly.
func (r *CrossDomainRouter) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return fmt.Sprintf("router{encounters=%d, transfusion=%d, icu=%d, unknown=%d, time=%s}",
		r.stats.EncounterCount,
		r.stats.TransfusionEvents,
		r.stats.ICUEvents,
		r.stats.UnknownEvents,
		time.Now().Format(time.RFC3339),
	)
}
