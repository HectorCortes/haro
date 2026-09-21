package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"

	"github.com/HectorCortes/haro/internal/adapter"
	"github.com/HectorCortes/haro/internal/process"
)

var (
	errProviderDied   = errors.New("provider_died")
	errProviderClosed = errors.New("provider closed")
)

const maxHeaderSize = 16 * 1024

type client struct {
	handle *process.Handle
	stdin  io.WriteCloser

	writeMu  sync.Mutex
	mu       sync.Mutex
	pending  map[string]chan rpcResult
	sessions map[string]*session
	deadErr  error
	closed   bool
	done     chan struct{}

	closeOnce  sync.Once
	nextID     int64
	permission bool
}

type rpcResult struct {
	result json.RawMessage
	err    error
}

type rpcRequest struct {
	id     json.RawMessage
	method string
	params json.RawMessage
}

// startClient owns exactly one provider subprocess. Its environment is set by
// the caller before cmd.Start; no ambient process environment is added.
func startClient(ctx context.Context, executable string, argv []string, env []string) (*client, error) {
	cmd := exec.Command(executable, argv...)
	cmd.Env = append([]string(nil), env...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("acp stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("acp stdout pipe: %w", err)
	}
	cmd.Stderr = io.Discard
	handle, err := process.Start(ctx, cmd)
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("acp launch: %w", err)
	}
	c := &client{
		handle:   handle,
		stdin:    stdin,
		pending:  make(map[string]chan rpcResult),
		sessions: make(map[string]*session),
		done:     make(chan struct{}),
		nextID:   1,
	}
	reader := bufio.NewReaderSize(stdout, 4096)
	go c.readLoop(reader)
	go func() { _ = handle.Wait() }()
	return c, nil
}

func (c *client) request(ctx context.Context, method string, params map[string]any) (json.RawMessage, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	body, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("acp %s params: %w", method, err)
	}
	c.mu.Lock()
	if c.deadErr != nil {
		err := c.deadErr
		c.mu.Unlock()
		return nil, err
	}
	id := c.nextID
	c.nextID++
	idRaw := json.RawMessage(strconv.FormatInt(id, 10))
	key := idKey(idRaw)
	resultCh := make(chan rpcResult, 1)
	c.pending[key] = resultCh
	c.mu.Unlock()

	message := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  json.RawMessage(body),
	}
	if err := c.write(message); err != nil {
		c.removePending(key)
		c.mu.Lock()
		deadErr := c.deadErr
		c.mu.Unlock()
		if deadErr != nil {
			return nil, deadErr
		}
		c.fail(err)
		return nil, err
	}
	select {
	case response := <-resultCh:
		return response.result, response.err
	case <-ctx.Done():
		c.removePending(key)
		return nil, ctx.Err()
	case <-c.done:
		c.removePending(key)
		c.mu.Lock()
		err := c.deadErr
		c.mu.Unlock()
		if err == nil {
			err = errProviderClosed
		}
		return nil, err
	}
}

func (c *client) write(message map[string]any) error {
	b, err := json.Marshal(message)
	if err != nil {
		return fmt.Errorf("acp encode: %w", err)
	}
	if len(b) > MaxFrameSize {
		return fmt.Errorf("protocol: oversized frame: %d bytes", len(b))
	}
	frame := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(b))
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := io.WriteString(c.stdin, frame); err != nil {
		return fmt.Errorf("acp write header: %w", err)
	}
	if _, err := c.stdin.Write(b); err != nil {
		return fmt.Errorf("acp write body: %w", err)
	}
	return nil
}

func (c *client) respond(id json.RawMessage, result any, rpcErr *wireError) error {
	message := map[string]any{"jsonrpc": "2.0", "id": id}
	if rpcErr != nil {
		message["error"] = rpcErr
	} else {
		message["result"] = result
	}
	return c.write(message)
}

func (c *client) readLoop(reader *bufio.Reader) {
	for {
		frame, err := readFrame(reader)
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = fmt.Errorf("%w: provider closed stdio", errProviderDied)
			}
			c.fail(err)
			return
		}
		if err := c.dispatch(frame); err != nil {
			c.fail(err)
			return
		}
	}
}

func (c *client) dispatch(frame []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(frame, &fields); err != nil {
		return fmt.Errorf("protocol: malformed JSON: %w", err)
	}
	if fields == nil {
		return errors.New("protocol: JSON-RPC message must be an object")
	}
	for key := range fields {
		switch key {
		case "jsonrpc", "id", "method", "params", "result", "error":
		default:
			return fmt.Errorf("protocol: unknown JSON-RPC field %q", key)
		}
	}
	if string(fields["jsonrpc"]) != `"2.0"` {
		return errors.New("protocol: jsonrpc must be \"2.0\"")
	}
	methodRaw, hasMethod := fields["method"]
	if hasMethod {
		if fields["result"] != nil || fields["error"] != nil {
			return errors.New("protocol: request has response fields")
		}
		var method string
		if err := json.Unmarshal(methodRaw, &method); err != nil || method == "" {
			return errors.New("protocol: method must be a non-empty string")
		}
		params, ok := fields["params"]
		if !ok {
			return fmt.Errorf("protocol: %s is missing params", method)
		}
		if fields["id"] != nil {
			if idKey(fields["id"]) == "" {
				return errors.New("protocol: request has invalid id")
			}
			if method != "session/request_permission" {
				return fmt.Errorf("protocol: unsupported provider request %q", method)
			}
			return c.dispatchPermission(rpcRequest{id: fields["id"], method: method, params: params})
		}
		if method != "session/update" {
			return fmt.Errorf("protocol: unsupported provider notification %q", method)
		}
		return c.dispatchUpdate(params)
	}
	if fields["id"] == nil {
		return errors.New("protocol: response is missing id")
	}
	if fields["params"] != nil {
		return errors.New("protocol: response has params")
	}
	if fields["result"] != nil && fields["error"] != nil {
		return errors.New("protocol: response has both result and error")
	}
	if fields["result"] == nil && fields["error"] == nil {
		return errors.New("protocol: response has neither result nor error")
	}
	key := idKey(fields["id"])
	if key == "" {
		return errors.New("protocol: invalid response id")
	}
	c.mu.Lock()
	resultCh, ok := c.pending[key]
	if ok {
		delete(c.pending, key)
	}
	c.mu.Unlock()
	if !ok {
		return fmt.Errorf("protocol: response id %s was not requested", key)
	}
	response := rpcResult{}
	if raw, ok := fields["result"]; ok {
		response.result = append(json.RawMessage(nil), raw...)
	} else {
		wireErr, err := decodeWireError(fields["error"])
		if err != nil {
			return fmt.Errorf("protocol: malformed error response: %w", err)
		}
		response.err = fmt.Errorf("provider error %d: %s", wireErr.Code, wireErr.Message)
	}
	resultCh <- response
	close(resultCh)
	return nil
}

type wireError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func decodeWireError(data []byte) (wireError, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return wireError{}, errors.New("error must be an object")
	}
	for key := range fields {
		if key != "code" && key != "message" && key != "data" {
			return wireError{}, fmt.Errorf("unknown field %q", key)
		}
	}
	var result wireError
	if err := json.Unmarshal(data, &result); err != nil || result.Message == "" {
		return wireError{}, errors.New("code and message are required")
	}
	if _, ok := fields["code"]; !ok {
		return wireError{}, errors.New("code is required")
	}
	return result, nil
}

func (c *client) dispatchUpdate(params json.RawMessage) error {
	var p struct {
		SessionID string         `json:"sessionId"`
		Cursor    int64          `json:"cursor"`
		Delta     map[string]any `json:"delta"`
	}
	if err := unmarshalExact(params, &p, "sessionId", "cursor", "delta"); err != nil {
		return fmt.Errorf("protocol: invalid session/update: %w", err)
	}
	if p.SessionID == "" || p.Cursor <= 0 || p.Delta == nil {
		return errors.New("protocol: invalid session/update values")
	}
	c.mu.Lock()
	s := c.sessions[p.SessionID]
	c.mu.Unlock()
	if s == nil {
		return errors.New("protocol: update references unknown session")
	}
	return s.update(p.Cursor, p.Delta)
}

func (c *client) dispatchPermission(req rpcRequest) error {
	var p struct {
		SessionID   string   `json:"sessionId"`
		Kind        string   `json:"kind"`
		Description string   `json:"description"`
		Options     []string `json:"options"`
	}
	if err := unmarshalExact(req.params, &p, "sessionId", "kind", "description", "options"); err != nil {
		return fmt.Errorf("protocol: invalid session/request_permission: %w", err)
	}
	if p.SessionID == "" || p.Kind == "" || p.Description == "" || len(p.Options) == 0 {
		return errors.New("protocol: invalid permission request values")
	}
	c.mu.Lock()
	permission := c.permission
	s := c.sessions[p.SessionID]
	c.mu.Unlock()
	if !permission {
		return errors.New("unsupported_capability: permission was not negotiated")
	}
	if s == nil {
		return errors.New("protocol: permission references unknown session")
	}
	go func() {
		decision, err := s.host.RequestPermission(context.Background(), adapter.PermissionRequest{
			Kind: p.Kind, Description: p.Description, Options: append([]string(nil), p.Options...),
		})
		if err != nil {
			_ = c.respond(req.id, nil, &wireError{Code: -32001, Message: err.Error()})
			return
		}
		for _, option := range p.Options {
			if decision.Option == option {
				_ = c.respond(req.id, map[string]any{"option": decision.Option}, nil)
				return
			}
		}
		_ = c.respond(req.id, nil, &wireError{Code: -32002, Message: "permission decision is not announced"})
	}()
	return nil
}

func (c *client) register(s *session) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.deadErr != nil {
		return c.deadErr
	}
	if _, exists := c.sessions[s.id]; exists {
		return fmt.Errorf("protocol: duplicate session id %q", s.id)
	}
	c.sessions[s.id] = s
	return nil
}

func (c *client) removePending(key string) {
	c.mu.Lock()
	delete(c.pending, key)
	c.mu.Unlock()
}

func (c *client) fail(err error) {
	if err == nil {
		err = errProviderDied
	}
	if !strings.Contains(err.Error(), "protocol:") && errors.Is(err, errProviderDied) {
		err = fmt.Errorf("%w: provider process ended before a confirmed response", errProviderDied)
	}
	c.mu.Lock()
	if c.closed || c.deadErr != nil {
		c.mu.Unlock()
		return
	}
	c.deadErr = err
	pending := c.pending
	c.pending = make(map[string]chan rpcResult)
	sessions := make([]*session, 0, len(c.sessions))
	for _, s := range c.sessions {
		sessions = append(sessions, s)
	}
	c.mu.Unlock()
	for _, ch := range pending {
		ch <- rpcResult{err: err}
		close(ch)
	}
	for _, s := range sessions {
		s.fail(err)
	}
	c.closeProcess()
}

func (c *client) closeProcess() {
	c.closeOnce.Do(func() {
		close(c.done)
		_ = c.stdin.Close()
		_ = c.handle.Kill()
	})
}

func (c *client) close() {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
	}
	c.mu.Unlock()
	c.closeProcess()
}

func idKey(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) != nil || s == "" {
			return ""
		}
		return "s:" + s
	}
	if trimmed[0] == '-' || (trimmed[0] >= '0' && trimmed[0] <= '9') {
		var n json.Number
		if json.Unmarshal(trimmed, &n) != nil {
			return ""
		}
		return "n:" + n.String()
	}
	return ""
}

func readFrame(reader *bufio.Reader) ([]byte, error) {
	var header bytes.Buffer
	contentLength := -1
	for {
		line, err := readHeaderLine(reader, &header)
		if err != nil {
			return nil, fmt.Errorf("protocol: malformed framing: %w", err)
		}
		if line == "" {
			break
		}
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			return nil, errors.New("protocol: malformed framing header")
		}
		name := strings.ToLower(strings.TrimSpace(parts[0]))
		value := strings.TrimSpace(parts[1])
		switch name {
		case "content-length":
			if contentLength >= 0 {
				return nil, errors.New("protocol: duplicate content-length")
			}
			n, err := strconv.Atoi(value)
			if err != nil || n < 0 {
				return nil, errors.New("protocol: invalid content-length")
			}
			contentLength = n
		case "content-type":
			// ACP fixtures may include the customary JSON-RPC content type.
		default:
			return nil, fmt.Errorf("protocol: unknown framing header %q", name)
		}
	}
	if contentLength < 0 {
		return nil, errors.New("protocol: missing content-length")
	}
	if contentLength > MaxFrameSize {
		return nil, fmt.Errorf("protocol: oversized frame: %d bytes", contentLength)
	}
	body := make([]byte, contentLength)
	if _, err := io.ReadFull(reader, body); err != nil {
		return nil, fmt.Errorf("protocol: truncated frame: %w", err)
	}
	return body, nil
}

func readHeaderLine(reader *bufio.Reader, header *bytes.Buffer) (string, error) {
	for {
		part, err := reader.ReadSlice('\n')
		if header.Len()+len(part) > maxHeaderSize {
			return "", errors.New("header exceeds limit")
		}
		header.Write(part)
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			return "", err
		}
		line := strings.TrimSuffix(header.String(), "\n")
		line = strings.TrimSuffix(line, "\r")
		header.Reset()
		return line, nil
	}
}

func unmarshalExact(data []byte, dst any, allowed ...string) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return errors.New("params must be an object")
	}
	allowedSet := make(map[string]struct{}, len(allowed))
	for _, key := range allowed {
		allowedSet[key] = struct{}{}
	}
	for key := range fields {
		if _, ok := allowedSet[key]; !ok {
			return fmt.Errorf("unknown field %q", key)
		}
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return err
	}
	return nil
}
