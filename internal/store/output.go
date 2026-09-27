package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	// MaxRetainedOutputBytes is deliberately much larger than the control-event
	// budget. Full operational output never enters attempt_events.payload.
	MaxRetainedOutputBytes = int64(256 * 1024 * 1024)
	// MaxOutputTailBytes bounds a CLI projection independently of retention.
	MaxOutputTailBytes = 16 * 1024
)

type outputRepo struct{ store *SQLiteStore }
type fakeOutputRepo struct{ store *FakeStore }

func (r *outputRepo) Append(ctx context.Context, attemptID, content string) error {
	if attemptID == "" {
		return ErrCheckViolation
	}
	current, err := r.Get(ctx, attemptID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	combined := content
	truncated := false
	if current != nil {
		combined = current.Content + content
		truncated = current.Truncated
	}
	if int64(len(combined)) > MaxRetainedOutputBytes {
		combined = combined[len(combined)-int(MaxRetainedOutputBytes):]
		truncated = true
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if current == nil {
		_, err = r.store.exec(ctx, `INSERT INTO attempt_output(attempt_id, content, updated_at, truncated) VALUES (?, ?, ?, ?)`, attemptID, combined, now, boolInt(truncated))
	} else {
		_, err = r.store.exec(ctx, `UPDATE attempt_output SET content = ?, updated_at = ?, truncated = ? WHERE attempt_id = ?`, combined, now, boolInt(truncated), attemptID)
	}
	return normalizeSQLiteError(err)
}

func (r *outputRepo) Get(ctx context.Context, attemptID string) (*RetainedOutput, error) {
	row := r.store.queryRow(ctx, `SELECT attempt_id, content, updated_at, truncated FROM attempt_output WHERE attempt_id = ?`, attemptID)
	var output RetainedOutput
	var truncated int
	if err := row.Scan(&output.AttemptID, &output.Content, &output.UpdatedAt, &truncated); err != nil {
		return nil, normalizeSQLiteError(err)
	}
	output.Bytes = int64(len(output.Content))
	output.Truncated = truncated != 0
	return &output, nil
}

func (r *outputRepo) Tail(ctx context.Context, attemptID string, lines int) (*RetainedOutput, error) {
	output, err := r.Get(ctx, attemptID)
	if err != nil {
		return nil, err
	}
	return projectOutputTail(output, lines), nil
}

func (r *outputRepo) Full(ctx context.Context, attemptID string) (*RetainedOutput, error) {
	return r.Get(ctx, attemptID)
}

func (r *outputRepo) Prune(ctx context.Context, now time.Time, policy RetentionPolicy) (int, error) {
	policy, err := policy.Normalize()
	if err != nil {
		return 0, err
	}
	cutoff := now.UTC().Add(-time.Duration(policy.Days) * 24 * time.Hour).Format(time.RFC3339)
	result, err := r.store.exec(ctx, `DELETE FROM attempt_output WHERE updated_at < ?`, cutoff)
	if err != nil {
		return 0, normalizeSQLiteError(err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return 0, normalizeSQLiteError(err)
	}
	return int(n), nil
}

func (r *fakeOutputRepo) Append(_ context.Context, attemptID, content string) error {
	if attemptID == "" {
		return ErrCheckViolation
	}
	r.store.mu.Lock()
	defer r.store.mu.Unlock()
	if _, ok := r.store.attempts[attemptID]; !ok {
		return fmt.Errorf("%w: FOREIGN KEY constraint failed", ErrForeignKeyViolation)
	}
	output := r.store.outputs[attemptID]
	if output == nil {
		output = &RetainedOutput{AttemptID: attemptID}
		r.store.outputs[attemptID] = output
	}
	output.Content += content
	if int64(len(output.Content)) > MaxRetainedOutputBytes {
		output.Content = output.Content[len(output.Content)-int(MaxRetainedOutputBytes):]
		output.Truncated = true
	}
	output.Bytes = int64(len(output.Content))
	output.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	return nil
}

func (r *fakeOutputRepo) Get(_ context.Context, attemptID string) (*RetainedOutput, error) {
	r.store.mu.Lock()
	defer r.store.mu.Unlock()
	output, ok := r.store.outputs[attemptID]
	if !ok {
		return nil, ErrNotFound
	}
	cp := *output
	return &cp, nil
}

func (r *fakeOutputRepo) Tail(ctx context.Context, attemptID string, lines int) (*RetainedOutput, error) {
	output, err := r.Get(ctx, attemptID)
	if err != nil {
		return nil, err
	}
	return projectOutputTail(output, lines), nil
}

func (r *fakeOutputRepo) Full(ctx context.Context, attemptID string) (*RetainedOutput, error) {
	return r.Get(ctx, attemptID)
}

func (r *fakeOutputRepo) Prune(_ context.Context, now time.Time, policy RetentionPolicy) (int, error) {
	policy, err := policy.Normalize()
	if err != nil {
		return 0, err
	}
	cutoff := now.UTC().Add(-time.Duration(policy.Days) * 24 * time.Hour)
	r.store.mu.Lock()
	defer r.store.mu.Unlock()
	removed := 0
	for attemptID, output := range r.store.outputs {
		updated, parseErr := time.Parse(time.RFC3339, output.UpdatedAt)
		if parseErr == nil && updated.Before(cutoff) {
			delete(r.store.outputs, attemptID)
			removed++
		}
	}
	return removed, nil
}

func projectOutputTail(output *RetainedOutput, lines int) *RetainedOutput {
	if output == nil {
		return nil
	}
	if lines <= 0 {
		lines = 1
	}
	trailingNewline := strings.HasSuffix(output.Content, "\n")
	parts := strings.Split(output.Content, "\n")
	if trailingNewline {
		parts = parts[:len(parts)-1]
	}
	if len(parts) > lines {
		parts = parts[len(parts)-lines:]
	}
	content := strings.Join(parts, "\n")
	if trailingNewline && content != "" {
		content += "\n"
	}
	truncated := output.Truncated
	if len(content) > MaxOutputTailBytes {
		content = content[len(content)-MaxOutputTailBytes:]
		truncated = true
	}
	return &RetainedOutput{AttemptID: output.AttemptID, Content: content, Bytes: int64(len(content)), UpdatedAt: output.UpdatedAt, Truncated: truncated}
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
