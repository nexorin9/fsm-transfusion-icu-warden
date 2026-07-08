package violation

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Severity_override contract (task #20):
//
// A rule file may carry a `severity_overrides` map alongside the legacy
// `severity` map; the engine consults `severity_overrides` first and
// falls back to `severity`, then to DefaultSeverity. Each entry is a
// kind → severity number (0..3). Values outside the 0..3 range are
// clamped at the engine layer so a hospital-authored rule file with
// "4 = critical" cannot break the React Flow legend colouring.
//
// Default severity for KindTimestampDrift is SevNotice (1) — see
// DefaultSeverity below.


// table is intentionally a function (not a var map) so the values are
// easy to spot in code review and there is no global mutable state to
// worry about. A rule file may override the defaults via OverrideMap
// (see below) — the function returns the *default* only.
//
// Scale rationale:
//
//	premature        → 2 (process gap, audit-worthy)
//	out_of_order     → 2 (process gap, audit-worthy)
//	missing          → 3 (flying-inspection key — most often flagged)
//	timestamp_drift  → 1 (operational noise; surface but don't fire alarm)
//	data_blank       → 1 (data quality; not a process gap per se)
//	unknown_event    → 0 (hint; often a vendor field rename)
func DefaultSeverity(k Kind) Severity {
	switch k {
	case KindPremature:
		return SevImportant
	case KindOutOfOrder:
		return SevImportant
	case KindMissing:
		return SevFlying
	case KindTimestampDrift:
		return SevNotice
	case KindDataBlank:
		return SevNotice
	case KindUnknownEvent:
		return SevHint
	default:
		return SevHint
	}
}

// OverrideMap is the on-disk override map shape: kind → severity. The
// rules file carries it under the `severity_overrides` key (or
// `severity` for older files). Callers (the FSM rules loader) feed a
// fully-decoded OverrideMap into ResolveSeverity; unmapped kinds fall
// back to DefaultSeverity.
type OverrideMap map[Kind]Severity

// ResolveSeverity returns the severity for a Kind, honouring overrides
// if present and falling back to DefaultSeverity otherwise. A nil
// overrides map is safe to pass (treated as empty).
//
// Bounds check: severities above SevFlying (3) or below SevHint (0)
// are clamped to the legal range. This defends against a rule file
// author hand-typing "4 = critical" or "-1 = informational" — the
// evidence pack would otherwise render out-of-band severity colours
// the React Flow legend doesn't define.
func ResolveSeverity(k Kind, overrides OverrideMap) Severity {
	if overrides != nil {
		if v, ok := overrides[k]; ok {
			if v < SevHint {
				return SevHint
			}
			if v > SevFlying {
				return SevFlying
			}
			return v
		}
	}
	return DefaultSeverity(k)
}

// OverrideFromRules parses a rules JSON byte slice and returns the
// severity override map. It understands both the new
// `severity_overrides` key (task #20) and the legacy `severity` key
// (older rules files), preferring `severity_overrides` when both are
// present.
//
// Behaviour at the edges:
//
//   - nil / empty / whitespace-only input → (nil, nil). Caller's
//     ResolveSeverity treats nil as "use defaults" so the default
//     table still applies. Whitespace is trimmed before the
//     emptiness check so a trailing-newline-only file is the same
//     as an empty file (NOT a JSON decode error).
//   - input is not valid JSON (other than whitespace) →
//     (nil, error). Callers can decide to log + fall back. We do
//     NOT swallow JSON errors silently because a malformed rules
//     file is a flying-inspection red flag.
//   - input has neither `severity_overrides` nor `severity` key →
//     (nil, nil). Same as "no overrides" — defaults apply.
//   - input has an unknown kind key (e.g. "typo_kind") → silently
//     ignored; the well-known kinds still override. We do not error
//     on unknown keys so a forward-compat rule file with kinds the
//     current engine doesn't recognise can still load.
//
// See task #25: "缺规则回退 default" — the contract is that
// ResolveSeverity(_, nil) returns DefaultSeverity(k) for every kind,
// so any nil result here is safe to pass straight through.
func OverrideFromRules(rulesJSON []byte) (OverrideMap, error) {
	// Treat nil, empty, and whitespace-only input identically:
	// there are no severity knobs in the file, so callers fall
	// back to the default table. This is the "缺规则回退 default"
	// half of the contract.
	trimmed := strings.TrimSpace(string(rulesJSON))
	if trimmed == "" {
		return nil, nil
	}

	// Two-stage decode: first into a generic shape so we can accept
	// either key (severity_overrides takes priority over severity),
	// then into the typed OverrideMap. A single-stage decode with a
	// union struct would force the file to declare both keys; this
	// keeps older rules files working unchanged.
	var raw struct {
		SeverityOverrides map[string]int `json:"severity_overrides"`
		Severity          map[string]int `json:"severity"`
	}
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
		return nil, fmt.Errorf("OverrideFromRules: rules JSON decode: %w", err)
	}

	src := raw.SeverityOverrides
	if src == nil {
		src = raw.Severity
	}
	if len(src) == 0 {
		return nil, nil
	}

	out := make(OverrideMap, len(src))
	for k, v := range src {
		// Unknown kind keys are silently dropped so a forward-compat
		// rule file can ship a kind the current engine doesn't yet
		// know about. We do not error; the well-known kinds still win.
		kind := Kind(k)
		if !isKnownKind(kind) {
			continue
		}
		// Clamp here too — ResolveSeverity clamps again on read, but
		// clamping at decode time keeps the stored map honest and
		// makes `out` safe to introspect in tests.
		if v < SevHint {
			v = SevHint
		}
		if v > SevFlying {
			v = SevFlying
		}
		out[kind] = Severity(v)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// isKnownKind reports whether k is one of the six Kinds the engine
// can emit. Used by OverrideFromRules to silently drop unknown kind
// keys from rule files; the engine itself can still encounter unknown
// event_types at runtime (those are flagged as KindUnknownEvent).
func isKnownKind(k Kind) bool {
	switch k {
	case KindPremature, KindOutOfOrder, KindMissing,
		KindTimestampDrift, KindDataBlank, KindUnknownEvent:
		return true
	default:
		return false
	}
}
