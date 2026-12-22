package ovs

import (
	"errors"
	"testing"
	"time"
)

func TestWaitForBridge(t *testing.T) {
	missing := errors.New("Cannot find device br-test")
	calls := 0
	if err := waitForBridge("br-test", func(string) error {
		calls++
		if calls == 1 {
			return missing
		}
		return nil
	}, time.Second); err != nil || calls != 2 {
		t.Fatal(err, calls)
	}
	denied := errors.New("permission denied")
	for _, e := range []error{denied, missing} {
		calls = 0
		timeout := time.Second
		if e == missing {
			timeout = 0
		}
		if err := waitForBridge("br-test", func(string) error { calls++; return e }, timeout); err != e || calls != 1 {
			t.Fatal(err, calls)
		}
	}
}
