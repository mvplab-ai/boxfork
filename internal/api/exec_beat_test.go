package api

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"boxfork/internal/engine"
	"boxfork/internal/sandbox"
)

// With X-Boxfork-Beat, the daemon sends the status line and the beat header
// before Manager.Exec waits for a reset, and sends empty lines while it waits.
func TestBeatStreamStartsBeforeExecWaitsForAReset(t *testing.T) {
	c := newServer(t, func(s *Server) { s.StreamBeat = 20 * time.Millisecond })
	sb := c.create(nil)
	ep := "/v1/sandboxes/" + sb.ID
	var snap sandbox.Snapshot
	json.Unmarshal(c.want(http.StatusCreated, "POST", ep+"/snapshot", `{}`), &snap)

	creating := make(chan struct{})
	release := make(chan struct{})
	var once, unblockOnce sync.Once
	unblock := func() { unblockOnce.Do(func() { close(release) }) }
	defer unblock()
	c.eng.OnCreate = func(engine.CreateSpec) {
		once.Do(func() { close(creating) })
		<-release
	}

	resetDone := make(chan struct{})
	go func() {
		defer close(resetDone)
		c.want(http.StatusOK, "POST", ep+"/reset", `{"snapshot": "`+snap.ID+`"}`)
	}()
	select {
	case <-creating:
	case <-time.After(5 * time.Second):
		t.Fatal("the reset never started a container")
	}

	type answer struct {
		resp *http.Response
		err  error
	}
	answers := make(chan answer, 1)
	go func() {
		req, _ := http.NewRequest("POST", c.base+ep+"/exec", strings.NewReader(`{"cmd":"echo after reset","stream":true}`))
		req.Header.Set("Authorization", "Bearer "+c.key)
		req.Header.Set(BeatHeader, "1")
		resp, err := http.DefaultClient.Do(req)
		answers <- answer{resp, err}
	}()
	var resp *http.Response
	select {
	case got := <-answers:
		if got.err != nil {
			unblock()
			t.Fatal(got.err)
		}
		resp = got.resp
	case <-time.After(2 * time.Second):
		unblock()
		t.Fatal("no status line and beat header while Manager.Exec waited for the reset")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get(BeatHeader) != "0.02" {
		unblock()
		t.Fatalf("the stream began with status %d and %s %q", resp.StatusCode, BeatHeader, resp.Header.Get(BeatHeader))
	}

	lines := make(chan string)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	waitLine := func(wantEmpty bool) (string, bool) {
		select {
		case line, ok := <-lines:
			return line, ok
		case <-time.After(2 * time.Second):
			return "", false
		}
	}
	gotBeat := false
	for deadline := time.After(2 * time.Second); !gotBeat; {
		select {
		case line, ok := <-lines:
			if !ok {
				unblock()
				t.Fatal("the stream ended before a beat line")
			}
			if line == "" {
				gotBeat = true
			}
		case <-deadline:
			unblock()
			t.Fatal("no empty beat line while Manager.Exec waited for the reset")
		}
	}

	unblock()
	select {
	case <-resetDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the reset did not finish")
	}
	var sawStarted, sawStdout, sawExit bool
	for {
		line, ok := waitLine(true)
		if !ok {
			// Either the stream ended, or the deadline fired; the deadline
			// is handled by checking the next read under the test timeout.
			break
		}
		if line == "" {
			continue
		}
		var ev event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("bad line %q: %v", line, err)
		}
		switch ev.Type {
		case "started":
			sawStarted = true
		case "stdout":
			if strings.Contains(string(ev.Data), "after reset") {
				sawStdout = true
			}
		case "exit":
			sawExit = ev.ExitCode != nil && *ev.ExitCode == 0
		}
		if ev.Type == "exit" {
			break
		}
	}
	if !sawStarted || !sawStdout || !sawExit {
		t.Fatalf("stream ended with started=%v stdout=%v exit=%v", sawStarted, sawStdout, sawExit)
	}
}

// A missing or paused sandbox, and bad arguments, still get their own status
// code before the beat stream starts.
func TestBeatStreamChecksSandboxBeforeTheStatusLine(t *testing.T) {
	c := newServer(t, func(s *Server) { s.StreamBeat = 20 * time.Millisecond })
	sb := c.create(nil)
	ep := "/v1/sandboxes/" + sb.ID

	post := func(path, body string) (int, []byte) {
		req, _ := http.NewRequest("POST", c.base+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+c.key)
		req.Header.Set(BeatHeader, "1")
		resp, err := (&http.Client{Timeout: answerWait}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, out
	}

	status, out := post("/v1/sandboxes/sbx_missing/exec", `{"cmd":"true","stream":true}`)
	if status != http.StatusNotFound || errCode(t, out) != "sandbox_not_found" {
		t.Fatalf("missing sandbox with beats: %d %s", status, out)
	}
	c.want(http.StatusOK, "POST", ep+"/pause", nil)
	status, out = post(ep+"/exec", `{"cmd":"true","stream":true}`)
	if status != http.StatusConflict || errCode(t, out) != "sandbox_paused" {
		t.Fatalf("paused sandbox with beats: %d %s", status, out)
	}
	c.want(http.StatusOK, "POST", ep+"/resume", nil)
	status, out = post(ep+"/exec", `{"cmd":"","stream":true}`)
	if status != http.StatusBadRequest || errCode(t, out) != "invalid_request" {
		t.Fatalf("bad command with beats: %d %s", status, out)
	}
}
