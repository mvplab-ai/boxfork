package mcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"boxfork/internal/api"
	"boxfork/internal/apitest"
	"boxfork/internal/client"
	"boxfork/internal/mcp"
)

// A daemon that sends the stream header and then no byte, not even a beat,
// ends the wait after three beats with the code daemon_unreachable.
func TestACallToASilentDaemonEndsWithDaemonUnreachable(t *testing.T) {
	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(api.BeatHeader, "0.03")
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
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
	a := joinVia(t, old, d, dir, nil)
	text := a.ok("sandbox_exec", obj{"command": "sleep 0.5; echo old done"})
	if !strings.Contains(text, "old done") || !strings.Contains(text, "exit code: 0") {
		t.Fatalf("a command on a daemon of 0.4.1 gave %q", text)
	}
}

// A daemon that waits longer than three beats of the beat it announces
// before it sends the answer header, as while it wakes a sandbox, still
// gives the command's result: the watch starts at the header.
func TestACallWhoseHeaderComesAfterThreeBeatsGivesItsResult(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(250 * time.Millisecond) // > 3 beats of the 0.05 s below
		w.Header().Set(api.BeatHeader, "0.05")
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, `{"type":"started","pid":1}`+"\n"+`{"type":"stdout","data":"b2sK"}`+"\n"+`{"type":"exit","exit_code":0}`+"\n")
	}))
	defer ts.Close()
	c, err := client.New(ts.URL, apitest.Key)
	if err != nil {
		t.Fatal(err)
	}
	sess := &mcp.Session{Backend: c, AllSandboxes: true, AllowTrusted: true}
	a := startAgent(t, nil, "", sess)
	begin := time.Now()
	text, isErr := a.tool("sandbox_exec", obj{"sandbox_id": "sbx_wait", "command": "echo ok"})
	if elapsed := time.Since(begin); elapsed < 250*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("a call with a slow header took %v", elapsed)
	}
	if isErr || !strings.Contains(text, "ok") {
		t.Fatalf("a call with a header after three beats gave (%v) %q", isErr, text)
	}
}

// After the answer header arrives, a streamed exec keeps the five-second
// grace: its beats show that the daemon is there.
func TestTheEndOfTheInputKeepsTheGraceAfterTheStreamHeader(t *testing.T) {
	arrived := make(chan struct{})
	var once sync.Once
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(api.BeatHeader, "0.05")
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		once.Do(func() { close(arrived) })
		for range 20 {
			time.Sleep(50 * time.Millisecond)
			io.WriteString(w, "\n")
			w.(http.Flusher).Flush()
		}
		io.WriteString(w, `{"type":"started","pid":1}`+"\n"+`{"type":"stdout","data":"b2sK"}`+"\n"+`{"type":"exit","exit_code":0}`+"\n")
	}))
	defer ts.Close()
	c, err := client.New(ts.URL, apitest.Key)
	if err != nil {
		t.Fatal(err)
	}
	sess := &mcp.Session{Backend: c, AllSandboxes: true, AllowTrusted: true}
	a := startAgent(t, nil, "", sess)
	a.write(obj{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": obj{"name": "sandbox_exec", "arguments": obj{"sandbox_id": "sbx_grace", "command": "echo ok"}}})
	select {
	case <-arrived:
	case <-time.After(time.Second):
		t.Fatal("the stream header never arrived")
	}
	time.Sleep(20 * time.Millisecond) // let the client see the header
	a.in.Close()
	reply := a.wait(1, 3*time.Second)
	res, _ := reply["result"].(obj)
	if res == nil || res["isError"] == true || !strings.Contains(fmt.Sprint(res["content"]), "ok") {
		t.Fatalf("the streamed answer after the input ended was %v", reply)
	}
}

// A non-streamed call keeps the five-second grace after the input ends: a
// sandbox_create that answers after one second still arrives.
func TestTheEndOfTheInputKeepsTheGraceForACreate(t *testing.T) {
	arrived := make(chan struct{})
	var once sync.Once
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/tools":
			json.NewEncoder(w).Encode(map[string]any{"tools": []map[string]any{{"name": "sandbox_create", "takes_metadata": true}}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/tools/sandbox_create":
			once.Do(func() { close(arrived) })
			time.Sleep(time.Second)
			json.NewEncoder(w).Encode(map[string]any{"text": "Created sandbox sbx_keep", "created": []string{"sbx_keep"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	c, err := client.New(ts.URL, apitest.Key)
	if err != nil {
		t.Fatal(err)
	}
	sess := &mcp.Session{Backend: c, AllSandboxes: true, AllowTrusted: true}
	a := startAgent(t, nil, "", sess)
	a.write(obj{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": obj{"name": "sandbox_create", "arguments": obj{}}})
	select {
	case <-arrived:
	case <-time.After(time.Second):
		t.Fatal("the create request never reached the stand-in")
	}
	begin := time.Now()
	a.in.Close()
	reply := a.wait(1, 3*time.Second)
	res, _ := reply["result"].(obj)
	if res == nil || res["isError"] == true || !strings.Contains(fmt.Sprint(res["content"]), "Created sandbox sbx_keep") {
		t.Fatalf("the create answer after the input ended was %v", reply)
	}
	if elapsed := time.Since(begin); elapsed < 800*time.Millisecond {
		t.Fatalf("the create answer came after %v, before the stand-in answered", elapsed)
	}
	select {
	case err := <-a.done:
		if err != nil {
			t.Fatalf("Serve ended with %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Serve did not end after the create answer")
	}
}

// The same grace covers sandbox_exec on a backend without ExecStream.
func TestTheEndOfTheInputKeepsTheGraceForAnExecWithoutStream(t *testing.T) {
	arrived := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/tools/sandbox_exec" {
			close(arrived)
			time.Sleep(time.Second)
			json.NewEncoder(w).Encode(map[string]any{"text": "exit code: 0\nstdout:\nplain"})
			return
		}
		http.NotFound(w, r)
	}))
	defer ts.Close()
	c, err := client.New(ts.URL, apitest.Key)
	if err != nil {
		t.Fatal(err)
	}
	sess := &mcp.Session{Backend: plainBackend{c}, AllSandboxes: true, AllowTrusted: true}
	a := startAgent(t, nil, "", sess)
	a.write(obj{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": obj{"name": "sandbox_exec", "arguments": obj{"sandbox_id": "sbx_plain", "command": "true"}}})
	select {
	case <-arrived:
	case <-time.After(time.Second):
		t.Fatal("the exec request never reached the stand-in")
	}
	a.in.Close()
	reply := a.wait(1, 3*time.Second)
	res, _ := reply["result"].(obj)
	if res == nil || res["isError"] == true || !strings.Contains(fmt.Sprint(res["content"]), "plain") {
		t.Fatalf("the exec answer after the input ended was %v", reply)
	}
}

type plainBackend struct{ mcp.Backend }

// Errors from a stream use the text of the daemon's own tool call.
func TestStreamErrorsUseTheToolCallText(t *testing.T) {
	for _, tc := range []struct {
		code, message, wantCode, wantText string
	}{
		{"gpu_unavailable", "no GPU is free", "gpu_unavailable", "No GPU is available: no GPU is free. Use gpu_list to see what is in use."},
		{"limit_reached", "the host is full", "limit_reached", "the host is full"},
	} {
		tc := tc
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(api.BeatHeader, "1")
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(map[string]any{"type": "error", "code": tc.code, "message": tc.message})
		}))
		c, err := client.New(ts.URL, apitest.Key)
		if err != nil {
			ts.Close()
			t.Fatal(err)
		}
		sess := &mcp.Session{Backend: c, AllSandboxes: true, AllowTrusted: true}
		res, err := sess.Call(context.Background(), "sandbox_exec", []byte(`{"sandbox_id":"sbx_err","command":"true"}`))
		ts.Close()
		if err != nil || !res.IsError || res.Code != tc.wantCode || res.Text != tc.wantText {
			t.Fatalf("code %s gave %+v, %v; want %s %q", tc.code, res, err, tc.wantCode, tc.wantText)
		}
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
