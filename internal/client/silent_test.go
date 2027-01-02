package client_test

import (
	"strings"
	"testing"
	"time"

	"boxfork/internal/client"
)

func TestTheSilentDaemonErrorNamesTheWait(t *testing.T) {
	err := &client.DaemonSilentError{Waited: 45 * time.Second}
	want := "the daemon did not answer for 45 s; it may have stopped, or the connection to it was lost"
	if err.Error() != want {
		t.Fatalf("a 45 s silent daemon gave %q, want %q", err.Error(), want)
	}
	if short := (&client.DaemonSilentError{Waited: 150 * time.Millisecond}).Error(); !strings.Contains(short, "150 ms") {
		t.Fatalf("a short silence gave %q", short)
	}
}
