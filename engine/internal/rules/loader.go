// Package rules is the M7 layer that turns the on-disk JSON rule
// files into a hot-reload-aware, thread-safe *fsm.Rules handle for
// the rest of the engine.
//
// The clinical reality is that rules change between provinces
// (e.g. 广东省 has stricter 双人核对 requirements) and between
// versions (a hospital upgrades its protocol mid-deployment). The
// FSM itself was built to be a thin driver that consults whatever
// *fsm.Rules the caller hands it — this package is the caller that
// makes those hands swap without a restart.
//
// Design choices:
//
//   - sync.RWMutex around the current *fsm.Rules: readers (the event
//     loop) take RLock for a pointer copy which costs almost nothing;
//     writers (reload) take Lock and swap a single pointer.
//
//   - The loader owns a version history (a bounded ring) so that
//     evidence exports can record rule_version_old / rule_version_new
//     during a reload window — required by task #34's WORM journal.
//
//   - The polling watcher (reload.go) mirrors the adapter_loader
//     pattern: same mtime-based polling, fsnotify swap left for a
//     follow-up. Keeping the API identical means callers do not
//     change when the backend does.
//
//   - A WORM (write-once-read-many) journal records every reload
//     to disk in append-only JSONL format. See worm_journal.go.
//     The journal is opt-in: a Loader constructed via NewLoader
//     has no journal; use SetWORMJournal to attach one. This
//     keeps unit tests on a fresh repo fast (no filesystem I/O
//     per test) while still giving the production engine the
//     audit trail task #34's spec demands.
package rules

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fsm-warden/engine/internal/fsm"
)

// ErrNoRulesLoaded is returned by Reload / Current when callers
// invoke the API before any rule file has been loaded. Distinct from
// a parse error so the CLI can print a friendlier message.
var ErrNoRulesLoaded = errors.New("rules: no rules loaded yet")

// Loader is the thread-safe handle to the currently-active *fsm.Rules.
//
// Concurrent readers (Accept on every event) take RLock just long
// enough to copy the pointer; concurrent writers (Watch / LoadFromFile)
// take Lock and atomically swap. The pointer-swap pattern is the
// canonical "single-writer many-readers" idiom in Go and avoids the
// stuttering that would come with copying a multi-KB Rules struct
// on every event.
type Loader struct {
	mu sync.RWMutex

	// current is the active rule set. nil only between construction
	// and the first LoadFromFile call; never nil during a running
	// engine that has loaded at least one rule file.
	current *fsm.Rules
	// currentPath is the file the active rule set was loaded from.
	// Empty iff current == nil.
	currentPath string

	// domain is the domain (transfusion / icu) the loader is bound
	// to. ProvinceRouter uses one Loader per (domain, province_id).
	domain string

	// provinceID is the active province tag (DEFAULT / GD / ...).
	provinceID string

	// history is a bounded ring of past (path, loaded_at) snapshots
	// so evidence export can record the reload window. The default
	// capacity is 16 — enough for a typical shift hand-over audit.
	history    []HistoryEntry
	historyCap int

	// reloadCount is incremented on every LoadFromFile attempt
	// (success or failure). Tests assert against this counter.
	reloadCount atomic.Uint64

	// lastErr is the most recent LoadFromFile error. Cleared on
	// next successful load. Read by evidence export for the
	// rule_reload_status field.
	lastErr error
	// lastReloadAt is the timestamp of the most recent reload.
	lastReloadAt time.Time

	// worm is the optional WORM journal (write-once-read-many
	// audit log of every reload). nil means "no journal"; the
	// default NewLoader leaves it nil so unit tests don't touch
	// the filesystem. Production code attaches one via
	// SetWORMJournal.
	worm *WORMJournal

	// operatorPH / devicePH are optional placeholder tokens
	// stamped on every WORM record. They are NOT the operator
	// the rule edits — those go in the HistoryEntry. They are
	// the operator / device who triggered this loader (i.e. the
	// process-level metadata). Empty by default.
	operatorPH string
	devicePH   string
}

// HistoryEntry captures one reload event for audit logs. The
// evidence exporter (M6) reads these to populate
// rule_version_old / rule_version_new.
type HistoryEntry struct {
	Path        string    `json:"path"`
	ProvinceID  string    `json:"province_id"`
	Domain      string    `json:"domain"`
	Version     string    `json:"version"`
	LoadedAt    time.Time `json:"loaded_at"`
	OK          bool      `json:"ok"`
	ErrSummary  string    `json:"err_summary,omitempty"`
}

// NewLoader constructs an empty Loader. domain/provinceID are
// metadata only — the loader does not enforce they match the rule
// file's `domain` / `province_id` fields (those live inside the
// JSON), but evidence export uses them to label which channel the
// reload belongs to.
func NewLoader(domain, provinceID string) *Loader {
	return &Loader{
		domain:     domain,
		provinceID: provinceID,
		historyCap: 16,
		history:    make([]HistoryEntry, 0, 16),
	}
}

// Current returns the active *fsm.Rules. Safe for concurrent calls.
// Returns (nil, "") if nothing has been loaded yet — callers must
// handle that as "use defaults" or "fail fast" per their own policy.
func (l *Loader) Current() (*fsm.Rules, string) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.current, l.currentPath
}

// CurrentPath returns the file the active rule set was loaded from.
func (l *Loader) CurrentPath() string {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.currentPath
}

// CurrentVersion returns just the version field, with the province
// ID. Convenience for evidence export.
func (l *Loader) CurrentVersion() (version, provinceID string) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.current == nil {
		return "", l.provinceID
	}
	return l.current.Version, l.provinceID
}

// ProvinceID returns the configured province_id. Stable even before
// any LoadFromFile call.
func (l *Loader) ProvinceID() string {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.provinceID
}

// Domain returns the configured domain. Stable even before any
// LoadFromFile call.
func (l *Loader) Domain() string {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.domain
}

// ReloadCount returns the total number of LoadFromFile attempts
// (including failures). Useful for benchmark / e2e assertions.
func (l *Loader) ReloadCount() uint64 {
	return l.reloadCount.Load()
}

// History returns a copy of the reload history. Most recent first.
func (l *Loader) History() []HistoryEntry {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := make([]HistoryEntry, len(l.history))
	// Reverse-copy so callers see newest first.
	for i, h := range l.history {
		out[len(l.history)-1-i] = h
	}
	return out
}

// LastReloadAt returns the timestamp of the most recent successful
// reload. Zero value if no reload has happened.
func (l *Loader) LastReloadAt() time.Time {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.lastReloadAt
}

// LoadFromFile reads and parses a rule file, then atomically swaps
// it in as the active rule set.
//
// Behaviour contract (the failure-recovery spirit the rest of the
// engine relies on):
//
//   - File missing or unreadable → return error, KEEP previous rule set.
//   - File present but malformed JSON → return error, KEEP previous.
//   - File parses and validates → swap pointer, append to history.
//
// This is the "never crash the running engine" property applied to
// rules: an IT engineer who fat-fingers a JSON comma should not
// take down the transfusion checker. They get a stderr message,
// the old rules keep working, and the evidence export records
// `last_err` so the next day-shift handover knows what happened.
//
// WORM journal: when a WORM journal is attached (see
// SetWORMJournal), every LoadFromFile attempt — success AND
// failure — is recorded as a JSONL line. Failure records have
// `ok: false` and the `err_summary` field populated. This
// satisfies task #34's spec: "规则文件 hash 写入 WORM journal —
// 满足飞检审计「规则版本变更期间发生的可疑事件」留痕诉求".
func (l *Loader) LoadFromFile(path string) error {
	l.reloadCount.Add(1)

	// Capture the previous version before swap so the history entry
	// can record "we moved from v1 to v2".
	l.mu.RLock()
	prevVer := ""
	if l.current != nil {
		prevVer = l.current.Version
	}
	l.mu.RUnlock()

	r, err := fsm.LoadRules(path)
	if err != nil {
		l.recordHistory(path, prevVer, false, err.Error())
		l.mu.Lock()
		l.lastErr = err
		l.mu.Unlock()
		// WORM journal: record the failure so an auditor can
		// see "yes, we tried to load v2; it was malformed; the
		// engine kept v1 in production". The err_summary is
		// capped to 256 chars in WORMJournal.Append.
		l.appendWORM(WORMRecord{
			Path:            path,
			RuleVersion:     "",
			RuleVersionOld:  prevVer,
			Domain:          l.domain,
			ProvinceID:      l.provinceID,
			Trigger:         TriggerExplicit,
			OK:              false,
			ErrSummary:      err.Error(),
			OperatorPH:      l.operatorPH,
			DevicePH:        l.devicePH,
		})
		return fmt.Errorf("parse rules %s: %w", path, err)
	}

	// Compute the rule file hash BEFORE the swap so a WORM record
	// captures the bytes the engine actually validated.
	ruleHash, hashErr := hashFile(path)

	l.mu.Lock()
	l.current = r
	l.currentPath = path
	l.lastErr = nil
	l.lastReloadAt = time.Now()
	l.mu.Unlock()
	l.recordHistory(path, r.Version, true, "")
	l.appendWORM(WORMRecord{
		Path:            path,
		RuleHash:        ruleHash,
		RuleVersion:     r.Version,
		RuleVersionOld:  prevVer,
		Domain:          l.domain,
		ProvinceID:      l.provinceID,
		Trigger:         TriggerExplicit,
		OK:              true,
		ErrSummary:      hashErrMessage(hashErr),
		OperatorPH:      l.operatorPH,
		DevicePH:        l.devicePH,
	})
	return nil
}

// Reload re-reads the currently-loaded rule file. Convenience for
// the CLI subcommand `fsm-warden rules reload` which fires on
// signal / SIGHUP without knowing the file path.
func (l *Loader) Reload() error {
	p := l.CurrentPath()
	if p == "" {
		return ErrNoRulesLoaded
	}
	return l.LoadFromFile(p)
}

// recordHistory appends to the bounded ring. Must be called with
// the lock NOT held (it takes it itself).
func (l *Loader) recordHistory(path, prevVer string, ok bool, errSummary string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry := HistoryEntry{
		Path:       path,
		ProvinceID: l.provinceID,
		Domain:     l.domain,
		Version:    prevVer,
		LoadedAt:   time.Now(),
		OK:         ok,
		ErrSummary: errSummary,
	}
	if l.current != nil && ok {
		// For successful loads, populate the version with the
		// new (post-swap) version. The caller passes the previous
		// version via prevVer; we patch the new one in after swap.
		entry.Version = l.current.Version
	}
	l.history = append(l.history, entry)
	if len(l.history) > l.historyCap {
		// Drop oldest.
		l.history = l.history[len(l.history)-l.historyCap:]
	}
}

// SetWORMJournal attaches a WORM journal to this loader. Subsequent
// LoadFromFile calls (and the Reload convenience wrapper) will
// append one JSONL record per attempt. Pass nil to detach.
//
// The journal is shared across all Loaders that call SetWORMJournal
// with the same instance — typical for "one journal per process,
// many Loaders per (domain, province_id) pair".
func (l *Loader) SetWORMJournal(j *WORMJournal) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.worm = j
}

// SetOperator stamps an operator_id_placeholder on every WORM record
// this loader emits. Useful when a hospital runs multiple shift
// operators against the same engine and wants the journal to record
// "who triggered the reload, if a human did".
func (l *Loader) SetOperator(operatorPH string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.operatorPH = operatorPH
}

// SetDevice stamps a device_id_placeholder on every WORM record
// this loader emits. Pair with SetOperator.
func (l *Loader) SetDevice(devicePH string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.devicePH = devicePH
}

// appendWORM is the safe wrapper around WORMJournal.Append. nil
// journal is a no-op (production builds may not have a journal
// attached; tests opt in).
func (l *Loader) appendWORM(rec WORMRecord) {
	if l.worm == nil {
		return
	}
	// Errors are intentionally swallowed: a journal write failure
	// (disk full, permission revoked) must NOT propagate to the
	// caller, because LoadFromFile has already swapped the rule
	// set and the operator expects a success return. We do log
	// the failure to stderr for human observability; the journal
	// itself stays "best-effort".
	if _, err := l.worm.Append(rec); err != nil {
		fmt.Fprintf(os.Stderr, "rules: worm journal append failed: %v\n", err)
	}
}

// hashErrMessage turns a hash failure into a short summary suitable
// for the WORM record's err_summary field. nil → empty string.
func hashErrMessage(err error) string {
	if err == nil {
		return ""
	}
	return "rule_hash: " + err.Error()
}