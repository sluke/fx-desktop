package cmdlimit

import (
	"bytes"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
)

type failAfterWriter struct {
	limit int
	n     int
}

func (w *failAfterWriter) Write(p []byte) (int, error) {
	if w.n >= w.limit {
		return 0, errors.New("writer full")
	}
	w.n += len(p)
	return len(p), nil
}

func TestRound2Task6CaptureIgnoresInheritedStderr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell test")
	}
	// Grandchild inherits stderr only (closes stdout) and sleeps longer than WaitDelay.
	cmd := exec.Command("/bin/sh", "-c", "(/bin/sleep 2 >/dev/null &) ; printf 'hello-stdout'")
	cmd.WaitDelay = 80 * time.Millisecond
	start := time.Now()
	got, truncated, err := Capture(cmd, 1024, 1024)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Capture failed when grandchild inherited stderr: err=%v got=%q", err, got)
	}
	if truncated {
		t.Fatal("Capture unexpectedly marked stdout truncated")
	}
	if string(got) != "hello-stdout" {
		t.Fatalf("got = %q, want hello-stdout", got)
	}
	if elapsed > time.Second {
		t.Fatalf("Capture waited %v for stderr grandchild", elapsed)
	}
}

func TestRound2Task6RunNilWritersAndFailingWriterDrains(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell test")
	}
	// Nil writers must not panic.
	cmdNil := exec.Command("/bin/sh", "-c", "printf out; printf err >&2")
	complete, err := Run(cmdNil, nil, nil)
	if !complete || err != nil {
		t.Fatalf("Run with nil writers = complete:%v err:%v", complete, err)
	}

	// Failing stdout writer must report complete=false and still drain >256KB
	// without deadlocking the child, while stderr still completes cleanly.
	payload := strings.Repeat("a", 256*1024)
	cmdDrain := exec.Command("/bin/sh", "-c", "printf '%s' \"$PAYLOAD\"; printf 'stderr-ok' >&2")
	cmdDrain.Env = append(cmdDrain.Environ(), "PAYLOAD="+payload)
	var stderr bytes.Buffer
	complete, err = Run(cmdDrain, &failAfterWriter{limit: 16}, &stderr)
	if err != nil {
		t.Fatalf("Run with failing writer returned err: %v", err)
	}
	if complete {
		t.Fatal("Run with failing writer reported complete=true, want false")
	}
	if stderr.String() != "stderr-ok" {
		t.Fatalf("stderr = %q, want stderr-ok", stderr.String())
	}
}
