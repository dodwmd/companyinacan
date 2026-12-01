package integration

// The timing of the probe pods. No build tag, unlike the tests that use it: the relation between
// these bounds is checked without a cluster.

import (
	"testing"
	"time"
)

const (
	// probeMany waits for its control address: this many tries, each a connect bounded by
	// controlTimeout and then a pause.
	controlTries   = 40
	controlTimeout = 3 * time.Second
	controlPause   = 2 * time.Second

	// probeDeadline is how long runPod waits for a pod to finish: the longest control wait, and
	// room for the image pull, the pod's start and the connects to the targets.
	probeDeadline = 5 * time.Minute
)

func TestProbeDeadlineOutlastsTheControlWait(t *testing.T) {
	wait := controlTries * (controlTimeout + controlPause)
	if probeDeadline < wait+time.Minute {
		t.Errorf("runPod gives up after %s, probeMany can wait %s for its control", probeDeadline, wait)
	}
}
