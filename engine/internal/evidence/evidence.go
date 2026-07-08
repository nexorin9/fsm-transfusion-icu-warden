// Package evidence builds the flying-inspection evidence pack: a
// self-contained, cryptographically chained ZIP that auditors can drop
// into a review meeting and replay end-to-end.
//
// Why a dedicated package rather than bolting this onto internal/fsm:
//
//   - The evidence pack is the *contract* between the engine and the
//     clinical / audit world. Keeping it separate lets the FSM evolve
//     without breaking the JSON-LD schema (which auditors pin to).
//   - We need to expose a small, stable surface (New(), ExportZip(),
//     VerifyZip()) that the CLI and the future REST handler can both
//     import without pulling in the FSM driver graph.
//   - The SM3 hash chain and the JSON-LD serialisation are themselves
//     non-trivial enough that mixing them with FSM transitions would
//     dilute the test surface.
//
// The package follows the standard layout: each artefact is its own
// file (jsonld.go, sm3chain.go, pdf.go, zip.go) and the test in
// evidence_test.go exercises them together. evidence.go owns the
// top-level Evidence struct that ties them.
package evidence

import (
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
	"github.com/fsm-warden/engine/internal/violation"
)

// SchemaVersion is the version of the evidence-pack schema this build
// emits. Bump on backwards-incompatible changes (e.g. switching from
// SM3 to SM2, removing a JSON-LD field). The value is embedded in
// every export so a verifier can dispatch on the right decoder.
const SchemaVersion = "1.0.0"

// Evidence is the in-memory representation of the audit bundle before
// it is serialised into the four-file ZIP. It is intentionally a flat
// value type — no interfaces, no private fields — because the JSON
// encoding of this struct *is* the on-disk format and we want every
// caller to see exactly what gets written.
//
// Field naming follows schema.org conventions where they apply
// (MedicalEvent, Patient, AuditTrail) so the JSON-LD output validates
// against the public schema.org vocabulary. Where schema.org has no
// equivalent (FSM attribution chain, SM3 hash), we use a localised
// property name with the `fsm:` prefix (see jsonld.go for the @context).
type Evidence struct {
	// SchemaVersion is the evidence-pack schema this Evidence conforms
	// to. Embedded as `"@schema_version"` in JSON-LD; as a top-level
	// `schema_version` key in the binary ZIP manifest.
	SchemaVersion string `json:"schema_version"`

	// Generator is the engine build identifier. Helps an auditor
	// reproduce the exact binary if a violation is disputed.
	Generator string `json:"generator"`

	// CreatedAt is the wall-clock time at which the pack was assembled.
	// Independent of any event timestamp — a nurse could export months
	// after the events themselves.
	CreatedAt time.Time `json:"created_at"`

	// RuleVersion is the rules file's version field at export time.
	// RuleVersionOld (optional) is the previous version when the pack
	// spans a rule reload (see WORM journal in internal/rules).
	//
	// RuleVersionNew (optional) is the post-reload version when
	// RuleVersionOld is set, so a flying-inspection reader can
	// see at a glance "the audit window straddles this rule
	// bump — verify it was authorised". The triplet
	// (RuleVersion, RuleVersionOld, RuleVersionNew) is exported
	// as the JSON-LD "fsm:ruleVersion" / "fsm:ruleVersionOld"
	// / "fsm:ruleVersionNew" properties. See jsonld.go for the
	// @context binding.
	RuleVersion    string `json:"rule_version"`
	RuleVersionOld string `json:"rule_version_old,omitempty"`
	RuleVersionNew string `json:"rule_version_new,omitempty"`

	// ProvinceID is the rules file's province_id (e.g. "DEFAULT",
	// "GD"). Same audit-provenance rationale as RuleVersion.
	ProvinceID string `json:"province_id"`

	// OperatorPH is the placeholder token of the operator who triggered
	// the export (e.g. "OP-ADMIN-007"). Empty in CLI smoke tests.
	OperatorPH string `json:"operator_id_placeholder,omitempty"`

	// DevicePH is the placeholder token of the workstation / device the
	// export ran on. Useful for "who exported what from where" traces.
	DevicePH string `json:"device_id_placeholder,omitempty"`

	// Events is the canonical event list as the FSM saw it. Length is
	// the audit's primary scale metric — paired with Violations.Count
	// to compute the violations-per-1000-events ratio nurses quote.
	Events []ingest.Event `json:"events"`

	// Violations is the attributed irregularity list. We keep the
	// full Violation struct (not just Kind) so the PDF and the JSON-LD
	// both render the same attribution chain.
	Violations []violation.Violation `json:"violations"`

	// ChainHash is the SM3 hash of the last event in the chain. The
	// chain itself lives in the dedicated sm3_chain.txt artefact
	// (one hash per line, prev_hash || event → SM3 → next_hash); this
	// field is the cache so a verifier doesn't need to walk the whole
	// chain to detect tampering.
	//
	// Empty when the pack was generated without chain computation
	// (e.g. synthetic smoke tests). ExportZip() always populates it.
	ChainHash string `json:"chain_hash"`

	// ChainEntries is the per-event chain payload (event index → hex
	// hash). Stored alongside ChainHash so the JSON-LD file is
	// self-sufficient and doesn't require sm3_chain.txt for verification.
	ChainEntries []ChainEntry `json:"chain_entries,omitempty"`
}

// ChainEntry is one link in the SM3 hash chain. It is its own struct
// (rather than a map) so the JSON shape is fixed and the schema.org
// validator can pin against it.
//
// `EventIndex` is 1-based and matches Evidence.Events[i-1].EventIndex.
// `PrevHash` is the chain hash from the previous entry (or 64 hex
// zeros for the genesis block). `Hash` is SM3(PrevHash || CanonicalInput).
// `CanonicalInput` is the exact bytes that were hashed (so the
// verifier can re-hash verbatim without any lossy JSON round-trip
// through ingest.Event — important because ingest.Event has a custom
// UnmarshalJSON that lifts flat vendor fields into nested structs,
// which changes the marshaled JSON shape).
type ChainEntry struct {
	EventIndex     int    `json:"event_index"`
	PrevHash       string `json:"prev_hash"`
	Hash           string `json:"hash"`
	CanonicalInput string `json:"canonical_input,omitempty"`
}

// Stats is a small convenience struct returned by BuildStats() — used
// by the verify CLI subcommand to print "this pack has N events, M
// violations, K chain entries" without re-walking the slices.
type Stats struct {
	EventCount     int `json:"event_count"`
	ViolationCount int `json:"violation_count"`
	ChainEntries   int `json:"chain_entries"`
	SeverityByKind map[violation.Kind]int `json:"severity_by_kind,omitempty"`
}

// BuildStats walks the Evidence and returns aggregate counts. Pure
// function, no I/O — safe to call on a freshly-decoded pack or before
// the chain has been computed.
func (e *Evidence) BuildStats() Stats {
	st := Stats{
		EventCount:     len(e.Events),
		ViolationCount: len(e.Violations),
		ChainEntries:   len(e.ChainEntries),
		SeverityByKind: make(map[violation.Kind]int, len(violation.AllKinds)),
	}
	for _, v := range e.Violations {
		st.SeverityByKind[v.Kind]++
	}
	return st
}