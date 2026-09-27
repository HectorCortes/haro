package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/HectorCortes/haro/internal/ipc/jsonrpc"
)

// discardConn is a net.Conn whose writes are discarded and whose reads report
// EOF. It lets a test drive Client.Call with no peer and no reader goroutine,
// so the test controls exactly when a response becomes available.
type discardConn struct{}

func (discardConn) Read([]byte) (int, error)         { return 0, io.EOF }
func (discardConn) Write(b []byte) (int, error)      { return len(b), nil }
func (discardConn) Close() error                     { return nil }
func (discardConn) LocalAddr() net.Addr              { return nil }
func (discardConn) RemoteAddr() net.Addr             { return nil }
func (discardConn) SetDeadline(time.Time) error      { return nil }
func (discardConn) SetReadDeadline(time.Time) error  { return nil }
func (discardConn) SetWriteDeadline(time.Time) error { return nil }

// newBareClient builds a Client with no reader loop so the test can supply the
// response itself and observe the response/close precedence in Call.
func newBareClient() *Client {
	return &Client{
		conn:          discardConn{},
		pending:       make(map[string]chan clientResponse),
		notifications: make(chan *jsonrpc.Message, 1),
		closed:        make(chan struct{}),
	}
}

// waitForPendingCall returns the response channel of the single in-flight call.
func waitForPendingCall(t *testing.T, client *Client) chan clientResponse {
	t.Helper()
	for i := 0; i < 1_000_000; i++ {
		client.mu.Lock()
		for _, response := range client.pending {
			client.mu.Unlock()
			return response
		}
		client.mu.Unlock()
		runtime.Gosched()
	}
	t.Fatal("call was never registered")
	return nil
}

// TestClientReturnsBufferedResponseWhenCloseRaces drives the lost-response
// sequence deterministically: the call is blocked waiting for its response
// when the transport's close signal fires, and the response then becomes
// available. The response must win over the close signal rather than being
// discarded. The scenario is repeated so the assertion never depends on a
// single scheduling of the client's select.
func TestClientReturnsBufferedResponseWhenCloseRaces(t *testing.T) {
	for attempt := 0; attempt < 64; attempt++ {
		client := newBareClient()
		done := make(chan clientResponse, 1)
		go func() {
			result, err := client.Call(context.Background(), "echo", nil)
			done <- clientResponse{result: result, err: err}
		}()

		response := waitForPendingCall(t, client)

		// The transport closes while the call is still waiting for a reply,
		// then the reply becomes available in the same window.
		close(client.closed)
		response <- clientResponse{result: json.RawMessage(`{"value":42}`)}

		select {
		case reply := <-done:
			if reply.err != nil {
				t.Fatalf("attempt %d: buffered response discarded: %v", attempt, reply.err)
			}
			if string(reply.result) != `{"value":42}` {
				t.Fatalf("attempt %d: result = %s", attempt, reply.result)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("attempt %d: Call did not return", attempt)
		}
	}
}

// TestClientClosedConnectionFailsPendingCall proves a call with no response
// still fails promptly when the connection closes, rather than hanging.
func TestClientClosedConnectionFailsPendingCall(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer serverConn.Close()
	client := NewClient(clientConn)
	defer client.Close()

	go func() {
		br := bufio.NewReader(serverConn)
		for {
			if _, err := jsonrpc.DecodeMessage(br); err != nil {
				return
			}
		}
	}()

	done := make(chan error, 1)
	go func() {
		_, err := client.Call(context.Background(), "health", nil)
		done <- err
	}()
	waitForPendingCall(t, client)

	if err := client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	select {
	case err := <-done:
		if !errors.Is(err, net.ErrClosed) && !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("closed call error = %v, want a closed-transport error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("closed call did not fail promptly")
	}
}

func TestClientMultiplexesMatchedResponsesAndNotifications(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	client := NewClient(clientConn)
	defer client.Close()
	go func() {
		br := bufio.NewReader(serverConn)
		defer serverConn.Close()
		for i := 0; i < 2; i++ {
			msg, err := jsonrpc.DecodeMessage(br)
			if err != nil {
				return
			}
			id := json.Number(msg.ID.Num)
			_ = jsonrpc.EncodeNotification(serverConn, "step.status_changed", map[string]any{"cursor": i})
			_ = jsonrpc.EncodeResponse(serverConn, id, map[string]int{"value": i + 10})
		}
	}()

	results := make(chan json.RawMessage, 2)
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			result, err := client.Call(context.Background(), "echo", map[string]int{"value": i})
			results <- result
			errs <- err
		}()
	}
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("Call: %v", err)
		}
		var got map[string]int
		if err := json.Unmarshal(<-results, &got); err != nil || got["value"] < 10 {
			t.Fatalf("result = %v (%v)", got, err)
		}
	}
	notification := <-client.Notifications()
	if notification.Method != "step.status_changed" || notification.Params == nil {
		t.Fatalf("notification = %+v", notification)
	}
}

func TestClientReturnsRemoteErrors(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	client := NewClient(clientConn)
	defer client.Close()
	go func() {
		br := bufio.NewReader(serverConn)
		msg, err := jsonrpc.DecodeMessage(br)
		if err == nil {
			_ = jsonrpc.EncodeError(serverConn, json.Number(msg.ID.Num), jsonrpc.RPCError{Code: -32003, Message: "headless mode not supported"})
		}
		_ = serverConn.Close()
	}()
	_, err := client.Call(context.Background(), "step.run", nil)
	if err == nil || !strings.Contains(err.Error(), "-32003") {
		t.Fatalf("remote error = %v", err)
	}
}

func TestClientCallWithLauncherUsesEndpointSeam(t *testing.T) {
	if _, err := CallWithLauncher(context.Background(), nil, nil, t.TempDir(), "health", nil); err == nil {
		t.Fatal("nil transport should fail before attempting a call")
	}
}
