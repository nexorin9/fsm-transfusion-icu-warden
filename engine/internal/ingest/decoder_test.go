package ingest

import (
	"strings"
	"testing"
)

// Two spec-defined canonical events (one per domain). Schemas match the
// "最小数据契约" section of spec.md. JSONL is *one JSON object per line*;
// embedded newlines in the test would split a single object into many
// scanner fragments, which is why these are single-line.
const specTransfusion = `{"domain":"transfusion","patient_placeholder":"<P-EXAMPLE-001>","event_type":"precheck","timestamp":"2026-07-01T08:30:00+08:00","operator_id_placeholder":"<OP-001>","device_id_placeholder":"<DEV-001>","transfusion":{"abo":"A","rh":"+","lot_id":"<EXAMPLE_LOT>"}}`

const specICU = `{"domain":"icu","patient_placeholder":"<P-EXAMPLE-001>","event_type":"sample_collected","timestamp":"2026-07-01T08:35:00+08:00","device_id_placeholder":"<DEV-002>","icu":{"sample_type":"vital_sign","vital_sign":"hr","value":78,"unit":"bpm"}}`

func TestDecoder_HappyPath(t *testing.T) {
	in := strings.Join([]string{specTransfusion, specICU}, "\n")
	res, err := NewDecoder().DecodeStream(strings.NewReader(in))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(res.Events) != 2 {
		t.Fatalf("want 2 events, got %d (bad=%d)", len(res.Events), len(res.BadLines))
	}
	if got := res.Events[0].Domain; got != DomainTransfusion {
		t.Errorf("event0 domain: %s", got)
	}
	if got := res.Events[0].PatientPH; got != "<P-EXAMPLE-001>" {
		t.Errorf("event0 patient: %q", got)
	}
	if res.Events[0].Transfusion == nil || res.Events[0].Transfusion.ABO != "A" {
		t.Errorf("event0 transfusion payload missing/wrong: %+v", res.Events[0].Transfusion)
	}
	if got := res.Events[1].Domain; got != DomainICU {
		t.Errorf("event1 domain: %s", got)
	}
	if res.Events[1].ICU == nil || res.Events[1].ICU.Value != 78 {
		t.Errorf("event1 icu payload missing/wrong: %+v", res.Events[1].ICU)
	}
	if len(res.BadLines) != 0 {
		t.Errorf("expected no bad lines, got %d", len(res.BadLines))
	}
}

func TestDecoder_ErrorIsolation(t *testing.T) {
	// Each case is a *JSON parse* failure — distinct from a "data_blank"
	// violation (which is valid JSON with missing semantic fields and is
	// caught downstream by the FSM, not the parser).
	cases := []struct {
		name string
		raw  string
	}{
		{"bad timestamp", `{"domain":"transfusion","patient_placeholder":"<P-EX>","event_type":"precheck","timestamp":"not-a-time","operator_id_placeholder":"<OP-001>","transfusion":{}}`},
		{"type mismatch", `{"domain":"transfusion","patient_placeholder":42,"event_type":"precheck","timestamp":"2026-07-01T08:30:00+08:00","operator_id_placeholder":"<OP-001>","transfusion":{}}`},
		// Valid JSON but missing event_type — the decoder accepts it;
		// Validate() would later flag it as data_blank. We assert here
		// that it survives the JSONL parse so the downstream stage can
		// classify the failure precisely.
		{"missing field accepted as data_blank", `{"domain":"transfusion","patient_placeholder":"<P-EX>","timestamp":"2026-07-01T08:30:00+08:00","operator_id_placeholder":"<OP-001>","transfusion":{}}`},
	}
	var b strings.Builder
	b.WriteString(cases[0].raw + "\n")
	b.WriteString(specTransfusion + "\n") // a good row in the middle
	b.WriteString(cases[1].raw + "\n")
	b.WriteString(cases[2].raw + "\n")
	b.WriteString(specICU + "\n")

	res, err := NewDecoder().DecodeStream(strings.NewReader(b.String()))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	// 2 JSON-parse failures + 3 surviving events (1 data_blank + 2 good).
	if len(res.Events) != 3 {
		t.Errorf("want 3 surviving events, got %d", len(res.Events))
	}
	if len(res.BadLines) != 2 {
		t.Errorf("want 2 bad lines, got %d", len(res.BadLines))
	}
	for i, bl := range res.BadLines {
		if bl.LineNumber == 0 {
			t.Errorf("badline %d has line_number 0", i)
		}
		if bl.Raw == "" {
			t.Errorf("badline %d has empty raw", i)
		}
		if bl.Err == "" {
			t.Errorf("badline %d has empty err", i)
		}
	}
	// The data_blank candidate should still validate with one missing field.
	var foundBlank bool
	for _, ev := range res.Events {
		if ev.EventType == "" {
			foundBlank = true
			if m := ev.Validate(); len(m) == 0 {
				t.Errorf("expected event with empty event_type to fail Validate, got none")
			}
		}
	}
	if !foundBlank {
		t.Errorf("data_blank event (missing event_type) not present in surviving events")
	}
}

func TestDecoder_EmptyAndWhitespace(t *testing.T) {
	in := "\n\n   \n" + specTransfusion + "\n\n"
	res, err := NewDecoder().DecodeStream(strings.NewReader(in))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(res.Events) != 1 {
		t.Errorf("want 1 event, got %d", len(res.Events))
	}
	if len(res.BadLines) != 0 {
		t.Errorf("whitespace lines should not be counted as bad")
	}
}

func TestEventValidate(t *testing.T) {
	good := Event{Domain: DomainTransfusion, PatientPH: "<P>", EventType: "precheck", OperatorPH: "<OP>"}
	good.Timestamp = mustParseT("2026-07-01T08:30:00+08:00")
	if m := good.Validate(); len(m) != 0 {
		t.Errorf("good event should validate, missing: %v", m)
	}
	missing := Event{Domain: DomainTransfusion, PatientPH: "<P>"} // no event_type, no timestamp, no operator
	if m := missing.Validate(); len(m) != 3 {
		t.Errorf("want 3 missing fields, got %d (%v)", len(m), m)
	}
	icuNoDevice := Event{Domain: DomainICU, PatientPH: "<P>", EventType: "sample_collected"}
	icuNoDevice.Timestamp = mustParseT("2026-07-01T08:30:00+08:00")
	if m := icuNoDevice.Validate(); len(m) != 1 || m[0] != "device_id_placeholder" {
		t.Errorf("ICU event should require device_id_placeholder, got %v", m)
	}
}

func TestEventUnmarshal_InferDomain(t *testing.T) {
	// Domain omitted but transfusion block present → inferred.
	const raw = `{"patient_placeholder":"<P>","event_type":"precheck","timestamp":"2026-07-01T08:30:00+08:00","operator_id_placeholder":"<OP>","transfusion":{"abo":"O","rh":"-"}}`
	var ev Event
	if err := jsonUnmarshal([]byte(raw), &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Domain != DomainTransfusion {
		t.Errorf("domain inference: got %s", ev.Domain)
	}
	if ev.Transfusion == nil || ev.Transfusion.ABO != "O" {
		t.Errorf("transfusion payload not populated: %+v", ev.Transfusion)
	}
}

func TestEventUnmarshal_ICUFlatFields(t *testing.T) {
	// ICU event delivered with flat fields (sample_type, vital_sign, value, device_id)
	// rather than a nested icu block. Real vendor C does this.
	const raw = `{"domain":"icu","patient_placeholder":"<P>","event_type":"sample_collected","timestamp":"2026-07-01T08:35:00+08:00","sample_type":"vital_sign","vital_sign":"map","value":82.5,"unit":"mmHg","device_id":"<DEV-002>","alert_flag":false}`
	var ev Event
	if err := jsonUnmarshal([]byte(raw), &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Domain != DomainICU {
		t.Errorf("domain: %s", ev.Domain)
	}
	if ev.ICU == nil {
		t.Fatal("ICU payload nil")
	}
	if ev.ICU.VitalSign != "map" || ev.ICU.Value != 82.5 {
		t.Errorf("flat fields not lifted: %+v", ev.ICU)
	}
	if ev.DevicePH != "<DEV-002>" {
		t.Errorf("device_id not lifted: %q", ev.DevicePH)
	}
}

// Helpers — kept tiny to avoid a 3rd-party test dep.
func mustParseT(s string) (t timeT) {
	tt, err := parseTimeRFC3339(s)
	if err != nil {
		panic(err)
	}
	return tt
}
