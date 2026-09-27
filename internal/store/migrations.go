package store

import (
	"context"
	"database/sql"
	"strings"
)

// migrationStatements returns the canonical DDL statements (IF NOT EXISTS).
// It is split for test seam injection.
func migrationStatements() []string {
	return []string{
		`CREATE TABLE IF NOT EXISTS projects (
			id TEXT PRIMARY KEY,
			root_path TEXT NOT NULL,
			created_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS executions (
			id TEXT PRIMARY KEY,
			project_id TEXT NOT NULL REFERENCES projects(id),
			workflow_source TEXT NOT NULL,
			status TEXT NOT NULL CHECK (status IN ('pending','running','completed','failed')),
			workspace_mode TEXT NOT NULL CHECK (workspace_mode IN ('isolated','shared')),
			workspace_root TEXT NOT NULL,
			started_at TEXT NOT NULL,
			ended_at TEXT
		);`,
		`CREATE INDEX IF NOT EXISTS idx_executions_project ON executions(project_id, status);`,
		`CREATE TABLE IF NOT EXISTS execution_steps (
			execution_id TEXT NOT NULL REFERENCES executions(id),
			step_id TEXT NOT NULL,
			type TEXT NOT NULL CHECK (type IN ('command','agent','workflow')),
			status TEXT NOT NULL CHECK (status IN ('pending','running','completed','failed','skipped')),
			depends_on TEXT NOT NULL DEFAULT '[]',
			requires TEXT NOT NULL DEFAULT '[]',
			produces TEXT NOT NULL DEFAULT '[]',
			workspace_mode TEXT NOT NULL CHECK (workspace_mode IN ('isolated','shared')),
			current_generation INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (execution_id, step_id)
		);`,
		`CREATE TABLE IF NOT EXISTS generations (
			id TEXT PRIMARY KEY,
			execution_id TEXT NOT NULL,
			step_id TEXT NOT NULL,
			number INTEGER NOT NULL,
			created_at TEXT NOT NULL,
			invalidated_at TEXT,
			invalidated_by_step TEXT,
			FOREIGN KEY (execution_id, step_id) REFERENCES execution_steps(execution_id, step_id),
			UNIQUE (execution_id, step_id, number)
		);`,
		`CREATE TABLE IF NOT EXISTS attempts (
			id TEXT PRIMARY KEY,
			execution_id TEXT NOT NULL,
			step_id TEXT NOT NULL,
			generation_id TEXT NOT NULL REFERENCES generations(id),
			status TEXT NOT NULL CHECK (status IN ('running','completed','failed','cancelled')),
			started_at TEXT NOT NULL,
			ended_at TEXT,
			termination_reason TEXT,
			result_digest TEXT,
			FOREIGN KEY (execution_id, step_id) REFERENCES execution_steps(execution_id, step_id)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_attempts_step ON attempts(execution_id, step_id, status);`,
		`CREATE TABLE IF NOT EXISTS attempt_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			attempt_id TEXT NOT NULL REFERENCES attempts(id),
			cursor INTEGER NOT NULL,
			event_type TEXT NOT NULL,
			payload_ref TEXT,
			payload TEXT,
			occurred_at TEXT NOT NULL,
			UNIQUE (attempt_id, cursor)
		);`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_attempt_events_cursor ON attempt_events(attempt_id, cursor);`,
		`CREATE TABLE IF NOT EXISTS step_transition_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			execution_id TEXT NOT NULL,
			step_id TEXT NOT NULL,
			cursor INTEGER NOT NULL,
			from_status TEXT,
			to_status TEXT NOT NULL,
			occurred_at TEXT NOT NULL,
			UNIQUE (execution_id, step_id, cursor)
		);`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_step_events_cursor ON step_transition_events(execution_id, step_id, cursor);`,
		`CREATE TABLE IF NOT EXISTS attempt_transport (
			attempt_id TEXT PRIMARY KEY REFERENCES attempts(id),
			adapter_name TEXT NOT NULL,
			native_session_id TEXT,
			protocol_version INTEGER,
			extra TEXT NOT NULL DEFAULT '{}'
		);`,
		`CREATE TABLE IF NOT EXISTS path_claims (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			project_id TEXT NOT NULL REFERENCES projects(id),
			logical_path TEXT NOT NULL,
			mode TEXT NOT NULL,
			owner_execution_id TEXT NOT NULL,
			owner_step_id TEXT NOT NULL,
			acquired_at TEXT NOT NULL,
			released_at TEXT
		);`,
		`CREATE INDEX IF NOT EXISTS idx_path_claims_active ON path_claims(project_id, logical_path) WHERE released_at IS NULL;`,
		`CREATE TABLE IF NOT EXISTS leases (execution_id TEXT NOT NULL, step_id TEXT NOT NULL, holder TEXT NOT NULL, fencing_token INTEGER NOT NULL, acquired_at TEXT NOT NULL, expires_at TEXT NOT NULL, PRIMARY KEY (execution_id, step_id));`,
		`CREATE TABLE IF NOT EXISTS interactions (id TEXT PRIMARY KEY, attempt_id TEXT NOT NULL REFERENCES attempts(id), type TEXT NOT NULL CHECK (type IN ('permission','question')), status TEXT NOT NULL CHECK (status IN ('pending','resolving','resolved','resolution_failed')), decision TEXT, idempotency_key TEXT NOT NULL, available_decisions TEXT NOT NULL DEFAULT '[]', resolution_error TEXT, resolved_at TEXT, UNIQUE (attempt_id, idempotency_key));`,
		`CREATE TABLE IF NOT EXISTS attempt_output (attempt_id TEXT PRIMARY KEY REFERENCES attempts(id), content TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL, truncated INTEGER NOT NULL DEFAULT 0 CHECK (truncated IN (0, 1)));`,
		`CREATE TABLE IF NOT EXISTS bundles (
			id TEXT PRIMARY KEY,
			manifest_sha256 TEXT NOT NULL,
			created_at TEXT NOT NULL,
			total_bytes INTEGER NOT NULL CHECK (total_bytes >= 0),
			admitted_at TEXT,
			receipt_json TEXT
		);`,
		`CREATE TABLE IF NOT EXISTS bundle_entries (
			bundle_id TEXT NOT NULL REFERENCES bundles(id),
			ordinal INTEGER NOT NULL CHECK (ordinal >= 0),
			category TEXT NOT NULL,
			logical_path TEXT NOT NULL,
			source_path INTEGER NOT NULL DEFAULT 0 CHECK (source_path IN (0, 1)),
			sha256 TEXT NOT NULL,
			size_bytes INTEGER NOT NULL CHECK (size_bytes >= 0),
			bytes BLOB NOT NULL,
			PRIMARY KEY (bundle_id, ordinal)
		);`,
		`CREATE TABLE IF NOT EXISTS managed_sessions (
			id TEXT PRIMARY KEY,
			attempt_id TEXT NOT NULL REFERENCES attempts(id),
			bundle_id TEXT NOT NULL REFERENCES bundles(id),
			adapter_name TEXT NOT NULL,
			native_session_id TEXT NOT NULL,
			protocol_version INTEGER NOT NULL,
			transport_extra TEXT NOT NULL DEFAULT '{}',
			state TEXT NOT NULL CHECK (state IN ('starting','ready','running','awaiting_interaction','cancelling','completed','failed','cancelled','orphaned')),
			endpoint_generation INTEGER NOT NULL,
			lease_holder TEXT NOT NULL,
			fencing_token INTEGER NOT NULL,
			lease_acquired_at TEXT NOT NULL,
			lease_expires_at TEXT NOT NULL,
			heartbeat_at TEXT NOT NULL,
			created_at TEXT NOT NULL,
			ended_at TEXT
		);`,
		`CREATE INDEX IF NOT EXISTS idx_managed_sessions_state ON managed_sessions(state);`,
	}
}

// migrateWithStatements executes statements transactionally. It is the test seam for injected failures.
func migrateWithStatements(ctx context.Context, db *sql.DB, statements []string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	// Ensure rollback on error
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	for _, stmt := range statements {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	committed = true
	return nil
}

// migrate creates the DDL idempotently with CHECKs, FK, WAL.
// It is called once per connection after PRAGMA foreign_keys=ON and journal_mode=WAL.
func migrate(ctx context.Context, db *sql.DB) error {
	if err := migrateWithStatements(ctx, db, migrationStatements()); err != nil {
		return err
	}
	// First ALTER migration: dag_hash on executions (nullable, idempotent)
	if err := ensureDagHashColumn(ctx, db); err != nil {
		return err
	}
	if err := ensureBaseCommitColumn(ctx, db); err != nil {
		return err
	}
	// Inline attempt evidence migration: payload on attempt_events (nullable, idempotent)
	if err := ensurePayloadColumn(ctx, db); err != nil {
		return err
	}
	if err := ensurePendingFeedbackColumn(ctx, db); err != nil {
		return err
	}
	if err := ensureInteractionSchema(ctx, db); err != nil {
		return err
	}
	return nil
}

// ensureInteractionSchema upgrades the pre-U5 interaction table without
// discarding pending decisions. SQLite cannot alter a CHECK constraint, so an
// old table is rebuilt once and receives the new lifecycle columns.
func ensureInteractionSchema(ctx context.Context, db *sql.DB) error {
	var definition string
	if err := db.QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type='table' AND name='interactions'").Scan(&definition); err != nil {
		return err
	}
	if !strings.Contains(definition, "resolution_failed") {
		if _, err := db.ExecContext(ctx, "PRAGMA foreign_keys=OFF"); err != nil {
			return err
		}
		_, err := db.ExecContext(ctx, `ALTER TABLE interactions RENAME TO interactions_legacy_u5`)
		if err == nil {
			_, err = db.ExecContext(ctx, `CREATE TABLE interactions (id TEXT PRIMARY KEY, attempt_id TEXT NOT NULL REFERENCES attempts(id), type TEXT NOT NULL CHECK (type IN ('permission','question')), status TEXT NOT NULL CHECK (status IN ('pending','resolving','resolved','resolution_failed')), decision TEXT, idempotency_key TEXT NOT NULL, available_decisions TEXT NOT NULL DEFAULT '[]', resolution_error TEXT, resolved_at TEXT, UNIQUE (attempt_id, idempotency_key))`)
		}
		if err == nil {
			_, err = db.ExecContext(ctx, `INSERT INTO interactions(id, attempt_id, type, status, decision, idempotency_key, available_decisions, resolution_error, resolved_at)
				SELECT id, attempt_id, type, status, decision, idempotency_key, '[]', NULL, resolved_at FROM interactions_legacy_u5`)
		}
		if err == nil {
			_, err = db.ExecContext(ctx, "DROP TABLE interactions_legacy_u5")
		}
		_, _ = db.ExecContext(ctx, "PRAGMA foreign_keys=ON")
		if err != nil {
			return err
		}
	}
	return ensureInteractionColumns(ctx, db)
}

func ensureInteractionColumns(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "PRAGMA table_info(interactions)")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	hasDecisions, hasError := false, false
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return err
		}
		switch name {
		case "available_decisions":
			hasDecisions = true
		case "resolution_error":
			hasError = true
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !hasDecisions {
		if _, err := db.ExecContext(ctx, "ALTER TABLE interactions ADD COLUMN available_decisions TEXT NOT NULL DEFAULT '[]'"); err != nil && !isDuplicateColumnError(err) {
			return err
		}
	}
	if !hasError {
		if _, err := db.ExecContext(ctx, "ALTER TABLE interactions ADD COLUMN resolution_error TEXT"); err != nil && !isDuplicateColumnError(err) {
			return err
		}
	}
	return nil
}

func ensureDagHashColumn(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "PRAGMA table_info(executions)")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	has := false
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return err
		}
		if name == "dag_hash" {
			has = true
			break
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !has {
		if _, err := db.ExecContext(ctx, "ALTER TABLE executions ADD COLUMN dag_hash TEXT"); err != nil {
			// If column already exists (race), ignore duplicate error
			if !isDuplicateColumnError(err) {
				return err
			}
		}
	}
	return nil
}

func ensureBaseCommitColumn(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "PRAGMA table_info(executions)")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	has := false
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return err
		}
		if name == "base_commit" {
			has = true
			break
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !has {
		if _, err := db.ExecContext(ctx, "ALTER TABLE executions ADD COLUMN base_commit TEXT"); err != nil {
			if !isDuplicateColumnError(err) {
				return err
			}
		}
	}
	return nil
}

func isDuplicateColumnError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "duplicate column") || strings.Contains(msg, "already exists")
}

// ensurePayloadColumn additively adds attempt_events.payload (nullable,
// sanitized bounded evidence delta) mirroring ensureDagHashColumn.
func ensurePayloadColumn(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "PRAGMA table_info(attempt_events)")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	has := false
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return err
		}
		if name == "payload" {
			has = true
			break
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !has {
		if _, err := db.ExecContext(ctx, "ALTER TABLE attempt_events ADD COLUMN payload TEXT"); err != nil {
			// If column already exists (race), ignore duplicate error
			if !isDuplicateColumnError(err) {
				return err
			}
		}
	}
	return nil
}

func ensurePendingFeedbackColumn(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "PRAGMA table_info(execution_steps)")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	has := false
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return err
		}
		if name == "pending_feedback" {
			has = true
			break
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !has {
		if _, err := db.ExecContext(ctx, "ALTER TABLE execution_steps ADD COLUMN pending_feedback TEXT"); err != nil && !isDuplicateColumnError(err) {
			return err
		}
	}
	return nil
}
