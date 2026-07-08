// Command fsm-warden — rules.go: the M7 rule hot-reload / status
// subcommands. Three surfaces live here:
//
//  1. `fsm-warden rules reload --rules <path>` — read a fresh rule
//     file, atomically swap it into the in-memory Loader. On failure,
//     keep the previous rules intact (NEVER crash the running engine).
//
//     `fsm-warden rules reload --adapter <path>` — same shape, but
//     for the schema-adapter layer (M1). The two reload paths share
//     the trigger mechanism; a Reason tag distinguishes them in the
//     WORM journal.
//
//  2. `fsm-warden rules status` — print a JSON snapshot of every
//     Loader the router knows about (current version, reload count,
//     last reload timestamp, file path).
//
//  3. `fsm-warden rules which --domain X [--province_id Y]` — show
//     the resolved rule file path for a (domain, province_id) pair,
//     without loading it. Useful for ops debugging.
//
// Usage:
//
//	fsm-warden rules reload --rules rules/transfusion.GD.json
//	fsm-warden rules reload --adapter rules/schema_adapter/vendor_a.json
//	fsm-warden rules status --rules-dir rules
//	fsm-warden rules which --domain transfusion --province_id GD
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/fsm-warden/engine/internal/ingest"
	"github.com/fsm-warden/engine/internal/rules"
)

type rulesReloadOptions struct {
	rulesPath   string
	adapterPath string
	rulesDir    string
	domain      string
	province    string
	watch       bool
}

func runRules(argv []string) error {
	if len(argv) < 1 {
		return fmt.Errorf("rules subcommand requires: reload | status | which")
	}
	switch argv[0] {
	case "reload":
		return runRulesReload(argv[1:])
	case "status":
		return runRulesStatus(argv[1:])
	case "which":
		return runRulesWhich(argv[1:])
	default:
		return fmt.Errorf("unknown rules subcommand %q (supported: reload, status, which)", argv[0])
	}
}

func runRulesReload(argv []string) error {
	fs := flag.NewFlagSet("rules reload", flag.ContinueOnError)
	rulesPath := fs.String("rules", "", "path to new rule JSON (mutually exclusive with --adapter)")
	adapterPath := fs.String("adapter", "", "path to new schema-adapter JSON (M1 hot-reload; mutually exclusive with --rules)")
	rulesDir := fs.String("rules-dir", "rules", "rules directory for ProvinceRouter (default 'rules')")
	domain := fs.String("domain", "transfusion", "domain for ProvinceRouter resolution (default 'transfusion')")
	province := fs.String("province_id", "DEFAULT", "province_id for ProvinceRouter (default 'DEFAULT')")
	watch := fs.Bool("watch", false, "after explicit reload, keep watcher alive (fsnotify) until SIGTERM")
	if err := fs.Parse(argv); err != nil {
		return err
	}
	opts := rulesReloadOptions{
		rulesPath:   *rulesPath,
		adapterPath: *adapterPath,
		rulesDir:    *rulesDir,
		domain:      *domain,
		province:    *province,
		watch:       *watch,
	}
	return executeRulesReload(opts)
}

func executeRulesReload(opts rulesReloadOptions) error {
	// --adapter and --rules are mutually exclusive. A single CLI
	// invocation is either "reload the rules layer" or "reload the
	// schema-adapter layer"; never both. This keeps the WORM
	// journal unambiguous.
	if opts.adapterPath != "" && opts.rulesPath != "" {
		return fmt.Errorf("--adapter and --rules are mutually exclusive")
	}
	if opts.adapterPath != "" {
		return executeAdapterReload(opts)
	}
	return executeRulesReloadRules(opts)
}

// executeRulesReloadRules handles the M7 rule hot-reload path.
func executeRulesReloadRules(opts rulesReloadOptions) error {
	router := rules.NewProvinceRouter(opts.rulesDir)
	loader, err := router.Get(opts.domain, opts.province)
	if err != nil {
		return fmt.Errorf("init loader: %w", err)
	}
	// Attach a WORM journal for this load so task #34's
	// "规则文件 hash 写入 WORM journal"留痕 contract is honoured
	// without operators having to remember the flag. The journal
	// is at <project>/data/rules_worm.jsonl, where <project> is
	// the parent of the engine/ directory we are typically
	// running from. The CWD when `go run` fires is `engine/`,
	// so one filepath.Dir gives us the project root.
	cwd := mustAbs(".")
	projectRoot := filepath.Dir(cwd)
	journalPath := filepath.Join(projectRoot, "data", "rules_worm.jsonl")
	journal := rules.NewWORMJournal(journalPath)
	loader.SetWORMJournal(journal)

	// If --rules is empty, just reload the current path (the same
	// behaviour as `fsm-warden rules reload` without args).
	if opts.rulesPath == "" {
		if err := loader.Reload(); err != nil {
			return fmt.Errorf("reload current: %w", err)
		}
	} else {
		abs, err := filepath.Abs(opts.rulesPath)
		if err != nil {
			return fmt.Errorf("resolve --rules: %w", err)
		}
		if err := loader.LoadFromFile(abs); err != nil {
			return fmt.Errorf("load from %s: %w", abs, err)
		}
	}
	snap := loader.History()
	ver, _ := loader.CurrentVersion()
	count, _ := journal.Count()
	fmt.Fprintf(os.Stderr, "fsm-warden rules reload: domain=%s province=%s version=%s reload_count=%d history_len=%d worm_records=%d worm_path=%s\n",
		opts.domain, opts.province, ver, loader.ReloadCount(), len(snap), count, journalPath)
	return nil
}

// mustAbs is a small helper that calls filepath.Abs and panics on
// error. filepath.Abs can only fail when Getwd fails, which is
// almost never in production; the panic is a deliberate tripwire
// so the call site is short. Used only for deriving project paths
// that are then passed to NewWORMJournal.
func mustAbs(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		panic(fmt.Errorf("rules reload: abs %s: %w", p, err))
	}
	return abs
}

// executeAdapterReload handles the M1 schema-adapter hot-reload path.
// It opens an fsnotify-backed watcher on the adapter's parent
// directory (or the explicit --adapter file's parent) and waits for
// the user to send SIGTERM. If --watch is not set, it performs a
// one-shot reload and exits — matching the contract documented in
// the spec.md MVP for the CLI surface.
func executeAdapterReload(opts rulesReloadOptions) error {
	abs, err := filepath.Abs(opts.adapterPath)
	if err != nil {
		return fmt.Errorf("resolve --adapter: %w", err)
	}
	if _, err := os.Stat(abs); err != nil {
		return fmt.Errorf("adapter path %s: %w", abs, err)
	}

	// Build the watcher. The watch directory is the parent of the
	// explicit --adapter file; the explicitPath filter limits the
	// reloads to that one file.
	watchDir := filepath.Dir(abs)
	stats := ingest.NewHotLoadRecorder()
	hot := ingest.NewFsHotLoader(watchDir, abs, stats)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := hot.Start(ctx); err != nil {
		return fmt.Errorf("start fsnotify watcher: %w", err)
	}
	defer hot.Stop()

	// One-shot: also force a reload of the explicit file right
	// now, so the caller doesn't have to wait for an fsnotify
	// event. This matches the original "explicit CLI" semantics.
	dur, err := ingest.ReloadAdapter(hot, abs)
	if err != nil {
		return fmt.Errorf("explicit reload %s: %w", abs, err)
	}
	fmt.Fprintf(os.Stderr, "fsm-warden rules reload --adapter: path=%s reload_count=%d duration_ms=%d reason=cli\n",
		abs, hot.ReloadCount(), dur.Milliseconds())

	// Also push a "kicked by CLI" event into the watcher's
	// channel so the WORM journal records both the explicit
	// reload AND the fsnotify-driven one (the latter will fire
	// only if the file was actually changed on disk after the
	// explicit reload).
	select {
	case hot.ReloadChan() <- abs:
	default:
	}

	if !opts.watch {
		// Give the watcher ~50 ms to record the event, then
		// exit. The hot path is non-blocking so this is just
		// for log ordering.
		time.Sleep(50 * time.Millisecond)
		return nil
	}

	// Long-lived mode: wait for SIGTERM (or SIGINT). The watcher
	// is already running in its own goroutine; we just block on
	// the signal channel.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	<-sigCh
	fmt.Fprintln(os.Stderr, "fsm-warden rules reload --adapter: shutting down")
	return nil
}

func runRulesStatus(argv []string) error {
	fs := flag.NewFlagSet("rules status", flag.ContinueOnError)
	rulesDir := fs.String("rules-dir", "rules", "rules directory (default 'rules')")
	if err := fs.Parse(argv); err != nil {
		return err
	}
	router := rules.NewProvinceRouter(*rulesDir)
	snap := router.Snapshot()
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(snap)
}

func runRulesWhich(argv []string) error {
	fs := flag.NewFlagSet("rules which", flag.ContinueOnError)
	rulesDir := fs.String("rules-dir", "rules", "rules directory (default 'rules')")
	domain := fs.String("domain", "transfusion", "domain (default 'transfusion')")
	province := fs.String("province_id", "DEFAULT", "province_id for ProvinceRouter (default 'DEFAULT')")
	if err := fs.Parse(argv); err != nil {
		return err
	}
	router := rules.NewProvinceRouter(*rulesDir)
	p, err := router.ResolvePath(*domain, *province)
	if err != nil {
		return fmt.Errorf("resolve: %w", err)
	}
	fmt.Println(p)
	return nil
}
