package cli

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestCommandTree(t *testing.T) {
	root := newRootCmd()
	for _, name := range []string{"onboard", "sync-visa-db", "collect", "match", "apply", "status"} {
		cmd, _, err := root.Find([]string{name})
		if err != nil || cmd.Name() != name {
			t.Errorf("subcommand %q is not registered (err: %v)", name, err)
		}
	}
}

func TestStubsReturnNotImplemented(t *testing.T) {
	// Drop a command from this list as soon as it gets a real implementation.
	stubs := []string{"onboard", "sync-visa-db", "collect", "match", "apply", "status"}
	for _, name := range stubs {
		t.Run(name, func(t *testing.T) {
			root := newRootCmd()
			root.SetOut(io.Discard)
			root.SetErr(io.Discard)
			root.SetArgs([]string{name})
			if err := root.ExecuteContext(t.Context()); !errors.Is(err, errNotImplemented) {
				t.Fatalf("got error %v, want errNotImplemented", err)
			}
		})
	}
}

func TestVersionFlag(t *testing.T) {
	root := newRootCmd()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"--version"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("--version: %v", err)
	}
	if !strings.Contains(out.String(), version) {
		t.Errorf("--version printed %q, want it to contain %q", out.String(), version)
	}
}
