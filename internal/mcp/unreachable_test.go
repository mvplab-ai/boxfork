package mcp_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"boxfork/internal/api"
	"boxfork/internal/apitest"
	"boxfork/internal/client"
	"boxfork/internal/mcp"
)

// A daemon that accepts the connection and sends no byte of its answer ends
// the wait after three beats with the code daemon_unreachable.
func TestACallToASilentDaemonEndsWithDaemonUnreachable(t *testing.T) {
	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer ts.Close()
	defer close(release)
	c, err := client.New(ts.URL, apitest.Key)
	if err != nil {
		t.Fatal(err)
	}
	c.StreamBeat = 30 * time.Millisecond
	sess := &mcp.Session{Backend: c, AllSandboxes: true, AllowTrusted: true}
	a := startAgent(t, nil, "", sess)

	begin := time.Now()
	text, isErr := a.tool("sandbox_exec", obj{"sandbox_id": "sbx_silent", "command": "true"})
	if elapsed := time.Since(begin); elapsed > time.Second {
		t.Fatalf("a call to a silent daemon took %v, want under 1 s", elapsed)
	}
	if !isErr || !strings.Contains(text, "the daemon did not answer for") || !strings.Contains(text, "it may have stopped, or the connection to it was lost") {
		t.Fatalf("a call to a silent daemon gave (%v) %q", isErr, text)
	}

	// The same call through the session keeps the code the agent's program reads.
	res, err := sess.Call(context.Background(), "sandbox_exec", []byte(`{"sandbox_id":"sbx_silent","command":"true"}`))
	if err != nil || !res.IsError || res.Code != "daemon_unreachable" || !strings.Contains(res.Text, "did not answer") {
		t.Fatalf("a call to a silent daemon gave %+v, %v", res, err)
	}

	// Two calls at once each end on their own request.
	a.write(obj{"jsonrpc": "2.0", "id": "a", "method": "tools/call", "params": obj{"name": "sandbox_exec", "arguments": obj{"sandbox_id": "sbx_silent", "command": "true"}}})
	a.write(obj{"jsonrpc": "2.0", "id": "b", "method": "tools/call", "params": obj{"name": "sandbox_exec", "arguments": obj{"sandbox_id": "sbx_silent", "command": "true"}}})
	for _, id := range []string{"a", "b"} {
		reply := a.wait(id, time.Second)
		res, _ := reply["result"].(obj)
		if res == nil || res["isError"] != true || !strings.Contains(fmt.Sprint(res["content"]), "did not answer") {
			t.Fatalf("concurrent silent call %s gave %v", id, reply)
		}
	}
}

// A daemon that sends a part of an answer and then no byte, with a short
// beat in the answer's header, ends the wait after three beats as well.
func TestACallToADaemonThatStopsHalfwayEndsWithDaemonUnreachable(t *testing.T) {
	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(api.BeatHeader, "0.03")
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, `{"type":"started","pid":1}`+"\n"+`{"type":"stdout","data":"YW`)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer ts.Close()
	defer close(release)
	c, err := client.New(ts.URL, apitest.Key)
	if err != nil {
		t.Fatal(err)
	}
	sess := &mcp.Session{Backend: c, AllSandboxes: true, AllowTrusted: true}
	a := startAgent(t, nil, "", sess)

	begin := time.Now()
	text, isErr := a.tool("sandbox_exec", obj{"sandbox_id": "sbx_half", "command": "true"})
	if elapsed := time.Since(begin); elapsed > time.Second {
		t.Fatalf("a call to a daemon silent after half an answer took %v", elapsed)
	}
	if !isErr || !strings.Contains(text, "did not answer") {
		t.Fatalf("a half answer gave (%v) %q", isErr, text)
	}
}

// A command silent for ten beats on a daemon that sends the beat completes
// normally; the empty lines are not an error.
func TestASilentCommandOutlivesTenBeats(t *testing.T) {
	dir := t.TempDir()
	d, err := apitest.New(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	d.Server.StreamBeat = 20 * time.Millisecond
	a := join(t, d, dir, nil)
	text := a.ok("sandbox_exec", obj{"command": "sleep 0.25; echo done"})
	if !strings.Contains(text, "exit code: 0") || !strings.Contains(text, "done") {
		t.Fatalf("a command silent for more than ten beats gave %q", text)
	}
}

// While one call waits on a silent command, a second call gets its own
// answer.
func TestASecondCallIsAnsweredWhileAFirstWaits(t *testing.T) {
	dir := t.TempDir()
	d, err := apitest.New(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	d.Server.StreamBeat = 20 * time.Millisecond
	a := join(t, d, dir, nil)
	marker := filepath.Join(dir, "started")
	a.write(obj{"jsonrpc": "2.0", "id": "first", "method": "tools/call", "params": obj{"name": "sandbox_exec", "arguments": obj{"command": "echo started > " + marker + "; sleep 0.3; echo first done"}}})
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the first command never started")
		}
	}
	begin := time.Now()
	text := a.ok("sandbox_exec", obj{"command": "echo second done"})
	if elapsed := time.Since(begin); elapsed > time.Second || !strings.Contains(text, "second done") {
		t.Fatalf("the second call took %v and gave %q", elapsed, text)
	}
	if a.wait("first", 0) != nil {
		t.Fatal("the first call ended before its command did")
	}
	if text, isErr := a.outcome("first"); isErr || !strings.Contains(text, "first done") {
		t.Fatalf("the first call gave (%v) %q", isErr, text)
	}
}

// The end of the input ends a call that waits on a silent daemon quickly, not
// after the five-second grace.
func TestTheEndOfTheInputEndsAWaitingCall(t *testing.T) {
	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer ts.Close()
	defer close(release)
	c, err := client.New(ts.URL, apitest.Key)
	if err != nil {
		t.Fatal(err)
	}
	sess := &mcp.Session{Backend: c, AllSandboxes: true, AllowTrusted: true}
	a := startAgent(t, nil, "", sess)
	a.write(obj{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": obj{"name": "sandbox_exec", "arguments": obj{"sandbox_id": "sbx_silent", "command": "true"}}})
	begin := time.Now()
	a.in.Close()
	select {
	case err := <-a.done:
		if err != nil {
			t.Fatalf("Serve ended with %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("boxfork mcp's server did not stop within 1 s after the end of the input")
	}
	if elapsed := time.Since(begin); elapsed >= time.Second {
		t.Fatalf("the server took %v to end after its input closed", elapsed)
	}
}

// A daemon of 0.4.1 sends no empty lines and no beat header; the stream
// keeps the wait it had.
func TestASilentCommandOnADaemonOf041KeepsItsWait(t *testing.T) {
	dir := t.TempDir()
	d, err := apitest.New(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	old := apitest.Like041(d.Server.Handler())
	a := joinVia(t, old, d, dir, func(s *mcp.Session) {
		c := s.Backend.(*client.Client)
		c.StreamBeat = 50 * time.Millisecond
	})
	text := a.ok("sandbox_exec", obj{"command": "sleep 0.5; echo old done"})
	if !strings.Contains(text, "old done") || !strings.Contains(text, "exit code: 0") {
		t.Fatalf("a command on a daemon of 0.4.1 gave %q", text)
	}
}

// A background command uses the stream too and answers as before.
func TestABackgroundCommandUsesTheStream(t *testing.T) {
	dir := t.TempDir()
	d, err := apitest.New(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	d.Server.StreamBeat = 20 * time.Millisecond
	a := join(t, d, dir, nil)
	text := a.ok("sandbox_exec", obj{"command": "echo background", "background": true})
	if !strings.Contains(text, "Started in the background with process id") || !strings.Contains(text, "boxfork-bg-") {
		t.Fatalf("a background command gave %q", text)
	}
}
