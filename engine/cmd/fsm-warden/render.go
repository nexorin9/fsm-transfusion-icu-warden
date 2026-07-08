// Command fsm-warden — render.go is the M5 timeline-render subcommand.
// It is intentionally minimal at this milestone (task #9): only the
// "render" subcommand exists, and it produces two artefacts:
//
//  1. dist/timeline.json — the canonical TimelineDocument (events +
//     violations + rule_version + province_id). This is what the React
//     Flow SPA reads at runtime via fetch.
//  2. dist/timeline.html — a self-contained Mermaid sequence-diagram
//     fallback. No Node, no Vite, no internet required to view it.
//
// The full `replay / inject / evidence / rules / render` set is
// assembled in task #13 (M9 CLI入口). For now this file owns only
// the render subcommand surface.
//
// Usage:
//
//	fsm-warden render --in samples/transfusion.normal.jsonl \
//	                  --domain transfusion \
//	                  --rules rules/transfusion.default.json \
//	                  --out dist/timeline.json \
//	                  --html dist/timeline.html
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/fsm-warden/engine/internal/fsm"
	"github.com/fsm-warden/engine/internal/ingest"
	"github.com/fsm-warden/engine/internal/render"
)

type renderOptions struct {
	inPath      string
	domain      string
	rulesPath   string
	jsonOut     string
	htmlOut     string
	alsoWebDist bool
}

func runRender(argv []string) error {
	fs := flag.NewFlagSet("render", flag.ContinueOnError)
	in := fs.String("in", "", "input JSONL file (or '-' for stdin)")
	domain := fs.String("domain", "transfusion", "transfusion or icu")
	rules := fs.String("rules", "", "rules JSON path (default: rules/<domain>.default.json)")
	jsonOut := fs.String("out", "dist/timeline.json", "timeline JSON output path")
	htmlOut := fs.String("html", "dist/timeline.html", "Mermaid HTML fallback output path")
	alsoWebDist := fs.Bool("also-web-dist", true, "also copy artefacts to web/dist/ so the React Flow SPA can fetch them")
	if err := fs.Parse(argv); err != nil {
		return err
	}
	if *in == "" {
		return fmt.Errorf("--in is required")
	}
	opts := renderOptions{
		inPath:      *in,
		domain:      *domain,
		rulesPath:   *rules,
		jsonOut:     *jsonOut,
		htmlOut:     *htmlOut,
		alsoWebDist: *alsoWebDist,
	}
	return executeRender(opts)
}

func executeRender(opts renderOptions) error {
	// Resolve rules path.
	rulePath := opts.rulesPath
	if rulePath == "" {
		rulePath = filepath.Join("rules", opts.domain+".default.json")
	}
	r, err := fsm.LoadRules(rulePath)
	if err != nil {
		return fmt.Errorf("load rules: %w", err)
	}

	// Open the input stream.
	var rdr io.Reader
	if opts.inPath == "-" {
		rdr = os.Stdin
	} else {
		f, err := os.Open(opts.inPath)
		if err != nil {
			return err
		}
		defer f.Close()
		rdr = f
	}
	scanner := bufio.NewScanner(rdr)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)

	// Build the cross-domain router with the right rule set per domain.
	var tRules, iRules *fsm.Rules
	if opts.domain == ingest.DomainTransfusion {
		tRules = r
		iRules = r
	} else {
		iRules = r
		tRules = r
	}
	router := fsm.NewCrossDomainRouter(tRules, iRules)

	var rawEvents []ingest.Event
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var ev ingest.Event
		if err := json.Unmarshal(line, &ev); err != nil {
			return fmt.Errorf("parse line: %w", err)
		}
		rawEvents = append(rawEvents, ev)
		router.Accept(ev)
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	router.FinalizeAll()

	// Build the union of violations from the router.
	allViolations := router.Violations()
	allViolations = append(allViolations, router.FinalizeAll()...)

	doc := render.BuildTimeline(opts.inPath, rawEvents, allViolations, r.Version, r.ProvinceID)

	// Write dist/timeline.json.
	if err := writeJSON(opts.jsonOut, doc); err != nil {
		return fmt.Errorf("write %s: %w", opts.jsonOut, err)
	}

	// Write dist/timeline.html (Mermaid fallback).
	if opts.htmlOut != "" {
		html := render.RenderHTML(doc)
		if err := writeFile(opts.htmlOut, html); err != nil {
			return fmt.Errorf("write %s: %w", opts.htmlOut, err)
		}
	}

	// Optionally copy artefacts to web/dist/ so the React Flow SPA
	// (served from web/dist/) can fetch /timeline.json and
	// /timeline.html without any extra setup step.
	if opts.alsoWebDist {
		webJSON := resolveWebPath("web/dist/timeline.json")
		webHTML := resolveWebPath("web/dist/timeline.html")
		if webJSON != "" {
			if err := writeJSON(webJSON, doc); err != nil {
				fmt.Fprintf(os.Stderr, "warning: copy to %s failed: %v\n", webJSON, err)
			}
		}
		if webHTML != "" && opts.htmlOut != "" {
			html := render.RenderHTML(doc)
			if err := writeFile(webHTML, html); err != nil {
				fmt.Fprintf(os.Stderr, "warning: copy to %s failed: %v\n", webHTML, err)
			}
		}
		fmt.Fprintf(os.Stderr, "fsm-warden render: %d events, %d violations → %s (+ %s) [also web/dist/]\n",
			len(doc.Events), len(doc.Violations), opts.jsonOut, opts.htmlOut)
	} else {
		fmt.Fprintf(os.Stderr, "fsm-warden render: %d events, %d violations → %s (+ %s)\n",
			len(doc.Events), len(doc.Violations), opts.jsonOut, opts.htmlOut)
	}
	return nil
}

// resolveWebPath walks up the directory tree from the current working
// directory until it finds an ancestor that contains both a `web/`
// directory and a `rules/` directory (those are uniquely project-root
// markers — `engine/` has only `web/`). It then returns relPath
// anchored at that project root. This makes the subcommand work
// whether invoked via the pre-built binary at the project root, via
// `go run` from `engine/`, or from any nested working directory.
func resolveWebPath(relPath string) string {
	cwd, err := os.Getwd()
	if err != nil {
		return relPath
	}
	dir := cwd
	for i := 0; i < 6; i++ {
		webPath := filepath.Join(dir, "web")
		rulesPath := filepath.Join(dir, "rules")
		if info, err := os.Stat(webPath); err == nil && info.IsDir() {
			if _, err := os.Stat(rulesPath); err == nil {
				return filepath.Join(dir, relPath)
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return filepath.Join(cwd, relPath)
}

func writeJSON(path string, v any) error {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

func writeFile(path, content string) error {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	// Strip trailing newline already present in RenderHTML output
	// (it ends with "</html>\n") — keep it byte-identical.
	if !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	return os.WriteFile(path, []byte(content), 0o644)
}