package acp

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"
)

func pipeClient(t *testing.T, onEvent func(Packet)) (*Client, *json.Decoder, *json.Encoder) {
	t.Helper()
	c, dec, enc, stop := NewPipe(onEvent)
	t.Cleanup(stop)
	return c, dec, enc
}
func TestClientRoutesStreamingUpdatesAndPermissionWhilePromptPending(t *testing.T) {
	events := make(chan Packet, 3)
	c, decoder, encoder := pipeClient(t, func(p Packet) { events <- p })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		var result map[string]string
		err := c.Call(ctx, "session/prompt", map[string]string{"sessionId": "s1"}, &result)
		if err == nil && result["stopReason"] != "end_turn" {
			err = errors.New("wrong result")
		}
		done <- err
	}()
	var request Packet
	if err := decoder.Decode(&request); err != nil {
		t.Fatal(err)
	}
	encoder.Encode(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]string{"text": "你好"}})
	encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": "permission-1", "method": "session/request_permission", "params": map[string]any{}})
	if event := <-events; event.Method != "session/update" {
		t.Fatalf("unexpected update: %+v", event)
	}
	permission := <-events
	go c.Respond(permission.ID, map[string]any{"outcome": map[string]string{"outcome": "selected", "optionId": "reject_once"}})
	var reply Packet
	if err := decoder.Decode(&reply); err != nil {
		t.Fatal(err)
	}
	if string(reply.ID) != `"permission-1"` {
		t.Fatalf("permission id changed: %s", reply.ID)
	}
	encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": map[string]string{"stopReason": "end_turn"}})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
func TestClientTimeoutAndCloseReleasePendingRequests(t *testing.T) {
	c, decoder, _ := pipeClient(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.Call(ctx, "slow", nil, nil) }()
	var request Packet
	decoder.Decode(&request)
	if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout: %v", err)
	}
	go func() { done <- c.Call(context.Background(), "waiting", nil, nil) }()
	decoder.Decode(&request)
	c.Close()
	select {
	case err := <-done:
		if !errors.Is(err, ErrClosed) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("close left request blocked")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending) != 0 {
		t.Fatal("pending requests leaked")
	}
}

// When the peer never reads stdin, Call must still return promptly on cancel
// instead of blocking in the pipe write forever.
func TestCallCancelsDuringBlockedWrite(t *testing.T) {
	c, _, _ := pipeClient(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Call(ctx, "blocked", nil, nil) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel during blocked write: %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Call stayed blocked after cancel")
	}
}

func TestCallPrecanceledReturnsImmediately(t *testing.T) {
	c, _, _ := pipeClient(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := c.Call(ctx, "early", nil, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("precancel: %v", err)
	}
}

type blockingWriter struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *blockingWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	<-w.release
	return len(p), nil
}
func (w *blockingWriter) Close() error { return nil }

func TestQueuedCancelLeavesConnectionUsable(t *testing.T) {
	w := &blockingWriter{started: make(chan struct{}), release: make(chan struct{})}
	c := &Client{
		input:   w,
		done:    make(chan struct{}),
		exited:  make(chan struct{}),
		pending: map[string]chan Packet{},
		cancel:  func() {},
	}
	c.startWritePump()
	t.Cleanup(c.Close)

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	first := make(chan error, 1)
	go func() { first <- c.Call(ctx1, "hold", nil, nil) }()
	select {
	case <-w.started:
	case <-time.After(time.Second):
		t.Fatal("first write did not start")
	}

	ctx2, cancel2 := context.WithCancel(context.Background())
	second := make(chan error, 1)
	go func() { second <- c.Call(ctx2, "queued", nil, nil) }()
	time.Sleep(20 * time.Millisecond)
	cancel2()
	close(w.release)

	select {
	case err := <-second:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("queued cancel: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("queued call did not return")
	}
	if err := c.Notify("still-open", map[string]string{"ok": "1"}); err != nil {
		t.Fatalf("connection died after a queued cancel: %v", err)
	}
	select {
	case <-c.Done():
		t.Fatal("cancel before write started closed the connection")
	default:
	}
	_ = first
}

func TestNotifyRespectsClosedConnection(t *testing.T) {
	c, _, _ := pipeClient(t, nil)
	c.Close()
	if err := c.Notify("n", nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("notify on closed: %v", err)
	}
}

func TestClientReportsRPCErrorAndRejectsMalformedFrames(t *testing.T) {
	c, decoder, encoder := pipeClient(t, nil)
	done := make(chan error, 1)
	go func() { done <- c.Call(context.Background(), "nope", nil, nil) }()
	var req Packet
	decoder.Decode(&req)
	encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": Error{Code: -32603, Message: "Sign in required"}})
	if err := <-done; err == nil || err.Error() != "Sign in required" {
		t.Fatalf("lost error: %v", err)
	}
	encoder.Encode(map[string]string{"garbage": "invalid"})
	select {
	case <-c.Done():
	case <-time.After(time.Second):
		t.Fatal("invalid frame did not close connection")
	}
}

func TestCallWriteBudgetTimesOutAndClosesConnection(t *testing.T) {
	oldTimeout := writeTimeout
	writeTimeout = 30 * time.Millisecond
	t.Cleanup(func() { writeTimeout = oldTimeout })

	c, _, _, stop := NewPipe(nil)
	defer stop()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- c.Call(ctx, "session/prompt", nil, nil) }()

	select {
	case err := <-result:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("write error = %v, want context.DeadlineExceeded", err)
		}
	case <-time.After(250 * time.Millisecond):
		cancel()
		<-result
		t.Fatal("Call was still blocked after the configured write budget")
	}
	select {
	case <-c.Done():
	case <-time.After(time.Second):
		t.Fatal("blocked write timeout did not close Done")
	}
	select {
	case <-c.Exited():
	case <-time.After(time.Second):
		t.Fatal("blocked write timeout did not close Exited on pipe client")
	}
}

func TestCallReplyCanExceedWriteBudget(t *testing.T) {
	oldTimeout := writeTimeout
	writeTimeout = 30 * time.Millisecond
	t.Cleanup(func() { writeTimeout = oldTimeout })

	c, decoder, encoder := pipeClient(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	var reply map[string]string
	done := make(chan error, 1)
	go func() {
		done <- c.Call(ctx, "session/prompt", map[string]string{"sessionId": "s1"}, &reply)
	}()

	var req Packet
	if err := decoder.Decode(&req); err != nil {
		t.Fatal(err)
	}
	// Wait longer than writeTimeout before sending the reply; Call must use the
	// caller's ctx once the frame write has been acknowledged.
	time.Sleep(80 * time.Millisecond)
	if err := encoder.Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      req.ID,
		"result":  map[string]string{"stopReason": "end_turn"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Call failed after slow reply: %v", err)
	}
	if reply["stopReason"] != "end_turn" {
		t.Fatalf("reply = %+v, want stopReason=end_turn", reply)
	}
}

type recordingBlockingWriter struct {
	mu      sync.Mutex
	frames  []string
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *recordingBlockingWriter) Write(p []byte) (int, error) {
	w.once.Do(func() {
		close(w.started)
		<-w.release
	})
	w.mu.Lock()
	w.frames = append(w.frames, string(p))
	w.mu.Unlock()
	return len(p), nil
}

func (w *recordingBlockingWriter) Close() error { return nil }

func TestCallQueuedTimeoutWritesNoFrameAndLeavesConnectionUsable(t *testing.T) {
	oldTimeout := writeTimeout
	writeTimeout = 500 * time.Millisecond
	t.Cleanup(func() { writeTimeout = oldTimeout })

	w := &recordingBlockingWriter{started: make(chan struct{}), release: make(chan struct{})}
	c := &Client{
		input:   w,
		done:    make(chan struct{}),
		exited:  make(chan struct{}),
		pending: map[string]chan Packet{},
		cancel:  func() {},
	}
	c.startWritePump()
	t.Cleanup(c.Close)

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	go func() { _ = c.Call(ctx1, "hold", nil, nil) }()
	select {
	case <-w.started:
	case <-time.After(time.Second):
		t.Fatal("first write did not start")
	}

	// Second call expires while queued behind the first write.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel2()
	err := c.Call(ctx2, "never-sent", nil, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("queued timeout err = %v, want context.DeadlineExceeded", err)
	}

	close(w.release)
	if err := c.Notify("after-queued-timeout", map[string]string{"ok": "1"}); err != nil {
		t.Fatalf("connection unusable after queued timeout: %v", err)
	}
	select {
	case <-c.Done():
		t.Fatal("timeout before write started closed the connection")
	default:
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	for _, f := range w.frames {
		var p Packet
		if err := json.Unmarshal([]byte(f), &p); err != nil {
			t.Fatalf("bad written frame %q: %v", f, err)
		}
		if p.Method == "never-sent" {
			t.Fatalf("timed-out queued call still wrote a frame: %s", f)
		}
	}
}

func TestCallShorterCallerDeadlineWinsOverWriteBudget(t *testing.T) {
	oldTimeout := writeTimeout
	writeTimeout = 2 * time.Second
	t.Cleanup(func() { writeTimeout = oldTimeout })

	c, _, _, stop := NewPipe(nil)
	defer stop()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := c.Call(ctx, "session/prompt", nil, nil)
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("Call took %v, did not honor shorter caller deadline", elapsed)
	}
}

func TestCallCancelableFinishesPartialFrameBeforeCancel(t *testing.T) {
	c, decoder, encoder := pipeClient(t, nil)
	timeout := time.AfterFunc(3*time.Second, func() { c.Close() })
	defer timeout.Stop()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	// The decoder's first read from the synchronous pipe cannot consume
	// this entire request. Cancel while the writer still owns the frame.
	go func() { done <- c.CallCancelable(ctx, "session/set_config_option", make([]byte, 64<<10), nil) }()
	if tok, err := decoder.Token(); err != nil || tok != json.Delim('{') {
		t.Fatalf("start: %v %v", tok, err)
	}
	cancel()
	var id json.RawMessage
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			t.Fatal(err)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			t.Fatal(err)
		}
		if key == "id" {
			id = value
		}
	}
	if tok, err := decoder.Token(); err != nil || tok != json.Delim('}') {
		t.Fatalf("end: %v %v", tok, err)
	}
	var pkt Packet
	if err := decoder.Decode(&pkt); err != nil {
		t.Fatal(err)
	}
	var params struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if pkt.Method != "$/cancel_request" || len(id) == 0 || json.Unmarshal(pkt.Params, &params) != nil || string(params.RequestID) != string(id) {
		t.Fatalf("cancel: %+v", pkt)
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	go func() { done <- c.Call(context.Background(), "next", nil, nil) }()
	var next Packet
	if err := decoder.Decode(&next); err != nil || next.Method != "next" {
		t.Fatalf("next: %+v %v", next, err)
	}
	if err := encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": next.ID, "result": map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
