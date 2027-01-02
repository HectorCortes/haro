// Package store keeps the state of executions in SQLite. No other package
// knows about the database.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // database driver

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/workflow"
)

const schemaVersion = 11

// upgrades holds, at position n, the change from version n to n+1.
var upgrades = [schemaVersion]string{
	1:  `ALTER TABLE attempts ADD COLUMN result TEXT NOT NULL DEFAULT '';`,
	2:  `ALTER TABLE attempts ADD COLUMN models_used TEXT NOT NULL DEFAULT '[]';`,
	3:  `ALTER TABLE attempts ADD COLUMN access TEXT NOT NULL DEFAULT '[]';` + approvals,
	4:  `ALTER TABLE attempts ADD COLUMN usage TEXT NOT NULL DEFAULT '';`,
	5:  `ALTER TABLE steps ADD COLUMN item TEXT NOT NULL DEFAULT '';`,
	6:  approvedCommands,
	7:  "", // no table changes; read_only is part of the workflow definition
	8:  "", // no table changes; comparisons are executions with their own definition
	9:  "", // no table changes; the --since baseline is stored in the workflow definition
	10: "", // no table changes; older builds cannot safely run a parallel group
}

const approvals = `
CREATE TABLE approvals (
	execution_id TEXT NOT NULL REFERENCES executions(id) ON DELETE CASCADE, path TEXT NOT NULL, access TEXT NOT NULL,
	link TEXT NOT NULL, step_id TEXT NOT NULL, at TEXT NOT NULL,
	PRIMARY KEY (execution_id, path, link)
);`

const approvedCommands = `
CREATE TABLE approved_commands (
	execution_id TEXT NOT NULL REFERENCES executions(id) ON DELETE CASCADE, command TEXT NOT NULL, parts TEXT NOT NULL,
	step_id TEXT NOT NULL, at TEXT NOT NULL,
	PRIMARY KEY (execution_id, command)
);`

const schema = approvals + approvedCommands + `
CREATE TABLE executions (
	id TEXT PRIMARY KEY, workflow TEXT NOT NULL, definition TEXT NOT NULL, task TEXT NOT NULL,
	branch TEXT NOT NULL, base_commit TEXT NOT NULL, head_commit TEXT NOT NULL,
	prepared INTEGER NOT NULL DEFAULT 0, cancelled INTEGER NOT NULL DEFAULT 0, created_at TEXT NOT NULL
);
CREATE TABLE steps (
	execution_id TEXT NOT NULL REFERENCES executions(id) ON DELETE CASCADE, id TEXT NOT NULL, position INTEGER NOT NULL,
	status TEXT NOT NULL CHECK (status IN ('pending','running','awaiting_close','completed','failed','skipped')),
	reason TEXT NOT NULL DEFAULT '', feedback TEXT NOT NULL DEFAULT '', commit_id TEXT NOT NULL DEFAULT '',
	attempt INTEGER NOT NULL DEFAULT 0, item TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (execution_id, id)
);
CREATE TABLE attempts (
	execution_id TEXT NOT NULL, step_id TEXT NOT NULL, number INTEGER NOT NULL,
	status TEXT NOT NULL CHECK (status IN ('running','succeeded','failed','cancelled','interrupted')),
	harness TEXT NOT NULL, model TEXT NOT NULL, effort TEXT NOT NULL, session_id TEXT NOT NULL DEFAULT '',
	reason TEXT NOT NULL DEFAULT '', message TEXT NOT NULL DEFAULT '', output TEXT NOT NULL DEFAULT '',
	feedback TEXT NOT NULL DEFAULT '', denials TEXT NOT NULL DEFAULT '[]', cost_usd REAL NOT NULL DEFAULT 0,
	started_at TEXT NOT NULL, ended_at TEXT NOT NULL DEFAULT '', result TEXT NOT NULL DEFAULT '',
	models_used TEXT NOT NULL DEFAULT '[]', access TEXT NOT NULL DEFAULT '[]', usage TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (execution_id, step_id, number),
	FOREIGN KEY (execution_id, step_id) REFERENCES steps(execution_id, id) ON DELETE CASCADE
);
CREATE TABLE artifacts (
	execution_id TEXT NOT NULL, step_id TEXT NOT NULL, attempt INTEGER NOT NULL,
	name TEXT NOT NULL, sha256 TEXT NOT NULL, size INTEGER NOT NULL,
	PRIMARY KEY (execution_id, step_id, attempt, name),
	FOREIGN KEY (execution_id, step_id) REFERENCES steps(execution_id, id) ON DELETE CASCADE
);
CREATE TABLE events (
	id INTEGER PRIMARY KEY AUTOINCREMENT, execution_id TEXT NOT NULL REFERENCES executions(id) ON DELETE CASCADE,
	step_id TEXT NOT NULL, type TEXT NOT NULL, detail TEXT NOT NULL, at TEXT NOT NULL
);`

// ErrNotFound means the record does not exist.
var ErrNotFound = errors.New("not found")

// Execution is one run of a workflow. Definition is the workflow as it was
// when the execution started.
type Execution struct {
	ID, Workflow, Definition, Task string
	Branch, BaseCommit, HeadCommit string
	Prepared, Cancelled            bool
	CreatedAt                      string
}

// Step is the state of one step.
type Step struct {
	ID, Status, Reason, Feedback, Commit string
	// Attempt is the number of the latest attempt, or 0.
	Attempt int
	// Item is nil unless the step was created for an item of a list.
	Item *workflow.Item
}

// Attempt is one run of a step.
type Attempt struct {
	Step    string `json:"step"`
	Number  int    `json:"number"`
	Status  string `json:"status"`
	Harness string `json:"harness,omitempty"`
	Account string `json:"account,omitempty"` // from the attempt_started event
	Model   string `json:"model,omitempty"`
	Effort  string `json:"effort,omitempty"`
	// ModelsUsed lists the models that answered, if the CLI says so. Model is
	// what was requested.
	ModelsUsed []string `json:"models_used,omitempty"`
	SessionID  string   `json:"session_id,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	Message    string   `json:"message,omitempty"`
	Output     string   `json:"output,omitempty"`
	Feedback   string   `json:"feedback,omitempty"`
	// Warning explains a worktree limitation or why consolidation needed a
	// new session. It is kept in the attempt events.
	Warning         string             `json:"warning,omitempty"`
	CLIVersion      string             `json:"cli_version,omitempty"` // kept in the event that ends the attempt
	QuotaUsedUp     *agent.QuotaUsedUp `json:"quota_used_up,omitempty"`
	GaveWay         bool               `json:"-"` // the next attempt belongs to this run
	AgentExited     bool               `json:"-"` // the CLI exited on its own without exhausting a quota
	AccountOffer    *AccountOffer      `json:"-"`
	AccountWarnings []AccountWarning   `json:"-"`
	Denials         []string           `json:"denied_permissions,omitempty"`
	// Access lists what the agent needs the user to approve.
	Access    []agent.Access `json:"access_requested,omitempty"`
	CostUSD   float64        `json:"cost_usd,omitempty"`
	StartedAt string         `json:"started_at"`
	EndedAt   string         `json:"ended_at,omitempty"`
	// Result is what the agent reported, or nil if it reported nothing valid.
	Result *Result `json:"result,omitempty"`
	// Usage is nil for commands, while the attempt runs, if its process died and
	// in attempts of earlier versions.
	Usage *Usage `json:"-"`
}

// AccountOffer is recorded with the quota failure that prompted it.
type AccountOffer struct {
	Harness string `json:"harness"`
	Account string `json:"account,omitempty"`
	Message string `json:"message"`
}

// AccountWarning keeps local sign-in paths and commands out of attempt events.
type AccountWarning struct {
	Harness string `json:"harness,omitempty"`
	Account string `json:"account,omitempty"`
	Status  string `json:"status"`
}

// Usage is what the CLI said that an attempt used. The cost of the whole
// attempt is in CostUSD, where 0 can also mean that it was not reported.
// EstimatedCostUSD is not in it: Haro calculates it at list price, or it is nil.
type Usage struct {
	CostReported bool `json:"cost_reported"`
	// Partial is true when the attempt may have used more than it was reported.
	Partial bool `json:"partial"`
	// CostPartial is true when only the cost may be larger.
	CostPartial      bool          `json:"cost_partial,omitempty"`
	EstimatedCostUSD *float64      `json:"estimated_cost_usd,omitempty"`
	Models           []agent.Usage `json:"models"` // null: the CLI did not say
}

// Outcomes an agent can report.
const (
	Pass        = "pass"
	Fail        = "fail"
	NeedsAccess = "needs_access"
)

// Result is the agent's own account of an attempt.
type Result struct {
	Outcome  string    `json:"outcome"`
	Summary  string    `json:"summary"`
	Findings []Finding `json:"findings"`
}

// Finding is a problem or note in a Result.
type Finding struct {
	File    string `json:"file,omitempty"`
	Line    int    `json:"line,omitempty"`
	Message string `json:"message"`
}

// Approval is access outside the worktree, or a command, that the user approved
// for an execution, because a step asked for it.
type Approval struct {
	agent.Access
	Step string `json:"step"`
	At   string `json:"-"`
}

// Artifact is a validated file produced by an attempt.
type Artifact struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Event is one entry of the audit log.
type Event struct {
	Step   string          `json:"step,omitempty"`
	Type   string          `json:"type"`
	Detail json.RawMessage `json:"detail"`
	At     string          `json:"at"`
}

// Store is an open database.
type Store struct{ db *sql.DB }

// Open opens the database at path, creating it if needed.
func Open(ctx context.Context, path string) (*Store, error) {
	return OpenGuarded(ctx, path, nil)
}

func openDB(path string, q url.Values) (*sql.DB, error) {
	dsn := url.URL{Scheme: "file", Opaque: (&url.URL{Path: filepath.ToSlash(path)}).EscapedPath(), RawQuery: q.Encode()}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// RunningStep looks up a recorded running step of an execution in older state.
// It is valid only during the migration guard.
type RunningStep func(execution string) string

// OpenGuarded checks guard before taking the writer lock and again inside the
// migration transaction before adapting old state.
func OpenGuarded(ctx context.Context, path string, guard func(RunningStep) error) (*Store, error) {
	q := url.Values{"_txlock": {"immediate"}, "_pragma": {"busy_timeout(10000)", "journal_mode(WAL)", "foreign_keys(1)"}}
	db, err := openDB(path, q)
	if err != nil {
		return nil, err
	}
	s := &Store{db}
	if err := s.migrate(ctx, path, guard); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open state: %w", err)
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() { _ = s.db.Close() }

func (s *Store) migrate(ctx context.Context, path string, guard func(RunningStep) error) error {
	var version int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version == schemaVersion {
		return nil
	}
	if version > schemaVersion {
		return incompatibleState(ctx, path, version)
	}
	if version > 0 {
		if err := checkMigrationGuard(ctx, s.db.QueryRowContext, guard); err != nil {
			return err
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version == schemaVersion {
		return nil
	}
	if version > schemaVersion {
		return incompatibleState(ctx, path, version)
	}
	if version < 0 {
		return fmt.Errorf("invalid state format %d", version)
	}

	change := schema
	hasState := version > 0
	if hasState {
		change = strings.Join(upgrades[version:], "\n")
	} else if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema)").Scan(&hasState); err != nil {
		return err
	}
	if hasState {
		if err := checkMigrationGuard(ctx, tx.QueryRowContext, guard); err != nil {
			return err
		}
		if err := copyState(ctx, path, version); err != nil {
			return &CopyError{Path: backupPath(path, version), Err: err}
		}
	}
	if _, err := tx.ExecContext(ctx, change+fmt.Sprintf("PRAGMA user_version = %d;", schemaVersion)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if hasState {
		pruneBackups(path, version)
	}
	return nil
}

func checkMigrationGuard(ctx context.Context, queryRow func(context.Context, string, ...any) *sql.Row, guard func(RunningStep) error) error {
	if guard == nil {
		return nil
	}
	return guard(func(execution string) string {
		var step string
		// Only columns present from format 1 onward are used here.
		_ = queryRow(ctx, "SELECT id FROM steps WHERE execution_id=? AND status='running' ORDER BY position LIMIT 1", execution).Scan(&step)
		return step
	})
}

// Tx is a transaction. After the first error every write is a no-op and
// Update returns that error, so callers cannot lose one.
type Tx struct {
	ctx context.Context
	tx  *sql.Tx
	err error
}

// Update runs fn in a transaction: all its writes apply, or none.
func (s *Store) Update(ctx context.Context, fn func(*Tx)) error {
	// State must be recorded even when the caller was interrupted.
	ctx = context.WithoutCancel(ctx)
	sqlTx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = sqlTx.Rollback() }()
	tx := &Tx{ctx: ctx, tx: sqlTx}
	fn(tx)
	if tx.err != nil {
		return tx.err
	}
	return sqlTx.Commit()
}

func (t *Tx) exec(query string, args ...any) {
	if t.err != nil {
		return
	}
	res, err := t.tx.ExecContext(t.ctx, query, args...)
	if err != nil {
		t.err = err
		return
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		t.err = fmt.Errorf("state write matched no record: %.40s", query)
	}
}

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// CreateExecution stores an execution and its steps.
func (t *Tx) CreateExecution(e Execution, steps []string) {
	t.exec(`INSERT INTO executions (id,workflow,definition,task,branch,base_commit,head_commit,created_at) VALUES (?,?,?,?,?,?,?,?)`,
		e.ID, e.Workflow, e.Definition, e.Task, e.Branch, e.BaseCommit, e.HeadCommit, now())
	for i, id := range steps {
		t.exec(`INSERT INTO steps (execution_id,id,position,status) VALUES (?,?,?,'pending')`, e.ID, id, i)
	}
}

// DeleteExecution removes an execution that never started.
func (t *Tx) DeleteExecution(id string) { t.exec(`DELETE FROM executions WHERE id=?`, id) }

// SaveExecution updates the fields of an execution that can change.
func (t *Tx) SaveExecution(e *Execution) {
	t.exec(`UPDATE executions SET head_commit=?, prepared=?, cancelled=? WHERE id=?`, e.HeadCommit, e.Prepared, e.Cancelled, e.ID)
}

// SaveStep updates a step.
func (t *Tx) SaveStep(execution string, s *Step) {
	t.exec(`UPDATE steps SET status=?, reason=?, feedback=?, commit_id=?, attempt=? WHERE execution_id=? AND id=?`,
		s.Status, s.Reason, s.Feedback, s.Commit, s.Attempt, execution, s.ID)
}

// PlaceSteps stores the order of all the steps of an execution, creating the
// ones that do not exist, with their state and item.
func (t *Tx) PlaceSteps(execution string, steps []Step) {
	for i, s := range steps {
		item := []byte{}
		if s.Item != nil {
			var err error
			if item, err = json.Marshal(s.Item); err != nil && t.err == nil {
				t.err = err
			}
		}
		t.exec(`INSERT INTO steps (execution_id,id,position,status,reason,item) VALUES (?,?,?,?,?,?)
			ON CONFLICT DO UPDATE SET position=excluded.position, status=excluded.status, reason=excluded.reason, item=excluded.item`,
			execution, s.ID, i, s.Status, s.Reason, string(item))
	}
}

// CreateAttempt stores a new attempt.
func (t *Tx) CreateAttempt(execution string, a *Attempt) {
	a.StartedAt = now()
	t.exec(`INSERT INTO attempts (execution_id,step_id,number,status,harness,model,effort,feedback,started_at) VALUES (?,?,?,?,?,?,?,?,?)`,
		execution, a.Step, a.Number, a.Status, a.Harness, a.Model, a.Effort, a.Feedback, a.StartedAt)
}

// FinishAttempt stores the outcome of an attempt.
func (t *Tx) FinishAttempt(execution string, a *Attempt) {
	if a.EndedAt == "" {
		a.EndedAt = now()
	}
	if a.Denials == nil {
		a.Denials = []string{}
	}
	denials, err := json.Marshal(a.Denials)
	if err != nil && t.err == nil {
		t.err = err
	}
	if a.ModelsUsed == nil {
		a.ModelsUsed = []string{}
	}
	models, err := json.Marshal(a.ModelsUsed)
	if err != nil && t.err == nil {
		t.err = err
	}
	if a.Access == nil {
		a.Access = []agent.Access{}
	}
	access, err := json.Marshal(a.Access)
	if err != nil && t.err == nil {
		t.err = err
	}
	result := []byte{}
	if a.Result != nil {
		if result, err = json.Marshal(a.Result); err != nil && t.err == nil {
			t.err = err
		}
	}
	usage := []byte{}
	if a.Usage != nil {
		if usage, err = json.Marshal(a.Usage); err != nil && t.err == nil {
			t.err = err
		}
	}
	t.exec(`UPDATE attempts SET status=?, session_id=?, reason=?, message=?, output=?, denials=?, cost_usd=?, ended_at=?, result=?, models_used=?, access=?, usage=? WHERE execution_id=? AND step_id=? AND number=?`,
		a.Status, a.SessionID, a.Reason, a.Message, a.Output, string(denials), a.CostUSD, a.EndedAt, string(result), string(models), string(access), string(usage), execution, a.Step, a.Number)
}

// Approve records access for an execution. The last decision about a path
// replaces the previous one.
func (t *Tx) Approve(execution, step string, a agent.Access) {
	if a.Command != "" {
		parts, err := json.Marshal(a.Parts)
		if err != nil && t.err == nil {
			t.err = err
		}
		t.exec(`INSERT OR REPLACE INTO approved_commands (execution_id,command,parts,step_id,at) VALUES (?,?,?,?,?)`, execution, a.Command, string(parts), step, now())
		return
	}
	t.exec(`INSERT INTO approvals (execution_id,path,access,link,step_id,at) VALUES (?,?,?,?,?,?) ON CONFLICT DO UPDATE SET access=excluded.access`,
		execution, a.Path, a.Mode, a.Link, step, now())
	t.exec(`UPDATE approvals SET access=? WHERE execution_id=? AND path=?`, a.Mode, execution, a.Path)
}

// SaveArtifact records a validated artifact.
func (t *Tx) SaveArtifact(execution, step string, attempt int, a Artifact) {
	t.exec(`INSERT OR REPLACE INTO artifacts (execution_id,step_id,attempt,name,sha256,size) VALUES (?,?,?,?,?,?)`,
		execution, step, attempt, a.Name, a.SHA256, a.Size)
}

// Event appends to the audit log.
func (t *Tx) Event(execution, step, kind string, detail map[string]any) {
	if detail == nil {
		detail = map[string]any{}
	}
	data, err := json.Marshal(detail)
	if err != nil && t.err == nil {
		t.err = err
	}
	t.exec(`INSERT INTO events (execution_id,step_id,type,detail,at) VALUES (?,?,?,?,?)`, execution, step, kind, string(data), now())
}

const executionColumns = `id,workflow,definition,task,branch,base_commit,head_commit,prepared,cancelled,created_at`

func scanExecution(scan func(...any) error) (Execution, error) {
	var e Execution
	err := scan(&e.ID, &e.Workflow, &e.Definition, &e.Task, &e.Branch, &e.BaseCommit, &e.HeadCommit, &e.Prepared, &e.Cancelled, &e.CreatedAt)
	return e, err
}

// Execution returns an execution by id.
func (s *Store) Execution(ctx context.Context, id string) (*Execution, error) {
	e, err := scanExecution(s.db.QueryRowContext(ctx, `SELECT `+executionColumns+` FROM executions WHERE id=?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &e, err
}

// query collects rows; it is generic so every list reads the same way.
func query[T any](ctx context.Context, s *Store, scan func(func(...any) error) (T, error), q string, args ...any) ([]T, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	list := []T{}
	for rows.Next() {
		item, err := scan(rows.Scan)
		if err != nil {
			return nil, err
		}
		list = append(list, item)
	}
	return list, rows.Err()
}

// Executions returns every execution, newest first.
func (s *Store) Executions(ctx context.Context) ([]Execution, error) {
	return query(ctx, s, scanExecution, `SELECT `+executionColumns+` FROM executions ORDER BY created_at DESC`)
}

// Steps returns the steps of an execution in definition order. The ones of each
// item come after their group.
func (s *Store) Steps(ctx context.Context, execution string) ([]Step, error) {
	return query(ctx, s, func(scan func(...any) error) (Step, error) {
		var st Step
		var item string
		err := scan(&st.ID, &st.Status, &st.Reason, &st.Feedback, &st.Commit, &st.Attempt, &item)
		if err == nil && item != "" {
			err = json.Unmarshal([]byte(item), &st.Item)
		}
		return st, err
	}, `SELECT id,status,reason,feedback,commit_id,attempt,item FROM steps WHERE execution_id=? ORDER BY position`, execution)
}

// Only additional accounts have an alias in the start event.
const accountStarts = `WITH account_starts AS MATERIALIZED (
	SELECT execution_id,step_id,json_extract(detail,'$.attempt') AS number,
		json_extract(detail,'$.account') AS account
	FROM events WHERE type='attempt_started' AND json_type(detail,'$.account')='text'`

const joinAccount = ` LEFT JOIN account_starts s ON
	s.execution_id=a.execution_id AND s.step_id=a.step_id AND s.number=a.number`

// Attempts returns the attempts of a step, oldest first.
func (s *Store) Attempts(ctx context.Context, execution, step string) ([]Attempt, error) {
	return query(ctx, s, func(scan func(...any) error) (Attempt, error) {
		var a Attempt
		var denials, result, models, access, usage string
		if err := scan(&a.Step, &a.Number, &a.Status, &a.Harness, &a.Model, &a.Effort, &a.SessionID, &a.Reason, &a.Message,
			&a.Output, &a.Feedback, &denials, &a.CostUSD, &a.StartedAt, &a.EndedAt, &result, &models, &access, &usage, &a.Account); err != nil {
			return a, err
		}
		if err := json.Unmarshal([]byte(models), &a.ModelsUsed); err != nil {
			return a, err
		}
		if err := json.Unmarshal([]byte(access), &a.Access); err != nil {
			return a, err
		}
		if result != "" {
			if err := json.Unmarshal([]byte(result), &a.Result); err != nil {
				return a, err
			}
		}
		if usage != "" {
			if err := json.Unmarshal([]byte(usage), &a.Usage); err != nil {
				return a, err
			}
		}
		return a, json.Unmarshal([]byte(denials), &a.Denials)
	}, accountStarts+` AND execution_id=? AND step_id=?)
		SELECT a.step_id,a.number,status,harness,model,effort,session_id,reason,message,output,feedback,denials,cost_usd,started_at,ended_at,result,models_used,access,usage,coalesce(s.account,'')
		FROM attempts a`+joinAccount+` WHERE a.execution_id=? AND a.step_id=? ORDER BY a.number`, execution, step, execution, step)
}

// QuotaAttempt locates the evidence and times of a recent attempt.
type QuotaAttempt struct {
	Execution string
	Step      string
	Number    int
	StartedAt string
	EndedAt   string
}

// QuotaAttempts returns the latest attempts of a harness, including running ones.
func (s *Store) QuotaAttempts(ctx context.Context, harness, account string) ([]QuotaAttempt, error) {
	return query(ctx, s, func(scan func(...any) error) (QuotaAttempt, error) {
		var a QuotaAttempt
		err := scan(&a.Execution, &a.Step, &a.Number, &a.StartedAt, &a.EndedAt)
		return a, err
	}, accountStarts+`)
		SELECT a.execution_id,a.step_id,a.number,started_at,ended_at FROM attempts a`+joinAccount+`
		WHERE harness=? AND coalesce(s.account,'')=? ORDER BY rtrim(started_at,'Z') DESC LIMIT 20`, harness, account)
}

// Approvals returns what the user approved for an execution, oldest first.
func (s *Store) Approvals(ctx context.Context, execution string) ([]Approval, error) {
	places, err := query(ctx, s, func(scan func(...any) error) (Approval, error) {
		var a Approval
		err := scan(&a.Path, &a.Mode, &a.Link, &a.Step, &a.At)
		return a, err
	}, `SELECT path,access,link,step_id,at FROM approvals WHERE execution_id=? ORDER BY at, path`, execution)
	if err != nil {
		return nil, err
	}
	commands, err := query(ctx, s, func(scan func(...any) error) (Approval, error) {
		a := Approval{Access: agent.Access{Mode: agent.Run}}
		var parts string
		if err := scan(&a.Command, &parts, &a.Step, &a.At); err != nil {
			return a, err
		}
		return a, json.Unmarshal([]byte(parts), &a.Parts)
	}, `SELECT command,parts,step_id,at FROM approved_commands WHERE execution_id=? ORDER BY at, command`, execution)
	return append(places, commands...), err
}

// Artifacts returns the artifacts validated for one attempt.
func (s *Store) Artifacts(ctx context.Context, execution, step string, attempt int) ([]Artifact, error) {
	return query(ctx, s, func(scan func(...any) error) (Artifact, error) {
		var a Artifact
		err := scan(&a.Name, &a.SHA256, &a.Size)
		return a, err
	}, `SELECT name,sha256,size FROM artifacts WHERE execution_id=? AND step_id=? AND attempt=? ORDER BY name`, execution, step, attempt)
}

// Events returns the audit log of an execution, oldest first.
func (s *Store) Events(ctx context.Context, execution string) ([]Event, error) {
	return s.events(ctx, `SELECT step_id,type,detail,at FROM events WHERE execution_id=? ORDER BY id`, execution)
}

// AttemptEvents reads only attempt events, optionally for a single step.
func (s *Store) AttemptEvents(ctx context.Context, execution, step string) ([]Event, error) {
	return s.events(ctx, `SELECT step_id,type,detail,at FROM events
		WHERE execution_id=? AND type GLOB 'attempt_*' AND (?='' OR step_id=?) ORDER BY id`, execution, step, step)
}

func (s *Store) events(ctx context.Context, sql string, args ...any) ([]Event, error) {
	return query(ctx, s, func(scan func(...any) error) (Event, error) {
		var e Event
		var detail string
		err := scan(&e.Step, &e.Type, &detail, &e.At)
		e.Detail = json.RawMessage(detail)
		return e, err
	}, sql, args...)
}

// AttemptTimeline reads the times and outcomes of attempts without loading
// outputs, results, or usage records.
func (s *Store) AttemptTimeline(ctx context.Context, execution string) ([]Attempt, error) {
	return query(ctx, s, func(scan func(...any) error) (Attempt, error) {
		var a Attempt
		err := scan(&a.Step, &a.Number, &a.Harness, &a.Model, &a.Status, &a.Reason, &a.StartedAt, &a.EndedAt, &a.Message)
		return a, err
	}, `SELECT step_id,number,harness,model,status,reason,started_at,ended_at,message
		FROM attempts WHERE execution_id=? ORDER BY step_id,number`, execution)
}
