// Package ingest — vendor adapter layer.
//
// Different blood-bank / ICU vendors emit JSONL with different field
// names (`patientId` vs `PatientId` vs `patient_姓名`), different enum
// spellings (`PRECHECK` vs `precheck` vs `PreCheck`), and different
// nesting conventions (`{transfusion: {abo: ...}}` vs flat `abo:` at
// top level). The Adapter is the single, deterministic seam that
// rewrites any of those shapes into the canonical Event shape the
// FSM expects.
//
// This is the LangSec lesson "input format *is* the security
// boundary" applied to clinical event streams: rather than hoping
// every vendor export arrives in canonical form, we make the
// normalisation *explicit*, *auditable*, and *reloadable* without
// recompiling the engine.
package ingest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
)

// Adapter is a vendor-to-canonical field-rewriting rule set loaded
// from JSON. It performs three transformations in this order:
//
//   1. Top-level FieldMap renames (vendor key → canonical key).
//   2. NestedMap renames inside named sub-objects
//      ("transfusion" / "icu"). Other nested objects are left alone.
//   3. EnumMap value rewrites on already-canonical field names.
//
// Defaults are injected *last*, only if the canonical field is
// absent after rename. This ordering matters: a vendor file that
// explicitly says `"domain": ""` must NOT be silently overwritten
// by a default. We treat presence vs absence as the difference
// between "vendor did not send it" and "vendor sent empty".
//
// NormalizeFullWidth (when true) runs a pre-parse pass that maps
// full-width ASCII (U+FF01..U+FF5E) to half-width ASCII. This is
// what some Chinese HIS vendors emit in JSON exports: dates like
// "２０２６－０７－０１" instead of "2026-07-01", punctuation like
// "：" instead of ":". The mapping is conservative — only the
// printable ASCII block is touched, so CJK characters in values
// (patient names, lot IDs) pass through unchanged.
type Adapter struct {
	AdapterID         string                       `json:"adapter_id"`
	Version           string                       `json:"version"`
	Description       string                       `json:"description"`
	FieldMap          map[string]string            `json:"field_map"`
	NestedMap         map[string]map[string]string `json:"nested_map"`
	EnumMap           map[string]map[string]string `json:"enum_map"`
	Defaults          map[string]any               `json:"defaults"`
	NormalizeFullWidth bool                        `json:"normalize_full_width,omitempty"`
}

// adapterFile is the on-disk JSON shape. We keep a separate type so
// the Adapter struct can carry computed/runtime fields later
// (e.g. parsed defaults) without polluting the file schema.
type adapterFile struct {
	AdapterID          string                       `json:"adapter_id"`
	Version            string                       `json:"version"`
	Description        string                       `json:"description"`
	FieldMap           map[string]string            `json:"field_map"`
	NestedMap          map[string]map[string]string `json:"nested_map"`
	EnumMap            map[string]map[string]string `json:"enum_map"`
	Defaults           map[string]any               `json:"defaults"`
	NormalizeFullWidth bool                         `json:"normalize_full_width,omitempty"`
}

// loadAdapterFile parses the on-disk JSON. Splitting this out keeps
// Apply() testable without filesystem I/O.
func loadAdapterFile(data []byte) (*Adapter, error) {
	var f adapterFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("adapter json: %w", err)
	}
	if f.AdapterID == "" {
		return nil, fmt.Errorf("adapter: adapter_id required")
	}
	if f.Version == "" {
		f.Version = "v0"
	}
	return &Adapter{
		AdapterID:         f.AdapterID,
		Version:           f.Version,
		Description:       f.Description,
		FieldMap:          f.FieldMap,
		NestedMap:         f.NestedMap,
		EnumMap:           f.EnumMap,
		Defaults:          f.Defaults,
		NormalizeFullWidth: f.NormalizeFullWidth,
	}, nil
}

// Apply rewrites raw vendor JSON bytes into canonical JSON bytes
// that Event.UnmarshalJSON can consume. The contract:
//
//   - Input MUST be a single JSON object (one event).
//   - Output is a JSON object with canonical field names.
//   - Unknown source fields are preserved as-is (so a future Event
//     field added downstream is not silently dropped by an older
//     adapter).
//   - FieldMap collisions (two source keys mapping to the same
//     canonical key) yield an error — ambiguity is a bug, not a
//     feature.
func (a *Adapter) Apply(raw []byte) ([]byte, error) {
	if a == nil {
		// Nil adapter is a no-op: caller forgot to load. We
		// deliberately do not return an error so the common
		// "default canonical input" case Just Works.
		return raw, nil
	}
	// Optional full-width → half-width ASCII normalization. Runs
	// before JSON parsing so vendor exports with dates like
	// "２０２６－０７－０１" become the RFC3339 "2026-07-01" the
	// rest of the engine expects. Keys (Chinese CJK) are not
	// affected; the mapping only covers U+FF01..U+FF5E.
	if a.NormalizeFullWidth {
		raw = normalizeFullWidth(raw)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("adapter %s parse: %w", a.AdapterID, err)
	}
	if obj == nil {
		// `null` literal is a valid JSON value but not a valid
		// event. Pass through unchanged so the decoder records
		// it as a bad line with a useful error.
		return raw, nil
	}

	// 1. Top-level rename.
	renamed := make(map[string]any, len(obj))
	for k, v := range obj {
		canonical, ok := a.FieldMap[k]
		if !ok {
			canonical = k
		} else {
			if _, clash := renamed[canonical]; clash {
				return nil, fmt.Errorf("adapter %s: top-level collision on %q (sources %q and %q both map there)",
					a.AdapterID, canonical, k, findKeyByTarget(a.FieldMap, canonical))
			}
		}
		renamed[canonical] = v
	}

	// 2. Nested rename inside named sub-objects.
	for parent, childMap := range a.NestedMap {
		rawChild, ok := renamed[parent]
		if !ok {
			continue
		}
		child, ok := rawChild.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("adapter %s: nested target %q is not an object (got %T)", a.AdapterID, parent, rawChild)
		}
		newChild := make(map[string]any, len(child))
		for k, v := range child {
			canonical, ok := childMap[k]
			if !ok {
				canonical = k
			} else {
				if _, clash := newChild[canonical]; clash {
					return nil, fmt.Errorf("adapter %s: nested collision in %q on %q", a.AdapterID, parent, canonical)
				}
			}
			newChild[canonical] = v
		}
		renamed[parent] = newChild
	}

	// 3. Enum rewrites — done after rename so the map keys refer
	//    to canonical field names.
	for field, emap := range a.EnumMap {
		v, ok := renamed[field]
		if !ok {
			continue
		}
		s, isStr := v.(string)
		if !isStr {
			continue
		}
		if mapped, hit := emap[s]; hit {
			renamed[field] = mapped
		}
	}

	// 4. Defaults — only fill missing keys.
	for k, def := range a.Defaults {
		if _, present := renamed[k]; !present {
			renamed[k] = def
		}
	}

	// Stable key ordering makes test diffs reproducible.
	out, err := marshalCanonical(renamed)
	if err != nil {
		return nil, fmt.Errorf("adapter %s marshal: %w", a.AdapterID, err)
	}
	return out, nil
}

// findKeyByTarget is a tiny helper used only for the collision
// error message. Iterating the map twice on the error path is fine.
func findKeyByTarget(m map[string]string, target string) string {
	for k, v := range m {
		if v == target {
			return k
		}
	}
	return "?"
}

// marshalCanonical serialises the map with sorted keys so two
// adapters applied to the same logical event produce byte-identical
// output. Without this, vendor_a and vendor_b would both be
// semantically equal but would differ in whitespace and key order,
// breaking the equality assertion in adapter_test.go.
func marshalCanonical(obj map[string]any) ([]byte, error) {
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		kb, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		buf.Write(kb)
		buf.WriteByte(':')
		vb, err := marshalValue(obj[k])
		if err != nil {
			return nil, err
		}
		buf.Write(vb)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// marshalValue recurses into nested maps so nested renames also
// produce stable key order. Slices and primitives pass through
// json.Marshal which is deterministic for our shapes.
func marshalValue(v any) ([]byte, error) {
	switch m := v.(type) {
	case map[string]any:
		return marshalCanonical(m)
	default:
		return json.Marshal(m)
	}
}

// String is a debug aid — not used in hot paths. Returns
// "<adapter_id>@<version>".
func (a *Adapter) String() string {
	if a == nil {
		return "<nil-adapter>"
	}
	return fmt.Sprintf("%s@%s", a.AdapterID, a.Version)
}

// normalizeFullWidth maps full-width ASCII (U+FF01..U+FF5E) to its
// half-width counterpart (U+0021..U+007E). The full-width ASCII
// block is a fixed offset from regular ASCII, so this is a single
// branch. CJK characters (U+4E00..U+9FFF) and other non-ASCII
// content pass through untouched — they are typically proper
// Chinese patient/lot identifiers that must NOT be mangled.
//
// Why this exists: some Chinese HIS vendors emit JSON values with
// full-width digits and punctuation (the natural IME habit when
// typing on a Chinese keyboard). Without this step, "2026-07-01"
// arrives as "２０２６－０７－０１", fails RFC3339 parsing in
// Event.UnmarshalJSON, and the FSM never sees the event.
//
// Note: U+3000 (ideographic space) is also mapped to U+0020 (ASCII
// space) since vendors occasionally emit it instead of a regular
// space in JSON whitespace-adjacent contexts.
func normalizeFullWidth(s []byte) []byte {
	var out bytes.Buffer
	out.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := decodeRune(s[i:])
		if size == 0 {
			// Malformed byte — pass through and advance one.
			out.WriteByte(s[i])
			i++
			continue
		}
		switch {
		case r >= 0xFF01 && r <= 0xFF5E:
			// Full-width printable ASCII → half-width printable ASCII.
			out.WriteByte(byte(r - 0xFEE0))
		case r == 0x3000:
			// Ideographic space → ASCII space.
			out.WriteByte(' ')
		default:
			// Everything else (ASCII, CJK, etc.) passes through.
			out.Write(s[i : i+size])
		}
		i += size
	}
	return out.Bytes()
}

// decodeRune is a minimal UTF-8 decoder covering the ranges the
// adapter cares about: ASCII (1 byte), U+0080..U+07FF (2 bytes),
// U+0800..U+FFFF (3 bytes), and supplementary planes (4 bytes).
// We do not need the full stdlib unicode/utf8 surface here; the
// few malformed bytes that slip through fall back to size=0 and
// the caller writes them verbatim.
func decodeRune(s []byte) (rune, int) {
	if len(s) == 0 {
		return 0, 0
	}
	b0 := s[0]
	switch {
	case b0 < 0x80:
		return rune(b0), 1
	case b0 < 0xC2:
		// Stray continuation byte or overlong 2-byte sequence.
		return 0, 0
	case b0 < 0xE0:
		if len(s) < 2 {
			return 0, 0
		}
		b1 := s[1]
		if b1&0xC0 != 0x80 {
			return 0, 0
		}
		return rune(b0&0x1F)<<6 | rune(b1&0x3F), 2
	case b0 < 0xF0:
		if len(s) < 3 {
			return 0, 0
		}
		b1, b2 := s[1], s[2]
		if b1&0xC0 != 0x80 || b2&0xC0 != 0x80 {
			return 0, 0
		}
		return rune(b0&0x0F)<<12 | rune(b1&0x3F)<<6 | rune(b2&0x3F), 3
	case b0 < 0xF5:
		if len(s) < 4 {
			return 0, 0
		}
		b1, b2, b3 := s[1], s[2], s[3]
		if b1&0xC0 != 0x80 || b2&0xC0 != 0x80 || b3&0xC0 != 0x80 {
			return 0, 0
		}
		return rune(b0&0x07)<<18 | rune(b1&0x3F)<<12 | rune(b2&0x3F)<<6 | rune(b3&0x3F), 4
	default:
		return 0, 0
	}
}