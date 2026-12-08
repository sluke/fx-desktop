package acp

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRound2Task6WriteTimesOutOnBlockedStdin(t *testing.T) {
	orig := writeTimeout
	writeTimeout = 40 * time.Millisecond
	t.Cleanup(func() { writeTimeout = orig })

	// Nobody reads from fromClient, so io.Pipe Write blocks.
	client, _, _, stop := NewPipe(func(Packet) {})
	defer stop()

	start := time.Now()
	err := client.Notify("test/blocked", map[string]any{"x": 1})
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Notify on blocked stdin err = %v, want context.DeadlineExceeded", err)
	}
	if elapsed > time.Second {
		t.Fatalf("Notify took %v, want ~40ms", elapsed)
	}
}

func TestRound2Task6NewPipeMarksExitedAndShutdownHonorsExited(t *testing.T) {
	client, _, _, stop := NewPipe(func(Packet) {})
	stop()

	select {
	case <-client.Exited():
	case <-time.After(time.Second):
		t.Fatal("NewPipe did not close Exited() after stop()")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := client.Shutdown(ctx, time.Millisecond); err != nil {
		t.Fatalf("Shutdown on already-exited client with canceled ctx = %v, want nil", err)
	}
}
