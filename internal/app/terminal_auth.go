package app

import (
	"context"
	"errors"
	"slices"
	"strings"

	"fx-desktop/internal/acp"
)

type terminalMethod struct {
	Type, ID, Name string
	Args           []string
}
type pendingLogin struct {
	methods []terminalMethod
	running bool
	result  chan bool
}

// Never treat arbitrary server arguments as a local command. Only the three
// sign-in flows supported by fx acp login are valid in the console.
func terminalMethods(methods []terminalMethod) []terminalMethod {
	var accepted []terminalMethod
	for _, m := range methods {
		if m.Type != "terminal" || m.Name == "" {
			continue
		}
		if slices.Equal(m.Args, []string{"login"}) || slices.Equal(m.Args, []string{"login", "google"}) || slices.Equal(m.Args, []string{"login", "google", "--api-key"}) {
			accepted = append(accepted, m)
		}
	}
	return accepted
}

func (c *chatSession) openWithLogin(ctx context.Context, client *acp.Client, method string, params, result any, methods []terminalMethod) error {
	err := client.Call(ctx, method, params, result)
	methods = terminalMethods(methods)
	for method == "session/new" && len(methods) > 0 {
		var rpc *acp.Error
		if !errors.As(err, &rpc) || rpc.Code != -32000 {
			break
		}
		login := &pendingLogin{methods: methods, result: make(chan bool, 1)}
		c.mu.Lock()
		c.login = login
		c.problem = err.Error()
		c.mu.Unlock()
		c.invalidate()
		var ok bool
		select {
		case ok = <-login.result:
		case <-c.handshakeCtx.Done():
			return c.handshakeCtx.Err()
		case <-client.Done():
			return acp.ErrClosed
		}
		c.mu.Lock()
		c.login = nil
		c.problem = ""
		c.mu.Unlock()
		if !ok {
			continue
		}
		retry, cancel := context.WithTimeout(c.handshakeCtx, c.openingBudget())
		err = client.Call(retry, method, params, result)
		cancel()
	}
	return err
}

func (s *ProjectWindow) startLogin(chat *chatSession, login *pendingLogin, index int) {
	chat.mu.Lock()
	if s.chat != chat || chat.closed || login == nil || chat.login != login || login.running || index < 0 || index >= len(login.methods) {
		chat.mu.Unlock()
		return
	}
	login.running = true
	m := login.methods[index]
	cmd := append([]string{chat.executable}, chat.globalArgs...)
	cmd = append(cmd, "acp")
	cmd = append(cmd, chat.args...)
	cmd = append(cmd, m.Args...)
	chat.mu.Unlock()
	run := &consoleRun{title: m.Name, command: strings.Join(cmd, " "), interactiveFx: true, focusPending: true}
	run.done = func(code int) {
		login.result <- code == 0
		if code == 0 {
			go s.coord.refreshAccountState(s)
		}
	}
	run.onAbandon = func() { login.result <- false }
	if _, err := s.coord.startConsoleTerminal(s, run, cmd); err != nil {
		login.result <- false
	}
	s.invalidate()
}
