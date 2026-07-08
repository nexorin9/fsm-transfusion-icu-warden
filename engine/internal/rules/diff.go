// Package rules — diff.go: violation-set diff between two rule
// editions for the SAME event stream.
//
// Why this matters clinically: when a province upgrades its
// transfusion protocol (e.g. 广东 adds a stricter 双人核对 requirement),
// the IT / 质控科 want to see "which violations did the new rules
// surface that the old rules did not?" before they roll the upgrade
// hospital-wide. Doing that as a fresh replay is wasteful and
// error-prone; doing it as a true set-difference over already-
// computed violations is cheap and reproducible.
//
// The diff is symmetric: for two violation lists (old, new) we
// partition into three buckets:
//
//   - OnlyNew    — violations that appear ONLY in the new rule set
//     (these are the "newly-caught" events; the upgrade's value)
//   - OnlyOld    — violations that appear ONLY in the old rule set
//     (events the upgrade stops flagging; usually severity drops,
//     occasionally false positives that get removed)
//   - Both       — violations present in both rule sets
//     (stable detections; sanity check that the upgrade did not
//     silently break previously-caught events)
//
// Equality of two violations is defined by their canonical key:
//
//	domain | patient_placeholder | event_index | event_type | kind
//
// That intentionally ignores severity (the upgrade may bump it),
// attribution text (templates may differ), and the literal
// timestamp (the event hasn't moved in time). Including those
// would inflate OnlyNew / OnlyOld with cosmetic differences.

package rules

import (
	"encoding/json"
	"sort"

	"github.com/fsm-warden/engine/internal/violation"
)

// DiffReport is the JSON-friendly result of a violation-set diff.
// Stable shape — the evidence exporter and the React Flow SPA
// both consume it.
type DiffReport struct {
	FromVersion string                `json:"from_version"`
	ToVersion   string                `json:"to_version"`
	FromProvince string               `json:"from_province,omitempty"`
	ToProvince   string               `json:"to_province,omitempty"`
	OnlyNew     []violation.Violation `json:"only_new"`
	OnlyOld     []violation.Violation `json:"only_old"`
	Both        []violation.Violation `json:"both"`
	// Counts are pre-computed so the UI does not need to len() every
	// render. Keys are "only_new", "only_old", "both".
	Counts     map[string]int `json:"counts"`
	KindDelta  map[string]int `json:"kind_delta,omitempty"`
}

// DiffViolations returns the symmetric diff between two violation
// lists. fromLabel / toLabel are used to populate the
// FromVersion / ToVersion fields (typically the rule files'
// `version` strings, but the API does not require that — pass any
// human-readable label).
func DiffViolations(fromLabel, toLabel string, oldList, newList []violation.Violation) DiffReport {
	oldKey := map[string]violation.Violation{}
	newKey := map[string]violation.Violation{}
	for _, v := range oldList {
		oldKey[violationKey(v)] = v
	}
	for _, v := range newList {
		newKey[violationKey(v)] = v
	}

	onlyNew := []violation.Violation{}
	onlyOld := []violation.Violation{}
	both := []violation.Violation{}

	// Walk newList: anything missing from oldKey is OnlyNew;
	// anything present in both goes to Both. We track which
	// oldList entries we've already matched so we don't add
	// duplicates to OnlyOld.
	matchedOld := make(map[string]bool, len(newList))
	for _, v := range newList {
		k := violationKey(v)
		if _, ok := oldKey[k]; ok {
			both = append(both, v)
			matchedOld[k] = true
		} else {
			onlyNew = append(onlyNew, v)
		}
	}
	// Walk oldList: anything missing from newKey is OnlyOld.
	for _, v := range oldList {
		k := violationKey(v)
		if !matchedOld[k] {
			onlyOld = append(onlyOld, v)
		}
	}

	// Stable ordering so the diff output is byte-comparable across
	// runs (important for the WORM journal — task #34 reads these).
	sort.Slice(onlyNew, func(i, j int) bool { return violationKey(onlyNew[i]) < violationKey(onlyNew[j]) })
	sort.Slice(onlyOld, func(i, j int) bool { return violationKey(onlyOld[i]) < violationKey(onlyOld[j]) })
	sort.Slice(both, func(i, j int) bool { return violationKey(both[i]) < violationKey(both[j]) })

	// KindDelta = (new count per kind) - (old count per kind).
	// Positive number = upgrade catches more of that kind.
	// Negative = upgrade is more permissive about that kind.
	kindDelta := map[string]int{}
	for _, v := range newList {
		kindDelta[string(v.Kind)]++
	}
	for _, v := range oldList {
		kindDelta[string(v.Kind)]--
	}

	return DiffReport{
		FromVersion: fromLabel,
		ToVersion:   toLabel,
		OnlyNew:     onlyNew,
		OnlyOld:     onlyOld,
		Both:        both,
		Counts: map[string]int{
			"only_new": len(onlyNew),
			"only_old": len(onlyOld),
			"both":     len(both),
		},
		KindDelta: kindDelta,
	}
}

// DiffRuleEditions is the convenience wrapper for the common case
// "I have two Loader handles and want to know what changed between
// them". It returns just the DiffReport (the metadata about
// province / version comes from the loaders' current rule files).
func DiffRuleEditions(old, new *Loader) DiffReport {
	if old == nil || new == nil {
		return DiffReport{}
	}
	oldCur, _ := old.Current()
	newCur, _ := new.Current()
	if oldCur == nil || newCur == nil {
		return DiffReport{}
	}
	oldLabel := oldCur.Version + "@" + oldCur.ProvinceID
	newLabel := newCur.Version + "@" + newCur.ProvinceID
	// Diff on synthetic empty violations — callers should use
	// DiffViolations directly with real event-derived lists.
	return DiffViolations(oldLabel, newLabel, nil, nil)
}

// violationKey is the canonical equality key for diff purposes.
// Encoded as a single string for fast map lookup; tests verify
// the format is stable.
//
// We include ExpectedState in the key because Finalize-time
// "missing" violations emit one record per unvisited state —
// those share the same synthetic "<<missing>>" event_type and
// EventIndex but differ on ExpectedState. Without this segment
// two distinct missing violations would collide and the diff
// would falsely report "no new violations" when a stricter
// rule set legitimately adds a new missing-violation record.
func violationKey(v violation.Violation) string {
	return v.Domain + "|" + v.PatientPH + "|" +
		itoa(v.EventIndex) + "|" + v.EventType + "|" +
		string(v.Kind) + "|" + v.ExpectedState
}

// itoa avoids importing strconv just for the diff key.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// MarshalDiffReport is a small JSON helper for CLI / e2e scripts
// that want a deterministic indent (default json.MarshalIndent
// output) without repeating the call.
func MarshalDiffReport(d DiffReport) ([]byte, error) {
	return json.MarshalIndent(d, "", "  ")
}