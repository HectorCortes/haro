package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const (
	InteractionPending          = "pending"
	InteractionResolving        = "resolving"
	InteractionResolved         = "resolved"
	InteractionResolutionFailed = "resolution_failed"
)

var (
	ErrInteractionConflict         = errors.New("interaction conflict")
	ErrInteractionResolving        = errors.New("interaction resolution in progress")
	ErrInteractionAlreadyResolved  = errors.New("interaction already resolved")
	ErrInteractionResolutionFailed = errors.New("interaction resolution failed")
)

// interactionsRepo implements InteractionRepository with CAS idempotency.
type interactionsRepo struct {
	store *SQLiteStore
}

func (r *interactionsRepo) Create(ctx context.Context, i *Interaction) error {
	if err := validateInteraction(i); err != nil {
		return ErrCheckViolation
	}
	decisions, err := marshalDecisions(i.AvailableDecisions)
	if err != nil {
		return fmt.Errorf("marshal available decisions: %w", err)
	}
	_, err = r.store.exec(ctx, `INSERT INTO interactions(id, attempt_id, type, status, decision, idempotency_key, available_decisions, resolution_error, resolved_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, i.ID, i.AttemptID, i.Type, i.Status, i.Decision, i.IdempotencyKey, decisions, i.ResolutionError, i.ResolvedAt)
	if err != nil {
		return normalizeSQLiteError(err)
	}
	return nil
}

func (r *interactionsRepo) Get(ctx context.Context, id string) (*Interaction, error) {
	row := r.store.queryRow(ctx, `SELECT id, attempt_id, type, status, decision, idempotency_key, available_decisions, resolution_error, resolved_at FROM interactions WHERE id = ?`, id)
	var it Interaction
	var dec, decisions, resolutionErr sql.NullString
	var resAt sql.NullString
	if err := row.Scan(&it.ID, &it.AttemptID, &it.Type, &it.Status, &dec, &it.IdempotencyKey, &decisions, &resolutionErr, &resAt); err != nil {
		return nil, normalizeSQLiteError(err)
	}
	if dec.Valid {
		it.Decision = &dec.String
	}
	if decisions.Valid && decisions.String != "" {
		if err := json.Unmarshal([]byte(decisions.String), &it.AvailableDecisions); err != nil {
			return nil, fmt.Errorf("decode available decisions: %w", err)
		}
	}
	if resolutionErr.Valid {
		it.ResolutionError = &resolutionErr.String
	}
	if resAt.Valid {
		it.ResolvedAt = &resAt.String
	}
	return &it, nil
}

func (r *interactionsRepo) BeginResolution(ctx context.Context, id, idempotencyKey, decision string) (*Interaction, error) {
	current, err := r.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if current.IdempotencyKey != idempotencyKey {
		return nil, ErrUniqueViolation
	}
	if !decisionAnnounced(current.AvailableDecisions, decision) {
		return nil, ErrInteractionConflict
	}
	switch current.Status {
	case InteractionResolved:
		if current.Decision != nil && *current.Decision == decision {
			return current, nil
		}
		return nil, ErrInteractionAlreadyResolved
	case InteractionResolutionFailed:
		return nil, ErrInteractionResolutionFailed
	case InteractionResolving:
		return nil, ErrInteractionResolving
	case InteractionPending:
		// Continue to the atomic pending -> resolving CAS below.
	default:
		return nil, ErrInteractionConflict
	}
	result, err := r.store.exec(ctx, `UPDATE interactions SET status = ?, decision = ?, resolution_error = NULL WHERE id = ? AND status = ? AND idempotency_key = ?`, InteractionResolving, decision, id, InteractionPending, idempotencyKey)
	if err != nil {
		return nil, normalizeSQLiteError(err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return nil, normalizeSQLiteError(err)
	}
	if changed != 1 {
		return r.resolveRace(ctx, id, idempotencyKey, decision)
	}
	return r.Get(ctx, id)
}

func (r *interactionsRepo) CompleteResolution(ctx context.Context, id, idempotencyKey, decision string) (*Interaction, error) {
	current, err := r.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if current.IdempotencyKey != idempotencyKey {
		return nil, ErrUniqueViolation
	}
	if current.Status == InteractionResolved && current.Decision != nil && *current.Decision == decision {
		return current, nil
	}
	if current.Status != InteractionResolving || current.Decision == nil || *current.Decision != decision {
		if current.Status == InteractionResolutionFailed {
			return nil, ErrInteractionResolutionFailed
		}
		return nil, ErrInteractionConflict
	}
	now := time.Now().UTC().Format(time.RFC3339)
	result, err := r.store.exec(ctx, `UPDATE interactions SET status = ?, resolved_at = ?, resolution_error = NULL WHERE id = ? AND status = ? AND idempotency_key = ? AND decision = ?`, InteractionResolved, now, id, InteractionResolving, idempotencyKey, decision)
	if err != nil {
		return nil, normalizeSQLiteError(err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return nil, normalizeSQLiteError(err)
	}
	if changed != 1 {
		return r.resolveRace(ctx, id, idempotencyKey, decision)
	}
	return r.Get(ctx, id)
}

func (r *interactionsRepo) FailResolution(ctx context.Context, id, idempotencyKey, reason string) (*Interaction, error) {
	current, err := r.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if current.IdempotencyKey != idempotencyKey {
		return nil, ErrUniqueViolation
	}
	if current.Status == InteractionResolutionFailed {
		return current, nil
	}
	if current.Status != InteractionResolving {
		return nil, ErrInteractionConflict
	}
	result, err := r.store.exec(ctx, `UPDATE interactions SET status = ?, resolution_error = ? WHERE id = ? AND status = ? AND idempotency_key = ?`, InteractionResolutionFailed, reason, id, InteractionResolving, idempotencyKey)
	if err != nil {
		return nil, normalizeSQLiteError(err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return nil, normalizeSQLiteError(err)
	}
	if changed != 1 {
		return r.resolveRace(ctx, id, idempotencyKey, "")
	}
	return r.Get(ctx, id)
}

// Resolve is retained for repository callers that do not need to expose the
// provider-application window. The broker uses BeginResolution and
// CompleteResolution separately so a crash cannot be mistaken for success.
func (r *interactionsRepo) Resolve(ctx context.Context, id, idempotencyKey, decision string) (*Interaction, error) {
	current, err := r.BeginResolution(ctx, id, idempotencyKey, decision)
	if err != nil {
		return nil, err
	}
	if current.Status == InteractionResolved {
		return current, nil
	}
	return r.CompleteResolution(ctx, id, idempotencyKey, decision)
}

func (r *interactionsRepo) resolveRace(ctx context.Context, id, key, decision string) (*Interaction, error) {
	current, err := r.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if current.IdempotencyKey != key {
		return nil, ErrUniqueViolation
	}
	if current.Status == InteractionResolved && current.Decision != nil && (decision == "" || *current.Decision == decision) {
		return current, nil
	}
	if current.Status == InteractionResolving {
		return nil, ErrInteractionResolving
	}
	return nil, ErrInteractionConflict
}

func validateInteraction(i *Interaction) error {
	if i == nil || i.ID == "" || i.AttemptID == "" || i.Type == "" || i.IdempotencyKey == "" {
		return ErrCheckViolation
	}
	if i.Type != "permission" && i.Type != "question" {
		return ErrCheckViolation
	}
	if i.Status != InteractionPending && i.Status != InteractionResolving && i.Status != InteractionResolved && i.Status != InteractionResolutionFailed {
		return ErrCheckViolation
	}
	if i.Status == InteractionResolved && i.Decision == nil {
		return ErrCheckViolation
	}
	return nil
}

func marshalDecisions(decisions []string) (string, error) {
	if decisions == nil {
		return "[]", nil
	}
	b, err := json.Marshal(decisions)
	return string(b), err
}

func decisionAnnounced(decisions []string, decision string) bool {
	if len(decisions) == 0 {
		// Legacy rows predate persisted announcements. The broker still requires
		// the announcement event before it calls this repository method.
		return true
	}
	for _, candidate := range decisions {
		if candidate == decision {
			return true
		}
	}
	return false
}
