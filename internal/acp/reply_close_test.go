package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

// The fake peer can see the entire request before the local Write returns,
// mirroring delivery before the caller observes the write acknowledgement.
type deliveredWriter struct {
	delivered chan struct{}
	closed    chan struct{}
}

func TestCallKeepsConcurrentRepliesBeforeClose(t *testing.T) {
	read, write := io.Pipe()
	c := &Client{input: write, done: make(chan struct{}), pending: make(map[string]chan Packet), cancel: func() { _ = read.Close() }}
	t.Cleanup(c.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	defer context.AfterFunc(ctx, c.Close)()
	type outcome struct {
		method, reply string
		err           error
	}
	result := make(chan outcome, 2)
	for _, method := range []string{"first", "second"} {
		go func() {
			var reply string
			err := c.Call(ctx, method, nil, &reply)
			result <- outcome{method, reply, err}
		}()
	}

	var frames strings.Builder
	decoder := json.NewDecoder(read)
	for range 2 {
		var request Packet
		if err := decoder.Decode(&request); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&frames, "{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":%q}\n", request.ID, request.Method)
	}
	if err := c.read(strings.NewReader(frames.String())); err != nil {
		t.Fatal(err)
	}
	c.finish(ErrClosed)
	for range 2 {
		if got := <-result; got.err != nil || got.reply != got.method {
			t.Fatalf("wrong reply after close: %+v", got)
		}
	}
}

func (w *deliveredWriter) Write(p []byte) (int, error) {
	close(w.delivered)
	<-w.closed
	return len(p), nil
}

func (w *deliveredWriter) Close() error {
	close(w.closed)
	return nil
}

func TestCallKeepsReplyDeliveredBeforeClose(t *testing.T) {
	for _, tt := range []struct {
		name, body, wantErr string
	}{
		{"result", `"result":{"stopReason":"end_turn"}`, ""},
		{"RPC error", `"error":{"code":-32603,"message":"Sign in required"}`, "Sign in required"},
		{"no reply", "", ErrClosed.Error()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := &deliveredWriter{delivered: make(chan struct{}), closed: make(chan struct{})}
			c := &Client{input: w, done: make(chan struct{}), pending: make(map[string]chan Packet), cancel: func() {}}
			t.Cleanup(c.Close)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			result := make(chan error, 1)
			var payload struct{ StopReason string }
			go func() { result <- c.Call(ctx, "session/prompt", nil, &payload) }()
			select {
			case <-w.delivered:
			case <-ctx.Done():
				t.Fatal("peer did not receive request")
			}
			if tt.body != "" {
				frame := `{"jsonrpc":"2.0","id":1,` + tt.body + "}\n"
				if err := c.read(strings.NewReader(frame)); err != nil {
					t.Fatal(err)
				}
			}
			c.finish(ErrClosed)
			err := <-result
			switch {
			case tt.wantErr == "":
				if err != nil || payload.StopReason != "end_turn" {
					t.Fatalf("reply=%+v err=%v", payload, err)
				}
			case tt.body != "":
				var rpc *Error
				if !errors.As(err, &rpc) || rpc.Code != -32603 || rpc.Message != tt.wantErr {
					t.Fatalf("RPC reply lost: %v", err)
				}
			default:
				if !errors.Is(err, ErrClosed) {
					t.Fatalf("no reply: %v", err)
				}
			}
			c.mu.Lock()
			defer c.mu.Unlock()
			if len(c.pending) != 0 {
				t.Fatal("pending request remained after close")
			}
		})
	}
}

func TestCallKeepsReplyDeliveredBeforeWriteBudgetExpiry(t *testing.T) {
	oldTimeout := writeTimeout
	writeTimeout = 40 * time.Millisecond
	t.Cleanup(func() { writeTimeout = oldTimeout })

	w := &deliveredWriter{delivered: make(chan struct{}), closed: make(chan struct{})}
	c := &Client{input: w, done: make(chan struct{}), pending: make(map[string]chan Packet), cancel: func() {}}
	t.Cleanup(c.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	result := make(chan error, 1)
	var payload struct{ StopReason string }
	go func() { result <- c.Call(ctx, "session/prompt", nil, &payload) }()
	select {
	case <-w.delivered:
	case <-ctx.Done():
		t.Fatal("peer did not receive request")
	}
	frame := `{"jsonrpc":"2.0","id":1,"result":{"stopReason":"end_turn"}}` + "\n"
	if err := c.read(strings.NewReader(frame)); err != nil {
		t.Fatal(err)
	}
	// Do not close manually: let writeTimeout fire while Write is still blocked.
	// The reply already published before closure must still win.
	if err := <-result; err != nil || payload.StopReason != "end_turn" {
		t.Fatalf("reply=%+v err=%v, want end_turn and nil err", payload, err)
	}
	select {
	case <-c.Done():
	case <-time.After(time.Second):
		t.Fatal("write timeout did not close connection")
	}
}
