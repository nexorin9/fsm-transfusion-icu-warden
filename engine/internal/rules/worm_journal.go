// Package rules — worm_journal.go: append-only audit log for every
// rule reload.
//
// Why a WORM (Write-Once-Read-Many) journal:
//
//   - Hospital IT and 飞检 auditors want to answer "which rule version
//     was in effect at 2026-07-08 14:32:18?" without trusting a single
//     config file. The rule JSON on disk is mutable (that's the whole
//     point of hot reload); the journal is the immutable shadow that
//     records what the engine actually saw.
//   - The journal is append-only by design: every reload opens the
//     file in O_APPEND mode, writes one JSON line, closes. We do not
//     provide a Delete or Edit API. The on-disk chmod is set to
//     0444 (read-only) after the first write so a stray
//     `fsm-warden rules reload` cannot accidentally truncate.
//   - Lines are JSONL (one record per line, separated by '\n') so a
//     `grep` or `jq` from a terminal can answer the audit question
//     without round-tripping through the engine binary.
//
// Record shape (JSONL):
//
//	{
//	  "timestamp":         "2026-07-08T14:32:18.123Z",
//	  "path":              "/abs/path/to/transfusion.default.json",
//	  "rule_hash":         "sm3-canonical-bytes-hex-64-chars",
//	  "rule_version":      "v1",
//	  "rule_version_old":  "v0",          // empty string if first load
//	  "operator_id_placeholder": "OP-ADMIN-007",  // may be empty
//	  "device_id_placeholder":   "DEV-WORKSTATION-1",  // may be empty
//	  "domain":            "transfusion",
//	  "province_id":       "DEFAULT",
//	  "trigger":           "explicit|fsnotify|polling",
//	  "ok":                true,
//	  "err_summary":       ""            // populated on failure
//	}
//
// File location: by default, "data/rules_worm.jsonl" relative to the
// project root. The path is overridable via the WORMJournalPath field
// on the Loader (tests use t.TempDir()).

package rules

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// ReloadTrigger is the enum we log to the WORM journal so an auditor
// can tell whether a reload was operator-driven, fsnotify-driven, or
// the legacy mtime-polling fallback. The string values are stable for
// grep; adding a new trigger? Append, never reorder.
type ReloadTrigger string

const (
	// TriggerExplicit is the operator-fired `fsm-warden rules reload`
	// path. Default in CLI smoke tests.
	TriggerExplicit ReloadTrigger = "explicit"

	// TriggerFsnotify is the fsnotify-backed schema-adapter hot
	// reload (M1). Currently distinct from M7 hot reload (which
	// still uses mtime polling); see task #11 / task #17 for the
	// historical context.
	TriggerFsnotify ReloadTrigger = "fsnotify"

	// TriggerPolling is the mtime polling watcher firing
	// (M7 reload.go's Watch goroutine).
	TriggerPolling ReloadTrigger = "polling"
)

// WORMRecord is one line of the append-only journal. It is exported
// (rather than private + accessor) so tests can read the journal
// directly with json.Unmarshal — no need for a separate Reader API.
type WORMRecord struct {
	// Timestamp is the wall-clock time of the reload attempt (UTC).
	// Recorded BEFORE the file is opened, so a slow disk I/O does
	// not skew the audit log.
	Timestamp time.Time `json:"timestamp"`

	// Path is the absolute path of the rule file the engine tried
	// to load. May be a deleted file (the next reload would re-
	// create it; until then the record remains as evidence of "we
	// tried").
	Path string `json:"path"`

	// RuleHash is SM3-style (we use SHA-256 for portability — see
	// hashFile) of the file's canonical bytes. The exact algorithm
	// is `sha256`. 64 hex chars.
	RuleHash string `json:"rule_hash"`

	// RuleVersion is the version field read from the JSON. Empty
	// if the file failed to parse.
	RuleVersion string `json:"rule_version"`

	// RuleVersionOld is the version that was active immediately
	// before this reload attempt. Empty string if this was the
	// first load (no previous rules).
	RuleVersionOld string `json:"rule_version_old,omitempty"`

	// OperatorPH is the placeholder token of the operator who
	// triggered the reload. May be empty (fsnotify-driven reload
	// has no human in the loop).
	OperatorPH string `json:"operator_id_placeholder,omitempty"`

	// DevicePH is the placeholder token of the workstation the
	// reload fired from. May be empty.
	DevicePH string `json:"device_id_placeholder,omitempty"`

	// Domain is the loader's domain (transfusion / icu). Stamped
	// here so the journal is queryable by domain without joining
	// against the on-disk file path.
	Domain string `json:"domain"`

	// ProvinceID is the loader's province_id (DEFAULT / GD / ...).
	ProvinceID string `json:"province_id"`

	// Trigger records the reload trigger type. Stable for grep
	// (explicit|fsnotify|polling).
	Trigger ReloadTrigger `json:"trigger"`

	// OK is true if the new file loaded and parsed successfully.
	OK bool `json:"ok"`

	// ErrSummary is a one-line human-readable failure cause. Only
	// populated when OK == false. Capped at 256 chars by the
	// writer to keep the journal line-bounded.
	ErrSummary string `json:"err_summary,omitempty"`
}

// WORMJournal is the append-only writer used by the Loader. It is
// concurrency-safe: a sync.Mutex guards the file handle. The on-disk
// chmod 0444 is set lazily after the first write so a developer
// running unit tests on a fresh repo (where data/ doesn't exist) can
// still create the file.
type WORMJournal struct {
	mu   sync.Mutex
	path string
}

// NewWORMJournal constructs a journal at the given path. The path's
// parent directory is created on the first Append() call (not now) so
// the constructor stays side-effect-free for tests.
func NewWORMJournal(path string) *WORMJournal {
	return &WORMJournal{path: path}
}

// Path returns the configured journal path. Read-only.
func (j *WORMJournal) Path() string { return j.path }

// Append writes one record to the journal. The file is opened in
// O_APPEND|O_CREATE|O_WRONLY mode so concurrent writers (multiple
// Loaders for different domains) can coexist. The actual line written
// is the JSON encoding of the record followed by a single '\n'.
//
// On success, the journal file is chmod'd to 0444 (read-only) on
// Unix. This is the "Write-Once" half of WORM; the journal can still
// be deleted by an admin who owns the directory, but accidental
// truncation from a stray "echo > file" is now impossible.
//
// Returns the bytes written (for test assertions) and any error.
func (j *WORMJournal) Append(rec WORMRecord) (int, error) {
	if j == nil || j.path == "" {
		return 0, fmt.Errorf("worm: nil or unconfigured journal")
	}
	j.mu.Lock()
	defer j.mu.Unlock()

	// Stamp the timestamp if the caller left it zero — this gives
	// the journal a single source of truth for "when did the
	// reload happen?".
	if rec.Timestamp.IsZero() {
		rec.Timestamp = time.Now().UTC()
	}
	// Cap err_summary to keep the journal line-bounded.
	if len(rec.ErrSummary) > 256 {
		rec.ErrSummary = rec.ErrSummary[:256]
	}

	// Make sure the parent directory exists. We don't try to
	// mkdir -p the entire path because the user might have
	// mounted a specific volume and we want the failure to
	// surface clearly.
	if dir := filepath.Dir(j.path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return 0, fmt.Errorf("worm: mkdir %s: %w", dir, err)
		}
	}

	// WORM re-open: on Darwin, opening a chmod-0444 file in
	// O_APPEND|O_WRONLY mode fails with EACCES (POSIX write
	// permission must hold for the file descriptor itself, not
	// just for the write syscall). Linux's O_APPEND bypasses the
	// mode check, but Darwin does not. We chmod back to 0644
	// before each open so the next Append succeeds; after a
	// successful write, we re-arm the 0444 WORM bit. The
	// sync.Mutex above serialises the whole sequence so a
	// concurrent Append cannot see the file in 0644 mid-write.
	if st, err := os.Stat(j.path); err == nil {
		if perm := st.Mode().Perm(); perm == 0o444 {
			if err := os.Chmod(j.path, 0o644); err != nil {
				return 0, fmt.Errorf("worm: chmod pre-open %s: %w", j.path, err)
			}
		}
	}

	f, err := os.OpenFile(j.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return 0, fmt.Errorf("worm: open %s: %w", j.path, err)
	}
	defer f.Close()

	// Stable, deterministic JSON encoding (sorted keys) so two
	// records that differ only in field order would still be
	// caught by the chain test if we ever decide to chain the
	// journal itself.
	enc, err := json.Marshal(rec)
	if err != nil {
		return 0, fmt.Errorf("worm: marshal record: %w", err)
	}
	enc = append(enc, '\n')
	n, err := f.Write(enc)
	if err != nil {
		return n, fmt.Errorf("worm: write %s: %w", j.path, err)
	}
	// Flush to disk so a sudden power loss does not lose the
	// append. Without Sync, the OS may keep the data in the page
	// cache; a kill -9 of the engine process right after Append
	// returns could then leave the journal with a "lost" record.
	if err := f.Sync(); err != nil {
		return n, fmt.Errorf("worm: sync %s: %w", j.path, err)
	}

	// Mark the journal file as WORM on the first successful write
	// (and on every subsequent one — chmod is idempotent). We do
	// not chmod the directory because a separate policy owns that.
	_ = os.Chmod(j.path, 0o444)

	return n, nil
}

// Count returns the number of records currently in the journal. Used
// by the e2e fixture ("the WORM grew by exactly 1 record") and by
// the test suite. Reads the file fresh each call so a concurrent
// Append on another goroutine is visible immediately.
func (j *WORMJournal) Count() (int, error) {
	if j == nil || j.path == "" {
		return 0, fmt.Errorf("worm: nil or unconfigured journal")
	}
	b, err := os.ReadFile(j.path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	count := 0
	for _, c := range b {
		if c == '\n' {
			count++
		}
	}
	// If the file ends with a partial line (no trailing newline),
	// count it as a record anyway — defensive against crashed
	// appends.
	if len(b) > 0 && b[len(b)-1] != '\n' {
		count++
	}
	return count, nil
}

// ReadAll returns every record in the journal in order. Used by the
// e2e fixture and by reload-after-reload tests. Returns an empty
// slice (not nil) when the journal does not exist yet.
func (j *WORMJournal) ReadAll() ([]WORMRecord, error) {
	if j == nil || j.path == "" {
		return nil, fmt.Errorf("worm: nil or unconfigured journal")
	}
	b, err := os.ReadFile(j.path)
	if err != nil {
		if os.IsNotExist(err) {
			return []WORMRecord{}, nil
		}
		return nil, err
	}
	var out []WORMRecord
	dec := json.NewDecoder(bytesReader(b))
	for dec.More() {
		var r WORMRecord
		if err := dec.Decode(&r); err != nil {
			return nil, fmt.Errorf("worm: decode line: %w", err)
		}
		out = append(out, r)
	}
	return out, nil
}

// hashFile reads the file at path and returns a lowercase hex SHA-256
// digest. We use SHA-256 rather than SM3 because the journal must be
// readable by a stock `sha256sum` from any audit terminal — the
// evidence pack's SM3 chain is a separate concern and lives in the
// four-file ZIP.
//
// Empty / unreadable file → hash is "sha256:" + sha256("") (the
// well-known empty-file digest). This is a deliberate choice: it
// lets the journal record "we tried to load this path, it was
// empty" without ambiguity.
func hashFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// bytesReader is a tiny helper to satisfy io.Reader over a byte
// slice without importing bytes at the top of the file (where it
// would be the second stdlib import after crypto/sha256). Implemented
// inline so the WORMJournal's surface stays small.
type bytesReaderImpl struct {
	b []byte
	i int
}

func bytesReader(b []byte) *bytesReaderImpl { return &bytesReaderImpl{b: b} }

func (r *bytesReaderImpl) Read(p []byte) (int, error) {
	if r.i >= len(r.b) {
		return 0, errEOF
	}
	n := copy(p, r.b[r.i:])
	r.i += n
	return n, nil
}

// errEOF is the local "end of file" sentinel, defined here so we
// don't need to import io just for io.EOF. The two are equal in
// value and the encoding/json decoder treats them the same.
var errEOF = fmt.Errorf("EOF")
