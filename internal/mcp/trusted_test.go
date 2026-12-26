package mcp_test

import (
	"fmt"
	"strings"
	"testing"

	"boxfork/internal/apitest"
	"boxfork/internal/mcp"
	"boxfork/internal/sandbox"
)

// Over MCP, in a session that offers trusted sandboxes, a model sees what a
// trusted sandbox is before it can ask for one, and a host that does not
// permit it refuses it, with the reason.
func TestOverMCPATrustedSandboxIsDescribedAndRefusedWhereTheHostDoesNotPermitIt(t *testing.T) {
	a := connect(t, func(s *mcp.Session) { s.AllowTrusted = true })
	list := a.ask("tools/list", nil)["result"].(obj)["tools"].([]any)
	var desc string
	for _, tool := range list {
		tool := tool.(obj)
		if tool["name"] == "sandbox_create" {
			props := tool["inputSchema"].(obj)["properties"].(obj)
			iso, _ := props["isolation"].(obj)
			desc, _ = iso["description"].(string)
		}
	}
	if !strings.Contains(desc, "without gVisor") || !strings.Contains(desc, "Never ask for it for code from an unknown source") {
		t.Fatalf("the model is not told what trusted means: %q", desc)
	}
	text, isErr := a.tool("sandbox_create", obj{"isolation": "trusted"})
	if !isErr || !strings.Contains(text, "--allow-trusted") {
		t.Fatalf("sandbox_create with isolation trusted: %v %s", isErr, text)
	}
	if n := len(a.d.Manager.List()); n != 0 {
		t.Fatalf("%d sandboxes after the refusal", n)
	}
}

// isolationOffered reports whether the agent's sandbox_create takes the
// argument isolation.
func isolationOffered(t *testing.T, a *agent) bool {
	t.Helper()
	for _, tool := range a.ask("tools/list", nil)["result"].(obj)["tools"].([]any) {
		if tool := tool.(obj); tool["name"] == "sandbox_create" {
			_, ok := tool["inputSchema"].(obj)["properties"].(obj)["isolation"]
			return ok
		}
	}
	t.Fatal("no sandbox_create in the tool list")
	return false
}

// On a daemon that permits trusted sandboxes, a session that the person did
// not start with --allow-trusted does not offer the level, refuses it when
// the model asks for it all the same, and makes nothing. With the flag the
// same call makes a trusted sandbox.
func TestASessionWithoutAllowTrustedMakesNoTrustedSandbox(t *testing.T) {
	dir := t.TempDir()
	d, err := apitest.NewWith(dir, apitest.Options{AllowTrusted: true})
	if err != nil {
		t.Fatal(err)
	}
	a := join(t, d, dir, nil)
	if isolationOffered(t, a) {
		t.Fatal("sandbox_create offers isolation in a session without --allow-trusted")
	}
	for _, level := range []any{"trusted", "container", "TRUSTED", "", 1, nil} {
		text, isErr := a.tool("sandbox_create", obj{"isolation": level})
		if !isErr || text != mcp.TrustedCreateRefused {
			t.Fatalf("sandbox_create with isolation %v: (%v) %q", level, isErr, text)
		}
	}
	if list := d.Manager.List(); len(list) != 0 {
		t.Fatalf("sandboxes after the refusals: %+v", list)
	}

	b := join(t, d, dir, func(s *mcp.Session) { s.AllowTrusted = true })
	if !isolationOffered(t, b) {
		t.Fatal("sandbox_create does not offer isolation in a session with --allow-trusted")
	}
	if sb, _ := d.Manager.Get(made(t, b.ok("sandbox_create", obj{"isolation": "trusted"}))); sb.Isolation != sandbox.IsolationTrusted {
		t.Fatalf("with --allow-trusted the create gave %+v", sb)
	}
}

// A trusted sandbox that a person made is open to a session with all
// sandboxes. Without --allow-trusted the session does not run code in it,
// write to it, copy it or reset it; it can still read it, list it, snapshot
// it and remove it. With the flag the same calls run.
func TestASessionWithoutAllowTrustedDoesNotUseATrustedSandbox(t *testing.T) {
	dir := t.TempDir()
	d, err := apitest.NewWith(dir, apitest.Options{AllowTrusted: true})
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := d.Manager.Create(t.Context(), sandbox.CreateRequest{Isolation: sandbox.IsolationTrusted})
	if err != nil {
		t.Fatal(err)
	}
	a := join(t, d, dir, func(s *mcp.Session) { s.AllSandboxes = true })
	snap := made(t, a.ok("sandbox_snapshot", obj{"sandbox_id": theirs.ID}))
	refused := fmt.Sprintf(mcp.TrustedUseRefused, theirs.ID)
	for _, call := range []struct {
		name string
		args obj
	}{
		{"sandbox_exec", obj{"sandbox_id": theirs.ID, "command": "true"}},
		{"sandbox_write_file", obj{"sandbox_id": theirs.ID, "path": "/tmp/x", "content": "x"}},
		{"sandbox_fork", obj{"sandbox_id": theirs.ID, "count": 2}},
		{"sandbox_reset", obj{"sandbox_id": theirs.ID, "snapshot_id": snap}},
	} {
		if text, isErr := a.tool(call.name, call.args); !isErr || text != refused {
			t.Errorf("%s on a trusted sandbox gave (%v) %q", call.name, isErr, text)
		}
	}
	if n := len(d.Manager.List()); n != 1 {
		t.Fatalf("%d sandboxes after the refusals, want the one trusted sandbox", n)
	}
	if list := a.ok("sandbox_list", obj{}); !strings.Contains(list, theirs.ID) {
		t.Fatalf("the list does not show the trusted sandbox:\n%s", list)
	}

	b := join(t, d, dir, func(s *mcp.Session) { s.AllSandboxes, s.AllowTrusted = true, true })
	b.ok("sandbox_exec", obj{"sandbox_id": theirs.ID, "command": "true"})
	if copied := copies(b.ok("sandbox_fork", obj{"sandbox_id": theirs.ID})); len(copied) != 1 {
		t.Fatalf("with --allow-trusted the fork made %v", copied)
	}
	a.ok("sandbox_kill", obj{"sandbox_id": theirs.ID})
	if _, err := d.Manager.Get(theirs.ID); err == nil {
		t.Fatal("the trusted sandbox is still there after sandbox_kill")
	}
}
