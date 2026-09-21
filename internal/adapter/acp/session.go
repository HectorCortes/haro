package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/HectorCortes/haro/internal/adapter"
)

type session struct {
	client  *client
	host    adapter.SessionHost
	id      string
	neg     adapter.Capabilities
	timeout time.Duration

	events    chan adapter.SessionEvent
	mu        sync.Mutex
	cursor    int64
	closed    bool
	cancelled bool
	closeOnce sync.Once
}

func newSession(ctx context.Context, c *client, bundle adapter.SessionBundle, host adapter.SessionHost, neg adapter.Capabilities, timeout time.Duration) (*session, error) {
	if host == nil {
		return nil, errors.New("acp session host is required")
	}
	requestCtx, cancel := boundedContext(ctx, timeout)
	defer cancel()
	result, err := c.request(requestCtx, "session/new", TranslateSessionNew(bundle))
	if err != nil {
		return nil, fmt.Errorf("session/new: %w", err)
	}
	var response struct {
		SessionID string `json:"sessionId"`
	}
	if err := unmarshalExact(result, &response, "sessionId"); err != nil || response.SessionID == "" {
		if err == nil {
			err = errors.New("sessionId must be non-empty")
		}
		return nil, fmt.Errorf("protocol: invalid session/new result: %w", err)
	}
	s := &session{
		client:  c,
		host:    host,
		id:      response.SessionID,
		neg:     neg,
		timeout: timeout,
		events:  make(chan adapter.SessionEvent, 32),
	}
	if err := c.register(s); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *session) Prompt(ctx context.Context, input adapter.PromptInput) (<-chan adapter.SessionEvent, error) {
	s.mu.Lock()
	if s.closed || s.cancelled {
		s.mu.Unlock()
		return nil, errors.New("session is closed")
	}
	s.mu.Unlock()
	requestCtx, cancel := boundedContext(ctx, s.timeout)
	defer cancel()
	result, err := s.client.request(requestCtx, "session/prompt", TranslatePrompt(s.id, input))
	if err != nil {
		return nil, fmt.Errorf("session/prompt: %w", err)
	}
	if err := validateEmptyObject(result); err != nil {
		return nil, fmt.Errorf("protocol: invalid session/prompt result: %w", err)
	}
	return s.events, nil
}

func (s *session) Cancel(ctx context.Context) error {
	s.mu.Lock()
	if s.cancelled {
		s.mu.Unlock()
		return nil
	}
	s.cancelled = true
	s.mu.Unlock()
	requestCtx, cancel := boundedContext(ctx, s.timeout)
	defer cancel()
	result, err := s.client.request(requestCtx, "session/cancel", TranslateCancel(s.id))
	if err != nil {
		return fmt.Errorf("session/cancel: %w", err)
	}
	if err := validateEmptyObject(result); err != nil {
		return fmt.Errorf("protocol: invalid session/cancel result: %w", err)
	}
	s.closeEvents()
	s.client.close()
	return nil
}

func (s *session) LoadPrevious(_ context.Context, _ string) error {
	return adapter.ErrUnsupportedCapability
}

func (s *session) Terminal(_ context.Context) (adapter.TerminalHandle, error) {
	return adapter.TerminalHandle{}, adapter.ErrUnsupportedCapability
}

func (s *session) update(cursor int64, delta map[string]any) error {
	s.mu.Lock()
	if s.closed || s.cancelled {
		s.mu.Unlock()
		return errors.New("protocol: update arrived after session close")
	}
	if cursor <= s.cursor {
		s.mu.Unlock()
		return errors.New("protocol: session/update cursor is not monotonic")
	}
	s.cursor = cursor
	eventType := "output_delta"
	if kind, ok := delta["type"].(string); ok {
		switch kind {
		case "completed":
			eventType = "completed"
		case "failed":
			eventType = "failed"
		}
	}
	if event, ok := delta["event"].(string); ok {
		switch event {
		case "completed":
			eventType = "completed"
		case "failed":
			eventType = "failed"
		}
	}
	payload, err := json.Marshal(delta)
	if err != nil {
		s.mu.Unlock()
		return fmt.Errorf("protocol: invalid update delta: %w", err)
	}
	if eventType == "completed" || eventType == "failed" {
		s.closed = true
	}
	s.mu.Unlock()
	select {
	case s.events <- adapter.SessionEvent{Cursor: cursor, Type: eventType, Payload: payload}:
	default:
		return errors.New("protocol: session event buffer exceeded")
	}
	if eventType == "completed" || eventType == "failed" {
		s.closeEvents()
	}
	return nil
}

func (s *session) fail(err error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.cursor++
	cursor := s.cursor
	s.mu.Unlock()
	payload, _ := json.Marshal(map[string]any{"code": errorCode(err), "message": err.Error()})
	select {
	case s.events <- adapter.SessionEvent{Cursor: cursor, Type: "failed", Payload: payload}:
	default:
	}
	s.closeEvents()
}

func (s *session) closeEvents() {
	s.closeOnce.Do(func() { close(s.events) })
}

func (s *session) SessionTransport() (adapter.SessionTransport, bool) {
	if s.id == "" {
		return adapter.SessionTransport{}, false
	}
	return adapter.SessionTransport{
		NativeSessionID: s.id,
		ProtocolVersion: s.neg.ProtocolVersion,
		Extra:           map[string]any{"transport": "stdio-jsonrpc"},
	}, true
}

func boundedContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, timeout)
}

func validateEmptyObject(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return errors.New("result must be an object")
	}
	if len(fields) != 0 {
		return errors.New("result contains unsupported fields")
	}
	return nil
}

func errorCode(err error) string {
	if errors.Is(err, errProviderDied) {
		return "provider_died"
	}
	if strings.Contains(err.Error(), "protocol:") {
		return "protocol_error"
	}
	return "provider_error"
}
