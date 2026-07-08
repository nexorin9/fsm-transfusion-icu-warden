// exec_helper_test.go — small wrapper around os/exec used by the
// cross-stack integration test. The test runs the pre-built
// fsm-warden CLI (at /tmp/fsm-warden, built by the engine's
// Makefile) so we exercise the *real* router rather than a re-
// implementation.
package tests

import (
	"bytes"
	"os/exec"
	"testing"
)

type execCmd struct {
	bin   string
	args  []string
	dir   string
}

// newExec builds an exec command. dir may be empty, in which case
// the binary runs in the current process's CWD.
func newExec(t *testing.T, bin string, args ...string) *execCmd {
	t.Helper()
	return &execCmd{bin: bin, args: args}
}

// runIn runs the command in the given working directory. It returns
// stdout, stderr, and the error from cmd.Run().
func (c *execCmd) runIn(dir string) (string, string, error) {
	cmd := exec.Command(c.bin, c.args...)
	if dir != "" {
		cmd.Dir = dir
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}
