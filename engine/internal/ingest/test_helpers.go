package ingest

import (
	"encoding/json"
	"time"
)

// timeT is a local alias so test files can refer to "time" without the
// stdlib name clashing with our parseTimestamp helper conceptually.
type timeT = time.Time

// jsonUnmarshal is a thin wrapper kept so tests can use the same JSON
// implementation as the production decoder and so we can later swap in
// a strict-mode parser if needed.
func jsonUnmarshal(data []byte, v any) error {
	return json.Unmarshal(data, v)
}

// parseTimeRFC3339 is the helper tests use; the production code uses
// parseTimestamp which also handles unix-int. Tests stick to the spec-
// mandated RFC3339 form.
func parseTimeRFC3339(s string) (time.Time, error) {
	return time.Parse(time.RFC3339, s)
}
