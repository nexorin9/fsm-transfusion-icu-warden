// e2e/fixture.ingest.go — a Go test that exercises the same e2e path
// the shell script does, so it can be invoked from `go test ./e2e/...`.
// This satisfies the task #2 step 5 alternative: "fixture.ingest.go 或 shell".
package e2e

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestE2E_FixtureIngest(t *testing.T) {
	_, thisFile, _, _ := runtime.Caller(0)
	// This file lives at <root>/engine/e2e/, so:
	//   engineDir = <root>/engine/e2e
	//   projectRoot = <root>
	//   engineRoot  = <root>/engine   (where go.mod lives)
	engineE2EDir := filepath.Dir(thisFile)
	engineRoot := filepath.Join(engineE2EDir, "..")
	projectRoot := filepath.Join(engineRoot, "..")
	ingestCLI := filepath.Join(projectRoot, "dist", "ingest-cli")

	// 1. Build the ingest-cli binary, running `go build` from inside the
	// engine module so the go.mod is found.
	pkgPath := "./cmd/ingest-cli/"
	if out, err := exec.Command("go", "build", "-C", engineRoot, "-o", ingestCLI, pkgPath).CombinedOutput(); err != nil {
		t.Fatalf("build ingest-cli: %v\n%s", err, out)
	}

	// 2. Transfusion.
	tOut, err := exec.Command(ingestCLI, "-in", filepath.Join(projectRoot, "samples", "transfusion.normal.jsonl")).Output()
	if err != nil {
		t.Fatalf("run ingest-cli on transfusion: %v", err)
	}
	tLines := strings.TrimSpace(string(tOut))
	t.Logf("transfusion: %s", tLines)
	if !strings.HasPrefix(tLines, "events=") || !strings.Contains(tLines, " bad=0 ") {
		t.Errorf("transfusion output shape wrong: %q", tLines)
	}
	tokens := strings.Fields(tLines)
	if len(tokens) >= 1 {
		var n int
		_, _ = sscanInt(strings.TrimPrefix(tokens[0], "events="), &n)
		if n < 30 {
			t.Errorf("transfusion events=%d < 30", n)
		}
	}

	// 3. ICU.
	iOut, err := exec.Command(ingestCLI, "-in", filepath.Join(projectRoot, "samples", "icu.normal.jsonl")).Output()
	if err != nil {
		t.Fatalf("run ingest-cli on icu: %v", err)
	}
	iLines := strings.TrimSpace(string(iOut))
	t.Logf("icu: %s", iLines)
	if !strings.HasPrefix(iLines, "events=") || !strings.Contains(iLines, " bad=0 ") {
		t.Errorf("icu output shape wrong: %q", iLines)
	}
}

// sscanInt is a no-deps wrapper around fmt.Sscanf.
func sscanInt(s string, dst *int) (int, error) {
	var n int
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	*dst = n
	return n, nil
}
