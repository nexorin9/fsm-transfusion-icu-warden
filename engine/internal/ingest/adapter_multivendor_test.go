package ingest

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"
)

// adapter_multivendor_test.go — Task #16 acceptance.
//
// Spec requires the adapter layer to normalise three different
// vendor field-naming conventions (camelCase / PascalCase / Chinese
// keys with full-width punctuation) to a single byte-identical
// canonical form. The test below generates 100 synthetic events
// spanning transfusion + ICU + multiple patient placeholders, then
// renders them in three vendor flavours, runs each through its
// respective adapter, and asserts canonical equality.
//
// LangSec source-of-truth: "Seventy Years of Parsing" §Adversarial
// Inputs — different surface syntaxes for the same semantic
// payload must collapse to one parse tree before downstream
// analysis runs.

// buildVendorCRow constructs the vendor-c (Chinese-key + full-width)
// flavour of the given business event. We convert the canonical
// event's *values* into full-width ASCII in addition to swapping
// field names — so the round-trip exercises both the rename layer
// AND the full-width normaliser.
func buildVendorCRow(canonicalRow string) string {
	// Strategy: swap canonical keys back to Chinese keys (inverse
	// of vendor_c's FieldMap / NestedMap) using a JSON-aware walk,
	// then apply full-width ASCII mapping to the resulting string
	// so dates / punctuation arrive as full-width (the natural IME
	// habit). Doing it inline keeps the test self-contained — no
	// on-disk fixtures.
	//
	// We decode → rename → re-emit, instead of doing dumb
	// strings.ReplaceAll, because ReplaceAll cannot tell a *key*
	// from a *value* (both look like "vital_sign" in flat JSON).
	// Decoding first lets us touch only the keys.
	var obj map[string]any
	if err := jsonUnmarshal([]byte(canonicalRow), &obj); err != nil {
		panic("buildVendorCRow: cannot decode canonical: " + err.Error())
	}

	// Inverse FieldMap: canonical → vendor_c source key.
	inverseTop := map[string]string{
		"patient_placeholder":       "patient_姓名",
		"operator_id_placeholder":   "操作员_编号",
		"device_id_placeholder":     "设备_编号",
		"encounter_id":              "就诊_编号",
		"event_type":                "事件_类型",
		"timestamp":                 "事件_时间",
	}

	// Inverse NestedMap per domain.
	inverseNested := map[string]map[string]string{
		"transfusion": {
			"abo":    "血型_ABO",
			"rh":     "血型_RH",
			"lot_id": "批次_编号",
		},
		"icu": {
			"sample_type": "样本_类型",
			"vital_sign":  "生命体征_名称",
			"value":       "测量_值",
			"unit":        "单位",
			"alert_flag":  "告警_标记",
		},
	}

	renamed := make(map[string]any, len(obj))
	for k, v := range obj {
		if inv, ok := inverseTop[k]; ok {
			renamed[inv] = v
		} else {
			renamed[k] = v
		}
	}
	for parentKey, inverseChild := range inverseNested {
		child, ok := renamed[parentKey].(map[string]any)
		if !ok {
			continue
		}
		newChild := make(map[string]any, len(child))
		for ck, cv := range child {
			if inv, ok := inverseChild[ck]; ok {
				newChild[inv] = cv
			} else {
				newChild[ck] = cv
			}
		}
		renamed[parentKey] = newChild
	}

	// Re-emit with sorted keys (same stable ordering Apply() uses
	// internally — keeps the comparison against outB clean).
	raw, err := marshalCanonical(renamed)
	if err != nil {
		panic("buildVendorCRow: re-emit: " + err.Error())
	}

	// Apply full-width ASCII mapping to the *entire* string so
	// dates like "2026-07-01T08:30:00+08:00" become
	// "２０２６－０７－０１Ｔ０８：３０：００＋０８：００".
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range string(raw) {
		switch {
		case r >= 0x21 && r <= 0x7E:
			b.WriteRune(r + 0xFEE0) // half → full printable ASCII
		case r == ' ':
			b.WriteRune(' ')
		default:
			b.WriteRune(r) // Chinese keys / CJK pass through
		}
	}
	return b.String()
}

// synthRow builds one canonical event row with deterministic
// placeholder fields. We deliberately generate the data inline
// rather than reading from samples/ so the test is hermetic — a
// missing samples file should never break a unit test.
func synthRow(i int, domain string) string {
	patientPH := fmt.Sprintf("<P-MULTI-%03d>", i)
	encounterID := fmt.Sprintf("ENCD-MULTI-%03d", i)
	ts := time.Date(2026, 7, 1, 8, i%60, 0, 0, time.FixedZone("CST", 8*3600)).Format(time.RFC3339)
	switch domain {
	case "transfusion":
		return fmt.Sprintf(
			`{"domain":"transfusion","patient_placeholder":%q,"operator_id_placeholder":"<OP-MULTI-%03d>","device_id_placeholder":"<DEV-MULTI-%03d>","encounter_id":%q,"event_type":"precheck","timestamp":%q,"transfusion":{"abo":"A","rh":"+","lot_id":"<EXAMPLE_LOT-MULTI-%03d>"}}`,
			patientPH, i%10, i%5, encounterID, ts, i,
		)
	case "icu":
		return fmt.Sprintf(
			`{"domain":"icu","patient_placeholder":%q,"operator_id_placeholder":"<OP-MULTI-%03d>","device_id_placeholder":"<DEV-MULTI-%03d>","encounter_id":%q,"event_type":"sample_collected","timestamp":%q,"icu":{"sample_type":"vital_sign","vital_sign":"hr","value":72,"unit":"bpm","alert_flag":false}}`,
			patientPH, i%10, i%5, encounterID, ts,
		)
	default:
		panic("unknown domain: " + domain)
	}
}

// synthVendorFlavours converts one canonical row to each of the
// three vendor formats. vendor_a uses camelCase + uppercase enum
// (see vendor_a.json); vendor_b uses PascalCase + hyphen-enum
// (see vendor_b.json); vendor_c uses Chinese keys + full-width
// ASCII values (see vendor_c.json).
func synthVendorFlavours(canonical string) (a, b, c string) {
	// vendor_a: rename to camelCase + uppercase enums.
	a = canonical
	a = strings.ReplaceAll(a, `"patient_placeholder"`, `"patientId"`)
	a = strings.ReplaceAll(a, `"operator_id_placeholder"`, `"opId"`)
	a = strings.ReplaceAll(a, `"device_id_placeholder"`, `"devId"`)
	a = strings.ReplaceAll(a, `"encounter_id"`, `"encounterId"`)
	a = strings.ReplaceAll(a, `"event_type":"precheck"`, `"event_type":"PRECHECK"`)
	a = strings.ReplaceAll(a, `"event_type":"crossmatch_done"`, `"event_type":"CROSSMATCH_DONE"`)
	a = strings.ReplaceAll(a, `"event_type":"sample_collected"`, `"event_type":"SAMPLE_COLLECTED"`)
	a = strings.ReplaceAll(a, `"event_type":"alert_evaluated"`, `"event_type":"ALERT_EVALUATED"`)
	a = strings.ReplaceAll(a, `"transfusion":{"abo"`, `"transfusion":{"BloodType"`)
	a = strings.ReplaceAll(a, `"rh":"+","lot_id"`, `"RhFactor":"+","LotNo"`)
	a = strings.ReplaceAll(a, `"lot_id":"`, `"LotNo":"`)
	a = strings.ReplaceAll(a, `"icu":{"sample_type"`, `"icu":{"SampleKind"`)
	a = strings.ReplaceAll(a, `"vital_sign":"hr","value":`, `"VitalKey":"hr","VitalValue":`)
	a = strings.ReplaceAll(a, `"unit":"bpm","alert_flag"`, `"UnitName":"bpm","IsAlert"`)
	// vendor_b: rename to PascalCase + hyphen-enum.
	b = canonical
	b = strings.ReplaceAll(b, `"patient_placeholder"`, `"PatientId"`)
	b = strings.ReplaceAll(b, `"operator_id_placeholder"`, `"PractId"`)
	b = strings.ReplaceAll(b, `"device_id_placeholder"`, `"DevId"`)
	b = strings.ReplaceAll(b, `"encounter_id"`, `"EncounterId"`)
	b = strings.ReplaceAll(b, `"event_type":"precheck"`, `"event_type":"pre-check"`)
	b = strings.ReplaceAll(b, `"event_type":"crossmatch_done"`, `"event_type":"crossmatch-done"`)
	b = strings.ReplaceAll(b, `"event_type":"sample_collected"`, `"event_type":"sample-collected"`)
	b = strings.ReplaceAll(b, `"event_type":"alert_evaluated"`, `"event_type":"alert-evaluated"`)
	b = strings.ReplaceAll(b, `"transfusion":{"abo"`, `"transfusion":{"ABOType"`)
	b = strings.ReplaceAll(b, `"rh":"+","lot_id"`, `"Rhesus":"+","LotNumber"`)
	b = strings.ReplaceAll(b, `"lot_id":"`, `"LotNumber":"`)
	b = strings.ReplaceAll(b, `"icu":{"sample_type"`, `"icu":{"SampleClass"`)
	b = strings.ReplaceAll(b, `"vital_sign":"hr","value":`, `"VitalName":"hr","Measured":`)
	b = strings.ReplaceAll(b, `"unit":"bpm","alert_flag"`, `"UnitText":"bpm","Alert"`)
	// vendor_c: Chinese keys + full-width values.
	c = buildVendorCRow(canonical)
	return
}

// TestAdapter_MultiVendor_ThreeFlavoursCollapseToCanonical is the
// Task #16 acceptance test. 100 synthetic rows × 2 domains × 3
// vendor flavours → all 300 adapter outputs must parse back to
// the same Event shape with identical spine fields.
func TestAdapter_MultiVendor_ThreeFlavoursCollapseToCanonical(t *testing.T) {
	a := loadAdapter(t, "a")
	b := loadAdapter(t, "b")
	c := loadAdapter(t, "c")

	const N = 100
	if c.NormalizeFullWidth != true {
		t.Fatalf("vendor_c adapter must declare normalize_full_width=true")
	}

	type canonical struct {
		patient  string
		event    string
		tsRFC3339 string
	}
	seen := make(map[canonical]int)

	for i := 0; i < N; i++ {
		domain := "transfusion"
		if i%2 == 1 {
			domain = "icu"
		}
		canon := synthRow(i, domain)
		rowA, rowB, rowC := synthVendorFlavours(canon)

		outA, err := a.Apply([]byte(rowA))
		if err != nil {
			t.Fatalf("vendor_a apply (i=%d, dom=%s): %v", i, domain, err)
		}
		outB, err := b.Apply([]byte(rowB))
		if err != nil {
			t.Fatalf("vendor_b apply (i=%d, dom=%s): %v", i, domain, err)
		}
		outC, err := c.Apply([]byte(rowC))
		if err != nil {
			t.Fatalf("vendor_c apply (i=%d, dom=%s): %v\nraw=%s", i, domain, err, rowC)
		}

		// The whole point: the three canonical outputs must be
		// byte-identical. Fail loud with a diff if not.
		if !bytes.Equal(outA, outB) {
			t.Fatalf("A vs B canonical mismatch (i=%d, dom=%s):\n  A=%s\n  B=%s", i, domain, outA, outB)
		}
		if !bytes.Equal(outB, outC) {
			t.Fatalf("B vs C canonical mismatch (i=%d, dom=%s):\n  B=%s\n  C=%s", i, domain, outB, outC)
		}

		// Each canonical output must round-trip into Event.
		var ev Event
		if err := jsonUnmarshal(outA, &ev); err != nil {
			t.Fatalf("canonical not parseable (i=%d): %v\nraw=%s", i, err, outA)
		}
		missing := ev.Validate()
		if len(missing) != 0 {
			t.Fatalf("canonical event fails validation (i=%d, dom=%s): missing=%v\nraw=%s",
				i, domain, missing, outA)
		}
		key := canonical{
			patient:   ev.PatientPH,
			event:     ev.EventType,
			tsRFC3339: ev.Timestamp.Format(time.RFC3339),
		}
		seen[key]++
	}

	if len(seen) != N {
		t.Fatalf("expected %d distinct canonical rows, got %d (collision in synthRow?)", N, len(seen))
	}
}

// TestAdapter_MultiVendor_FullWidthSpecific asserts the full-width
// normalisation surface itself, in isolation from the rename layer.
// We feed vendor_c a row where only the timestamp uses full-width
// digits and full-width hyphen/colon, and assert the adapter
// recovers the exact RFC3339 string the FSM consumes.
func TestAdapter_MultiVendor_FullWidthSpecific(t *testing.T) {
	c := loadAdapter(t, "c")
	if !c.NormalizeFullWidth {
		t.Fatalf("vendor_c adapter must have normalize_full_width=true")
	}

	// Hand-crafted: full-width digits, full-width hyphen, full-width
	// colon, full-width plus — exactly what some Chinese-IME JSON
	// exports look like.
	raw := "{\"domain\":\"transfusion\",\"patient_placeholder\":\"<P-FW>\",\"operator_id_placeholder\":\"<OP-FW>\",\"event_type\":\"precheck\",\"timestamp\":\"２０２６－０７－０１Ｔ０８：３０：００＋０８：００\"}"
	out, err := c.Apply([]byte(raw))
	if err != nil {
		t.Fatalf("vendor_c full-width apply: %v", err)
	}
	if !bytes.Contains(out, []byte(`"timestamp":"2026-07-01T08:30:00+08:00"`)) {
		t.Errorf("full-width timestamp not normalised:\n  out=%s", out)
	}
	// CJK characters in patient_placeholder must be preserved as-is
	// by the adapter — only the printable ASCII block is mapped.
	var ev Event
	if err := jsonUnmarshal(out, &ev); err != nil {
		t.Fatalf("event unmarshal: %v\nout=%s", err, out)
	}
	if ev.PatientPH != "<P-FW>" {
		t.Errorf("placeholder mangled by full-width pass: %q", ev.PatientPH)
	}
}

// TestAdapter_MultiVendor_NoChineseKeyCollisions guards against an
// edge case where a vendor's Chinese alias happens to collide with
// another vendor's Chinese alias — must fail loud, not silently
// merge.
func TestAdapter_MultiVendor_NoChineseKeyCollisions(t *testing.T) {
	bad := &Adapter{
		AdapterID: "test-cn-collision",
		FieldMap: map[string]string{
			"姓名": "patient_placeholder",
			"病人": "patient_placeholder", // different source, same canonical
		},
	}
	_, err := bad.Apply([]byte(`{"姓名":"<P1>","病人":"<P2>","event_type":"precheck","timestamp":"2026-07-01T08:30:00+08:00"}`))
	if err == nil {
		t.Fatal("expected collision error for duplicate canonical target")
	}
	if !strings.Contains(err.Error(), "collision") {
		t.Errorf("error did not mention collision: %v", err)
	}
}