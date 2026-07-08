// Package ingest defines the canonical event schema for transfusion and ICU
// clinical event streams. All identifiers are *placeholders* (no real PHI):
// production deployment must replace them with de-identified tokens upstream
// of the FSM, never inside the engine itself.
package ingest

import (
	"encoding/json"
	"fmt"
	"time"
)

// Domain tags which kind of clinical stream an event belongs to.
const (
	DomainTransfusion = "transfusion"
	DomainICU         = "icu"
)

// EventType values that the canonical transfusion stream recognises.
const (
	TransfusionPrecheck        = "precheck"
	TransfusionCrossmatch      = "crossmatch_done"
	TransfusionBloodIssued     = "blood_issued"
	TransfusionStart           = "transfusion_start"
	TransfusionDoubleSign      = "double_sign"
	TransfusionEnd             = "transfusion_end"
	TransfusionDoubleSignDone  = "double_sign_done"
)

// ICUSampleType values that the canonical ICU stream recognises.
const (
	ICUSampleVital   = "vital_sign"
	ICUSampleLab     = "lab_sample"
	ICUSampleAlert   = "alert"
	ICUEventAdmit    = "admit"
	ICUEventBaseline = "baseline_set"
	ICUEventMonitor  = "monitoring_loop"
	ICUEventSample   = "sample_collected"
	ICUEventAlertEval= "alert_evaluated"
	ICUEventDischarge= "discharge"
)

// Event is the canonical (post-adapter, pre-FSM) shape. It deliberately
// keeps the two domain payloads side-by-side rather than using a single
// bag-of-fields struct: this forces the FSM to dispatch on Domain and
// stops accidental field re-use (which is exactly the LangSec "input
// ambiguity" failure mode we are guarding against).
type Event struct {
	// Shared spine — every event in either domain carries these.
	Domain        string    `json:"domain"`
	PatientPH     string    `json:"patient_placeholder"`
	EventType     string    `json:"event_type"`
	Timestamp     time.Time `json:"timestamp"`
	OperatorPH    string    `json:"operator_id_placeholder,omitempty"`
	DevicePH      string    `json:"device_id_placeholder,omitempty"`

	// Encounter identifier — used by the cross-domain router to keep
	// "same patient, different ward" streams in one ordered sequence.
	EncounterID   string    `json:"encounter_id,omitempty"`

	// Transfusion-specific payload (only populated when Domain == "transfusion").
	Transfusion *TransfusionPayload `json:"transfusion,omitempty"`

	// ICU-specific payload (only populated when Domain == "icu").
	ICU *ICUPayload `json:"icu,omitempty"`
}

// TransfusionPayload captures the data fields a transfusion event may carry.
// LotID and ABORH are *placeholders* / categories — they are not the real
// blood-bank identifiers and must never be used to identify a patient.
type TransfusionPayload struct {
	ABO     string `json:"abo,omitempty"`
	RH      string `json:"rh,omitempty"`
	LotID   string `json:"lot_id,omitempty"`
}

// ICUPayload captures the data fields an ICU event may carry. SampleType
// plus Value (when present) describes a single monitoring reading. The
// AlertFlag promotes a "vital_sign" sample into an alert event without
// needing a separate stream.
type ICUPayload struct {
	SampleType string  `json:"sample_type,omitempty"`
	VitalSign  string  `json:"vital_sign,omitempty"`
	Value      float64 `json:"value,omitempty"`
	Unit       string  `json:"unit,omitempty"`
	AlertFlag  bool    `json:"alert_flag,omitempty"`
}

// Validate enforces the required-field contract. It returns the list of
// missing field names (empty slice == valid). It does NOT enforce enum
// membership for event_type — that is the FSM's job, not the parser's,
// per LangSec: "syntax is not semantics".
func (e *Event) Validate() []string {
	var missing []string
	if e.PatientPH == "" {
		missing = append(missing, "patient_placeholder")
	}
	if e.EventType == "" {
		missing = append(missing, "event_type")
	}
	if e.Timestamp.IsZero() {
		missing = append(missing, "timestamp")
	}
	if e.Domain == DomainTransfusion && e.OperatorPH == "" {
		missing = append(missing, "operator_id_placeholder")
	}
	if e.Domain == DomainICU && e.DevicePH == "" {
		missing = append(missing, "device_id_placeholder")
	}
	return missing
}

// UnmarshalJSON normalises on read: callers may submit payloads
//   - where Domain is inferred from the presence of transfusion/icu blocks
//   - where the field naming follows a vendor's convention (handled by
//     Adapter, not here — but flat-field ICU events are also accepted)
//   - where Timestamp is RFC3339 or unix seconds
//   - where Timestamp is named "timestamp" (transfusion) or
//     "sampling_time" (ICU flat form)
func (e *Event) UnmarshalJSON(data []byte) error {
	// We unmarshal into a *plain* (no custom UnmarshalJSON) alias so the
	// recursion terminates. The plain alias has identical JSON tags to
	// Event.
	type rawSpine struct {
		Domain        string                 `json:"domain"`
		PatientPH     string                 `json:"patient_placeholder"`
		EventType     string                 `json:"event_type"`
		Timestamp     json.RawMessage        `json:"timestamp"`
		SamplingTime  json.RawMessage        `json:"sampling_time"`
		OperatorPH    string                 `json:"operator_id_placeholder"`
		DevicePH      string                 `json:"device_id_placeholder"`
		DeviceID      string                 `json:"device_id"`
		EncounterID   string                 `json:"encounter_id"`
		Transfusion   *TransfusionPayload    `json:"transfusion"`
		ICU           *ICUPayload            `json:"icu"`
		// Flat ICU fields (vendor-C style):
		SampleType    string                 `json:"sample_type"`
		VitalSign     string                 `json:"vital_sign"`
		Value         *float64               `json:"value"`
		Unit          string                 `json:"unit"`
		AlertFlag     *bool                  `json:"alert_flag"`
		// Flat transfusion fields:
		ABO           string                 `json:"abo"`
		RH            string                 `json:"rh"`
		LotID         string                 `json:"lot_id"`
	}
	var raw rawSpine
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}

	// Copy the spine.
	e.Domain = raw.Domain
	e.PatientPH = raw.PatientPH
	e.EventType = raw.EventType
	e.OperatorPH = raw.OperatorPH
	e.DevicePH = raw.DevicePH
	e.EncounterID = raw.EncounterID
	e.Transfusion = raw.Transfusion
	e.ICU = raw.ICU

	// Domain inference: explicit field wins, else infer from payload.
	if e.Domain == "" {
		switch {
		case raw.Transfusion != nil:
			e.Domain = DomainTransfusion
		case raw.ICU != nil:
			e.Domain = DomainICU
		default:
			return fmt.Errorf("event has no domain and no domain-specific payload")
		}
	}

	// Timestamp: try `timestamp` then `sampling_time`. Either may be
	// RFC3339 string or unix-int.
	if len(raw.Timestamp) > 0 {
		t, err := parseTimestamp(raw.Timestamp)
		if err != nil {
			return fmt.Errorf("timestamp: %w", err)
		}
		e.Timestamp = t
	} else if len(raw.SamplingTime) > 0 {
		t, err := parseTimestamp(raw.SamplingTime)
		if err != nil {
			return fmt.Errorf("sampling_time: %w", err)
		}
		e.Timestamp = t
	}

	// Lift flat ICU fields if no nested icu object was provided.
	if e.Domain == DomainICU && e.ICU == nil {
		ic := &ICUPayload{
			SampleType: raw.SampleType,
			VitalSign:  raw.VitalSign,
			Unit:       raw.Unit,
		}
		if raw.Value != nil {
			ic.Value = *raw.Value
		}
		if raw.AlertFlag != nil {
			ic.AlertFlag = *raw.AlertFlag
		}
		if raw.DeviceID != "" {
			e.DevicePH = raw.DeviceID
		}
		e.ICU = ic
	}

	// Lift flat transfusion fields if no nested transfusion object.
	if e.Domain == DomainTransfusion && e.Transfusion == nil {
		e.Transfusion = &TransfusionPayload{
			ABO:   raw.ABO,
			RH:    raw.RH,
			LotID: raw.LotID,
		}
	}

	return nil
}

func parseTimestamp(raw json.RawMessage) (time.Time, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return time.Parse(time.RFC3339, s)
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil {
		return time.Unix(n, 0).UTC(), nil
	}
	return time.Time{}, fmt.Errorf("unsupported timestamp shape: %s", string(raw))
}
