package codex

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
)

type client struct {
	lines *bufio.Scanner
	out   io.Writer
}

func newClient(r io.Reader, w io.Writer) client {
	lines := bufio.NewScanner(r)
	lines.Buffer(nil, 10<<20)
	return client{lines, w}
}

func (c client) send(message map[string]any) error {
	data, _ := json.Marshal(message)
	_, err := c.out.Write(append(data, '\n'))
	return err
}

type rpcError struct {
	method string
	data   json.RawMessage
}

func (e *rpcError) Error() string {
	return fmt.Sprintf("codex app-server refused %s: %s", e.method, e.data)
}

func (c client) ask(id int, method string, params any) (json.RawMessage, error) {
	if err := c.send(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return nil, fmt.Errorf("codex app-server did not take %s: %w", method, err)
	}
	for c.lines.Scan() {
		var message struct {
			ID     *int            `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(c.lines.Bytes(), &message) != nil || message.ID == nil || *message.ID != id || message.Method != "" {
			continue
		}
		if message.Error != nil {
			return nil, &rpcError{method, message.Error}
		}
		return message.Result, nil
	}
	if err := c.lines.Err(); err != nil {
		return nil, fmt.Errorf("codex app-server did not answer %s: %w", method, err)
	}
	return nil, fmt.Errorf("codex app-server did not answer %s", method)
}

func (c client) initialize() (string, error) {
	result, err := c.ask(1, "initialize", map[string]any{"clientInfo": map[string]string{"name": "haro", "title": "Haro", "version": "1"}})
	if err != nil {
		return "", err
	}
	var first struct {
		UserAgent string `json:"userAgent"`
	}
	_ = json.Unmarshal(result, &first)
	return first.UserAgent, nil
}
