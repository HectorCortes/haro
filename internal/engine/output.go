package engine

import (
	"bytes"
	"io"
	"os"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/limits"
)

const (
	maxLine = 10 * 1024 * 1024
	maxLog  = 20 * 1024 * 1024
)

func newCapture() *limits.CaptureWriter { return limits.NewCaptureWriter() }

// lines calls each for every complete line written to it. Longer lines than
// maxLine are dropped: no CLI needs them to report its result.
type lines struct {
	each func([]byte)
	buf  []byte
	skip bool
}

func (l *lines) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		chunk, rest, found := bytes.Cut(p, []byte("\n"))
		if !l.skip && len(l.buf)+len(chunk) <= maxLine {
			l.buf = append(l.buf, chunk...)
		} else {
			l.skip, l.buf = true, nil
		}
		if !found {
			break
		}
		l.flush()
		p = rest
	}
	return n, nil
}

func (l *lines) flush() {
	if !l.skip && len(bytes.TrimSpace(l.buf)) > 0 {
		l.each(l.buf)
	}
	l.buf, l.skip = l.buf[:0], false
}

// notesFile has, in the evidence of an attempt, what the hook of a CLI decided.
const notesFile = "hooks.jsonl"

// notes gives to a parser the lines added to a file since the last time.
type notes struct {
	path string
	to   agent.Noter
	at   int64
}

func (n *notes) read() {
	f, err := os.Open(n.path)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.NewSectionReader(f, n.at, maxLog))
	if err != nil {
		return
	}
	// A line that is not complete stays for the next time.
	data = data[:bytes.LastIndexByte(data, '\n')+1]
	n.at += int64(len(data))
	for line := range bytes.Lines(data) {
		n.to.Note(bytes.TrimSpace(line))
	}
}

// boundedFile keeps at most maxLog bytes and never makes the writer fail.
type boundedFile struct {
	f    *os.File
	left int
}

func createLog(path string) (*boundedFile, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	return &boundedFile{f, maxLog}, err
}

func (b *boundedFile) Write(p []byte) (int, error) {
	if keep := min(len(p), b.left); keep > 0 {
		written, _ := b.f.Write(p[:keep])
		b.left -= written
	}
	return len(p), nil
}

func (b *boundedFile) Close() { _ = b.f.Close() }

var _ io.Writer = (*boundedFile)(nil)
