// Package fsm — boundary case coverage (task #23).
//
// The clinical event stream is not always well-formed; in production it
// can be:
//
//	1. unknown_event      — event_type not declared in rules.Events
//	                       (e.g. a new vendor field slipped into the
//	                        JSONL before the rule file was updated).
//	2. empty_stream       — a patient with zero events ever seen
//	                        (FSM created from a record that was
//	                        rolled back before any event landed).
//	3. future_timestamp   — the event's timestamp is later than "now"
//	                        (clock skew on the source device, or a
//	                        manually-entered record with a typo'd year).
//	4. duplicate_event    — the same (event_type, patient) appears
//	                        twice in a row (re-pushed batch, retry).
//	5. negative_drift     — the event's timestamp is earlier than the
//	                        previous event for the same patient
//	                        (clock rollback after a sync rebase).
//
// All five are not the same as the canonical timing / data violations
// (premature / out_of_order / missing / data_blank). They are *boundary
// cases* — the FSM still does not panic, the audit trail still records
// the event, and the *violation* count is unchanged. The 5 cases are
// surfaced via the BoundaryHandler's own log so the auditor can see
// "we saw N unknown_event boundary hits" without those hits polluting
// the severity-graded violation stream that feeds the React Flow
// timeline and the JSON-LD evidence pack.
//
// Why a dedicated file rather than inlining into transfusion.go /
// icu.go: the same five detectors must run on both domains. Keeping
// the detection logic in one place keeps the per-domain FSM files
// focused on transition rules and lets us test the boundary logic
// without spinning up a full FSM (boundary_test.go).
package fsm

import (
	"fmt"
	"sync"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
)

// BoundaryVerdict is the classification of a boundary case hit.
//
//	pass — no boundary case was detected. Caller proceeds normally.
//	warn — boundary case was detected. Severity 0. The record is
//	       written to the boundary log; the FSM does NOT add it to
//	       the violation slice. This is the spec-mandated behaviour
//	       (task #23 step 2): "severity=0 的 warn 不计入
//	       violation_count 而写入 boundary_log".
//	fail — reserved for future escalation. Currently no detector
//	       returns fail; the verdict is exposed so a future task
//	       (e.g. duplicate-as-missing) can promote a warn to fail
//	       without a breaking change to this signature.
type BoundaryVerdict string

const (
	BoundaryPass BoundaryVerdict = "pass"
	BoundaryWarn BoundaryVerdict = "warn"
	BoundaryFail BoundaryVerdict = "fail"
)

// BoundaryClass is the 5-category taxonomy of boundary cases. The
// strings are stable so they appear verbatim in boundary_log JSONL
// output and can be filtered in the evidence pack without code
// changes.
type BoundaryClass string

const (
	ClassUnknownEvent    BoundaryClass = "unknown_event"
	ClassEmptyStream     BoundaryClass = "empty_stream"
	ClassFutureTimestamp BoundaryClass = "future_timestamp"
	ClassDuplicateEvent  BoundaryClass = "duplicate_event"
	ClassNegativeDrift   BoundaryClass = "negative_drift"
)

// AllBoundaryClasses lists every class the engine can detect. The
// slice order matches the enum order above so callers iterating
// through the audit legend can use a single source of truth.
var AllBoundaryClasses = []BoundaryClass{
	ClassUnknownEvent,
	ClassEmptyStream,
	ClassFutureTimestamp,
	ClassDuplicateEvent,
	ClassNegativeDrift,
}

// BoundaryRecord is one boundary case hit. It is intentionally a
// separate type from violation.Violation so the boundary log can be
// rendered / filtered / JSON-LD-exported on its own without
// polluting the canonical violation stream.
//
// The struct uses both the `json` tags (for the boundary_log
// JSONL sink) and a stable Go field order (for in-memory aggregation
// in tests).
type BoundaryRecord struct {
	// Class is the boundary class this record belongs to.
	Class BoundaryClass `json:"class"`

	// Verdict is the classification result. Currently always
	// BoundaryWarn for hits; BoundaryPass is reserved for the
	// no-hit path (and is *not* logged).
	Verdict BoundaryVerdict `json:"verdict"`

	// Severity is the 0..3 scale. Always 0 for warn-class boundary
	// hits per spec; the field is kept on the struct so future
	// promotion to fail (severity 1+) is a one-line change.
	Severity int `json:"severity"`

	// Domain disambiguates which FSM produced this hit
	// ("transfusion" or "icu").
	Domain string `json:"domain"`

	// PatientPH is the event's patient placeholder. Empty when
	// the hit is class=empty_stream (no event ever existed).
	PatientPH string `json:"patient_placeholder"`

	// EventIndex is the FSM's monotonically-increasing event
	// counter. Zero for class=empty_stream.
	EventIndex int `json:"event_index"`

	// EventType is the offending event's type. Empty for
	// class=empty_stream.
	EventType string `json:"event_type"`

	// CurrentState is the FSM's state at the moment the event
	// arrived. Empty for class=empty_stream.
	CurrentState string `json:"current_state"`

	// Detail is a free-text human-readable explanation safe to
	// render in the React Flow hover tooltip and the evidence pack.
	Detail string `json:"detail"`

	// Timestamp is the event's timestamp. Zero for
	// class=empty_stream.
	Timestamp time.Time `json:"timestamp"`

	// GapSeconds records the measured inter-event gap for
	// negative_drift / future_timestamp hits. Zero otherwise.
	GapSeconds float64 `json:"gap_seconds,omitempty"`
}

// BoundaryContext is the input bundle Accept needs. The FSM
// assembles the struct once per event (cheap: 5 strings + a time +
// a bool) and passes it in. Centralising the input shape keeps
// Accept's signature stable when new boundary classes are added
// (they need new fields on BoundaryContext, not new Accept args).
type BoundaryContext struct {
	// Domain is the event's domain ("transfusion" / "icu").
	Domain string

	// CurrentState is the FSM's current state at Accept time.
	// Used in the record so the auditor can see "we hit this
	// boundary case from state X".
	CurrentState string

	// Event is the event being processed. Empty for
	// class=empty_stream (no event ever existed).
	Event ingest.Event

	// EventIndex is the FSM's monotonically-increasing event
	// counter at Accept time. Used for ordering in the
	// boundary log.
	EventIndex int

	// IsUnknown is true when the FSM has already determined
	// that the event_type is not in rules.Events. The handler
	// trusts this flag (it does not re-look-up the rules to keep
	// the dependency surface narrow).
	IsUnknown bool
}

// BoundaryHandler encapsulates the 5 boundary case detectors. One
// instance is held per FSM (transfusion / ICU). All state is guarded
// by an internal mutex so the handler is safe to share with the
// rendering pipeline if we ever decide to make the boundary log
// stream-live to the React Flow timeline.
//
// The handler is intentionally tiny (one sync.Mutex, a few fields)
// so the cost of running it on every Accept is dominated by the
// existing violation / drift checks, not by the boundary machinery.
type BoundaryHandler struct {
	mu sync.Mutex

	// log is the accumulated BoundaryRecord slice, append-only
	// during Accept. Reset clears it.
	log []BoundaryRecord

	// nowFn returns "now" for the future_timestamp check. A nil
	// nowFn falls back to time.Now so production code never
	// blocks on a missing field. Tests inject a fixed clock to
	// make the future_timestamp boundary deterministic.
	nowFn func() time.Time

	// seenAny is true after the first Accept call. Drives the
	// class=empty_stream detection at Finalize.
	seenAny bool

	// lastType / lastIndex / lastTime drive the
	// duplicate_event and negative_drift detectors. They are
	// updated on every Accept regardless of whether a boundary
	// case was detected (otherwise the second event in a stream
	// would never be checked against the first).
	lastType  string
	lastIndex int
	lastTime  time.Time
}

// NewBoundaryHandler returns a handler with the given clock. A nil
// nowFn is replaced with time.Now.
func NewBoundaryHandler(nowFn func() time.Time) *BoundaryHandler {
	if nowFn == nil {
		nowFn = time.Now
	}
	return &BoundaryHandler{nowFn: nowFn}
}

// Records returns a copy of the accumulated records. Used by tests
// and by the boundary_log writer (e2e + render).
func (b *BoundaryHandler) Records() []BoundaryRecord {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]BoundaryRecord, len(b.log))
	copy(out, b.log)
	return out
}

// HasAny returns true if at least one record has been logged. Used
// to skip writing an empty boundary log file.
func (b *BoundaryHandler) HasAny() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.log) > 0
}

// Reset clears the handler state for a new patient. The handler is
// not zero-value-reusable without Reset because the duplicate-event
// and negative-drift detectors depend on the last seen event.
func (b *BoundaryHandler) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.log = nil
	b.seenAny = false
	b.lastType = ""
	b.lastIndex = 0
	b.lastTime = time.Time{}
}

// CheckEmptyStream is called at Finalize to detect the
// class=empty_stream boundary. Returns a single BoundaryRecord
// when the stream had zero events; nil otherwise.
//
// Why Finalize and not Accept: at Finalize the FSM knows whether
// the stream ever produced a single event. Detecting this in
// Accept would require passing the seenAny flag in the context
// for every event just to fire once — cleaner to expose a
// dedicated method the FSM calls after the stream is done.
func (b *BoundaryHandler) CheckEmptyStream(domain, patient string) *BoundaryRecord {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.seenAny {
		return nil
	}
	rec := BoundaryRecord{
		Class:    ClassEmptyStream,
		Verdict:  BoundaryWarn,
		Severity: 0,
		Domain:   domain,
		PatientPH: patient,
		Detail:   "空流：未接受任何事件，无临床上下文可归属",
	}
	b.log = append(b.log, rec)
	return &rec
}

// Accept consults the 4 event-level boundary case detectors in
// priority order and returns the first hit (or nil if no boundary
// case was detected). Priority order is:
//
//	1. unknown_event      — FSM-supplied; cheapest
//	2. future_timestamp   — uses nowFn; pure local check
//	3. negative_drift     — uses lastTime; needs ≥1 prior event
//	4. duplicate_event    — uses lastType; needs ≥1 prior event
//
// We update the last-state (lastType / lastIndex / lastTime /
// seenAny) on every call, hit or miss, so the next call's
// detection is correct. The hit case is logged before the
// state update so the record's lastIndex references the *prior*
// event (not the current one).
//
// Returns nil if no boundary case was detected — the caller can
// safely call this on every Accept and short-circuit on nil.
func (b *BoundaryHandler) Accept(ctx BoundaryContext) *BoundaryRecord {
	b.mu.Lock()
	defer b.mu.Unlock()

	// 1. unknown_event — the FSM has already looked the event
	// up in rules.Events; we just record the hit. The record
	// includes the event_type so the audit can show "we saw
	// 'weird_event' which is not in rules.events".
	if ctx.IsUnknown {
		rec := b.recordHit(BoundaryRecord{
			Class:        ClassUnknownEvent,
			Verdict:      BoundaryWarn,
			Severity:     0,
			Domain:       ctx.Domain,
			PatientPH:    ctx.Event.PatientPH,
			EventIndex:   ctx.EventIndex,
			EventType:    ctx.Event.EventType,
			CurrentState: ctx.CurrentState,
			Detail: fmt.Sprintf(
				"event_type=%q 不在规则 events 表内（仅记录，不视作违规）",
				ctx.Event.EventType,
			),
			Timestamp: ctx.Event.Timestamp,
		}, ctx)
		return &rec
	}

	// 2. future_timestamp — event timestamp strictly after now.
	// A zero event timestamp is NOT a future-timestamp (it would
	// also be a data_blank hit; we let the validator handle that).
	if !ctx.Event.Timestamp.IsZero() && ctx.Event.Timestamp.After(b.nowFn()) {
		rec := b.recordHit(BoundaryRecord{
			Class:        ClassFutureTimestamp,
			Verdict:      BoundaryWarn,
			Severity:     0,
			Domain:       ctx.Domain,
			PatientPH:    ctx.Event.PatientPH,
			EventIndex:   ctx.EventIndex,
			EventType:    ctx.Event.EventType,
			CurrentState: ctx.CurrentState,
			Detail: fmt.Sprintf(
				"timestamp=%s 晚于当前时刻，时钟不可信（仅记录）",
				ctx.Event.Timestamp.Format(time.RFC3339),
			),
			Timestamp: ctx.Event.Timestamp,
		}, ctx)
		return &rec
	}

	// 3. negative_drift — event timestamp strictly before
	// lastTime. Requires ≥1 prior event with a non-zero
	// timestamp. We compute the gap (negative) so the auditor
	// can see the magnitude of the rollback.
	if b.seenAny && !b.lastTime.IsZero() && !ctx.Event.Timestamp.IsZero() {
		gap := ctx.Event.Timestamp.Sub(b.lastTime)
		if gap < 0 {
			rec := b.recordHit(BoundaryRecord{
				Class:        ClassNegativeDrift,
				Verdict:      BoundaryWarn,
				Severity:     0,
				Domain:       ctx.Domain,
				PatientPH:    ctx.Event.PatientPH,
				EventIndex:   ctx.EventIndex,
				EventType:    ctx.Event.EventType,
				CurrentState: ctx.CurrentState,
				Detail: fmt.Sprintf(
					"时钟回拨：%s → %s (gap=%s)（仅记录）",
					b.lastTime.Format(time.RFC3339),
					ctx.Event.Timestamp.Format(time.RFC3339),
					gap,
				),
				Timestamp:  ctx.Event.Timestamp,
				GapSeconds: gap.Seconds(),
			}, ctx)
			return &rec
		}
	}

	// 4. duplicate_event — same event_type as the previous
	// event. We use exact string match; the FSM's transition
	// table will already reject a self-loop if the rules
	// forbid it, so a duplicate that is also a legal
	// self-loop (e.g. ICU monitoring_loop → monitoring_loop)
	// is NOT a violation. The boundary log captures the
	// duplicate as an operational signal ("we re-saw the
	// same event") without upgrading it to a violation.
	if b.seenAny && ctx.Event.EventType != "" && ctx.Event.EventType == b.lastType {
		rec := b.recordHit(BoundaryRecord{
			Class:        ClassDuplicateEvent,
			Verdict:      BoundaryWarn,
			Severity:     0,
			Domain:       ctx.Domain,
			PatientPH:    ctx.Event.PatientPH,
			EventIndex:   ctx.EventIndex,
			EventType:    ctx.Event.EventType,
			CurrentState: ctx.CurrentState,
			Detail: fmt.Sprintf(
				"重复事件：上一条也是 event_type=%q（index=%d，仅记录）",
				ctx.Event.EventType, b.lastIndex,
			),
			Timestamp: ctx.Event.Timestamp,
		}, ctx)
		return &rec
	}

	// No hit — still update the state so the next call's
	// detectors (negative_drift, duplicate_event) have a
	// baseline. b.seenAny is set to true on the very first
	// non-hit Accept, which is what CheckEmptyStream
	// consults.
	b.seenAny = true
	b.lastType = ctx.Event.EventType
	b.lastIndex = ctx.EventIndex
	if !ctx.Event.Timestamp.IsZero() {
		b.lastTime = ctx.Event.Timestamp
	}
	return nil
}

// recordHit is the small helper that (a) appends the record to
// the log, (b) updates the last-state, and (c) returns the
// record by value. The caller's `&rec` from Accept stays valid
// because we return the value into a stack variable in the
// caller; only the slice element lives in the heap.
//
// Caller must hold b.mu.
func (b *BoundaryHandler) recordHit(rec BoundaryRecord, ctx BoundaryContext) BoundaryRecord {
	b.log = append(b.log, rec)
	b.seenAny = true
	b.lastType = ctx.Event.EventType
	b.lastIndex = ctx.EventIndex
	if !ctx.Event.Timestamp.IsZero() {
		b.lastTime = ctx.Event.Timestamp
	}
	return rec
}
