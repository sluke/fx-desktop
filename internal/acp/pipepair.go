package acp

import (
	"encoding/json"
	"io"
)

// NewPipe connects a Client to in-memory pipes for tests. fromClient decodes
// JSON-RPC frames the client sends; toClient encodes frames the harness writes
// back. stop closes both sides.
func NewPipe(onEvent func(Packet)) (client *Client, fromClient *json.Decoder, toClient *json.Encoder, stop func()) {
	serverRead, clientWrite := io.Pipe()
	clientRead, serverWrite := io.Pipe()
	c := &Client{
		input: clientWrite, done: make(chan struct{}), exited: make(chan struct{}),
		pending: make(map[string]chan Packet),
		cancel:  func() { clientRead.Close(); serverRead.Close() },
		onEvent: onEvent,
	}
	c.startWritePump()
	go func() {
		err := c.read(clientRead)
		if err == nil {
			err = ErrClosed
		}
		c.finish(err)
		c.markExited(nil)
	}()
	stop = func() {
		c.Close()
		serverWrite.Close()
	}
	return c, json.NewDecoder(serverRead), json.NewEncoder(serverWrite), stop
}