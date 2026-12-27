package main

import (
	"context"
	"strings"
	"testing"

	"boxfork/internal/engine/enginetest"
	"boxfork/internal/sandbox"
)

// A daemon started without --isolation gets gVisor or does not start. Plain
// containers come only when a person names them (decision 49).
func TestADaemonWithoutGVisorStartsOnlyWhenAPersonChoosesPlainContainers(t *testing.T) {
	ctx := context.Background()
	const image = "ubuntu:24.04"
	noGVisor := func() *enginetest.Fake {
		eng := enginetest.New(image)
		eng.Runtimes = []string{"runc"}
		return eng
	}

	for goos, says := range map[string][]string{
		"linux":  {"Install gVisor", "--isolation container", "code that you trust only"},
		"darwin": {"gVisor does not run on macOS", "client", "install-client.sh", "--isolation container"},
	} {
		_, err := detectIsolation(ctx, noGVisor(), defaultIsolation, image, "", goos)
		if err == nil {
			t.Fatalf("%s: the default started on an engine without gVisor", goos)
		}
		for _, s := range append(says, `no "runsc" runtime`) {
			if !strings.Contains(err.Error(), s) {
				t.Errorf("%s: the refusal does not say %q: %v", goos, s, err)
			}
		}
	}

	for _, chosen := range []string{sandbox.IsolationContainer, "auto"} {
		det, err := detectIsolation(ctx, noGVisor(), chosen, image, "", "darwin")
		if err != nil || det.Isolation != sandbox.IsolationContainer {
			t.Errorf("--isolation %s: %+v, %v; want plain containers", chosen, det, err)
		}
	}

	// Where gVisor works, the default uses it.
	eng := enginetest.New(image)
	eng.Runtimes = []string{"runc", "runsc"}
	det, err := detectIsolation(ctx, eng, defaultIsolation, image, "", "linux")
	if err != nil || det.Isolation != sandbox.IsolationGVisor {
		t.Errorf("default with gVisor: %+v, %v", det, err)
	}

	// An engine that does not answer is that error, with no advice on gVisor.
	_, err = detectIsolation(ctx, enginetest.New(image), "unknown-level", image, "", "darwin")
	if err == nil || strings.Contains(err.Error(), "macOS") {
		t.Errorf("an unknown level: %v", err)
	}
}
