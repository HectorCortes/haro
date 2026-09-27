package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"time"
)

const (
	ManagedSessionStarting            = "starting"
	ManagedSessionReady               = "ready"
	ManagedSessionRunning             = "running"
	ManagedSessionAwaitingInteraction = "awaiting_interaction"
	ManagedSessionCancelling          = "cancelling"
	ManagedSessionCompleted           = "completed"
	ManagedSessionFailed              = "failed"
	ManagedSessionCancelled           = "cancelled"
	ManagedSessionOrphaned            = "orphaned"
)

func isValidManagedSessionState(state string) bool {
	switch state {
	case ManagedSessionStarting, ManagedSessionReady, ManagedSessionRunning,
		ManagedSessionAwaitingInteraction, ManagedSessionCancelling,
		ManagedSessionCompleted, ManagedSessionFailed, ManagedSessionCancelled,
		ManagedSessionOrphaned:
		return true
	default:
		return false
	}
}

type managedSessionsRepo struct{ store *SQLiteStore }
type fakeManagedSessionsRepo struct{ s *FakeStore }

func normalizeManagedSession(s *ManagedSession) error {
	if s == nil || s.ID == "" || s.AttemptID == "" || s.BundleID == "" || s.AdapterName == "" {
		return errors.New("managed session identity is incomplete")
	}
	if !isValidManagedSessionState(s.State) {
		return fmt.Errorf("%w: managed_sessions.state", ErrCheckViolation)
	}
	if s.TransportExtra == "" {
		s.TransportExtra = "{}"
	}
	if s.CreatedAt == "" {
		s.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if s.LeaseAcquiredAt == "" {
		s.LeaseAcquiredAt = s.CreatedAt
	}
	if s.HeartbeatAt == "" {
		s.HeartbeatAt = s.CreatedAt
	}
	return nil
}

func cloneManagedSession(session *ManagedSession) *ManagedSession {
	if session == nil {
		return nil
	}
	cp := *session
	if session.EndedAt != nil {
		ended := *session.EndedAt
		cp.EndedAt = &ended
	}
	return &cp
}

func (r *managedSessionsRepo) Create(ctx context.Context, session *ManagedSession) error {
	if err := normalizeManagedSession(session); err != nil {
		return err
	}
	_, err := r.store.exec(ctx, `INSERT INTO managed_sessions(id, attempt_id, bundle_id, adapter_name, native_session_id, protocol_version, transport_extra, state, endpoint_generation, lease_holder, fencing_token, lease_acquired_at, lease_expires_at, heartbeat_at, created_at, ended_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		session.ID, session.AttemptID, session.BundleID, session.AdapterName, session.NativeSessionID, session.ProtocolVersion, session.TransportExtra, session.State, session.EndpointGeneration, session.LeaseHolder, session.FencingToken, session.LeaseAcquiredAt, session.LeaseExpiresAt, session.HeartbeatAt, session.CreatedAt, session.EndedAt)
	return normalizeSQLiteError(err)
}

func (r *managedSessionsRepo) Get(ctx context.Context, id string) (*ManagedSession, error) {
	row := r.store.queryRow(ctx, `SELECT id, attempt_id, bundle_id, adapter_name, native_session_id, protocol_version, transport_extra, state, endpoint_generation, lease_holder, fencing_token, lease_acquired_at, lease_expires_at, heartbeat_at, created_at, ended_at FROM managed_sessions WHERE id = ?`, id)
	var session ManagedSession
	var endedAt sql.NullString
	if err := row.Scan(&session.ID, &session.AttemptID, &session.BundleID, &session.AdapterName, &session.NativeSessionID, &session.ProtocolVersion, &session.TransportExtra, &session.State, &session.EndpointGeneration, &session.LeaseHolder, &session.FencingToken, &session.LeaseAcquiredAt, &session.LeaseExpiresAt, &session.HeartbeatAt, &session.CreatedAt, &endedAt); err != nil {
		return nil, normalizeSQLiteError(err)
	}
	if endedAt.Valid {
		session.EndedAt = &endedAt.String
	}
	return &session, nil
}

func (r *managedSessionsRepo) UpdateState(ctx context.Context, id, state string, endedAt *string) error {
	if !isValidManagedSessionState(state) {
		return fmt.Errorf("%w: managed_sessions.state", ErrCheckViolation)
	}
	if endedAt == nil && (state == ManagedSessionCompleted || state == ManagedSessionFailed || state == ManagedSessionCancelled || state == ManagedSessionOrphaned) {
		now := time.Now().UTC().Format(time.RFC3339)
		endedAt = &now
	}
	result, err := r.store.exec(ctx, `UPDATE managed_sessions SET state = ?, ended_at = COALESCE(?, ended_at) WHERE id = ?`, state, endedAt, id)
	if err != nil {
		return normalizeSQLiteError(err)
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return ErrNotFound
	}
	return nil
}

func (r *managedSessionsRepo) SetLease(ctx context.Context, id, holder string, fencingToken int64, acquiredAt, expiresAt string) error {
	result, err := r.store.exec(ctx, `UPDATE managed_sessions SET lease_holder = ?, fencing_token = ?, lease_acquired_at = ?, lease_expires_at = ? WHERE id = ?`, holder, fencingToken, acquiredAt, expiresAt, id)
	if err != nil {
		return normalizeSQLiteError(err)
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return ErrNotFound
	}
	return nil
}

func (r *managedSessionsRepo) SetIdentity(ctx context.Context, id, nativeSessionID string, protocolVersion int, transportExtra string) error {
	result, err := r.store.exec(ctx, `UPDATE managed_sessions SET native_session_id = ?, protocol_version = ?, transport_extra = ? WHERE id = ?`, nativeSessionID, protocolVersion, transportExtra, id)
	if err != nil {
		return normalizeSQLiteError(err)
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return ErrNotFound
	}
	return nil
}

func (r *managedSessionsRepo) Heartbeat(ctx context.Context, id, holder string, fencingToken int64, heartbeatAt string) error {
	result, err := r.store.exec(ctx, `UPDATE managed_sessions SET heartbeat_at = ? WHERE id = ? AND lease_holder = ? AND fencing_token = ?`, heartbeatAt, id, holder, fencingToken)
	if err != nil {
		return normalizeSQLiteError(err)
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return ErrNotFound
	}
	return nil
}

func (r *managedSessionsRepo) ListByState(ctx context.Context, state string) ([]*ManagedSession, error) {
	if !isValidManagedSessionState(state) {
		return nil, fmt.Errorf("%w: managed_sessions.state", ErrCheckViolation)
	}
	rows, err := r.store.query(ctx, `SELECT id, attempt_id, bundle_id, adapter_name, native_session_id, protocol_version, transport_extra, state, endpoint_generation, lease_holder, fencing_token, lease_acquired_at, lease_expires_at, heartbeat_at, created_at, ended_at FROM managed_sessions WHERE state = ? ORDER BY id`, state)
	if err != nil {
		return nil, normalizeSQLiteError(err)
	}
	defer func() { _ = rows.Close() }()
	var result []*ManagedSession
	for rows.Next() {
		var session ManagedSession
		var endedAt sql.NullString
		if err := rows.Scan(&session.ID, &session.AttemptID, &session.BundleID, &session.AdapterName, &session.NativeSessionID, &session.ProtocolVersion, &session.TransportExtra, &session.State, &session.EndpointGeneration, &session.LeaseHolder, &session.FencingToken, &session.LeaseAcquiredAt, &session.LeaseExpiresAt, &session.HeartbeatAt, &session.CreatedAt, &endedAt); err != nil {
			return nil, normalizeSQLiteError(err)
		}
		if endedAt.Valid {
			session.EndedAt = &endedAt.String
		}
		result = append(result, &session)
	}
	if err := rows.Err(); err != nil {
		return nil, normalizeSQLiteError(err)
	}
	return result, nil
}

func (r *fakeManagedSessionsRepo) Create(_ context.Context, session *ManagedSession) error {
	if err := normalizeManagedSession(session); err != nil {
		return err
	}
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if _, exists := r.s.managedSessions[session.ID]; exists {
		return fmt.Errorf("%w: UNIQUE constraint failed: managed_sessions.id", ErrUniqueViolation)
	}
	if _, ok := r.s.attempts[session.AttemptID]; !ok {
		return fmt.Errorf("%w: FOREIGN KEY constraint failed", ErrForeignKeyViolation)
	}
	if _, ok := r.s.bundles[session.BundleID]; !ok {
		return fmt.Errorf("%w: FOREIGN KEY constraint failed", ErrForeignKeyViolation)
	}
	r.s.managedSessions[session.ID] = cloneManagedSession(session)
	return nil
}

func (r *fakeManagedSessionsRepo) Get(_ context.Context, id string) (*ManagedSession, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	session, ok := r.s.managedSessions[id]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneManagedSession(session), nil
}

func (r *fakeManagedSessionsRepo) UpdateState(_ context.Context, id, state string, endedAt *string) error {
	if !isValidManagedSessionState(state) {
		return fmt.Errorf("%w: managed_sessions.state", ErrCheckViolation)
	}
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	session, ok := r.s.managedSessions[id]
	if !ok {
		return ErrNotFound
	}
	session.State = state
	if endedAt != nil {
		value := *endedAt
		session.EndedAt = &value
	} else if state == ManagedSessionCompleted || state == ManagedSessionFailed || state == ManagedSessionCancelled || state == ManagedSessionOrphaned {
		now := time.Now().UTC().Format(time.RFC3339)
		session.EndedAt = &now
	}
	return nil
}

func (r *fakeManagedSessionsRepo) SetLease(_ context.Context, id, holder string, fencingToken int64, acquiredAt, expiresAt string) error {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	session, ok := r.s.managedSessions[id]
	if !ok {
		return ErrNotFound
	}
	session.LeaseHolder, session.FencingToken = holder, fencingToken
	session.LeaseAcquiredAt, session.LeaseExpiresAt = acquiredAt, expiresAt
	return nil
}

func (r *fakeManagedSessionsRepo) SetIdentity(_ context.Context, id, nativeSessionID string, protocolVersion int, transportExtra string) error {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	session, ok := r.s.managedSessions[id]
	if !ok {
		return ErrNotFound
	}
	session.NativeSessionID = nativeSessionID
	session.ProtocolVersion = protocolVersion
	session.TransportExtra = transportExtra
	return nil
}

func (r *fakeManagedSessionsRepo) Heartbeat(_ context.Context, id, holder string, fencingToken int64, heartbeatAt string) error {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	session, ok := r.s.managedSessions[id]
	if !ok || session.LeaseHolder != holder || session.FencingToken != fencingToken {
		return ErrNotFound
	}
	session.HeartbeatAt = heartbeatAt
	return nil
}

func (r *fakeManagedSessionsRepo) ListByState(_ context.Context, state string) ([]*ManagedSession, error) {
	if !isValidManagedSessionState(state) {
		return nil, fmt.Errorf("%w: managed_sessions.state", ErrCheckViolation)
	}
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	var result []*ManagedSession
	for _, session := range r.s.managedSessions {
		if session.State == state {
			result = append(result, cloneManagedSession(session))
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result, nil
}
