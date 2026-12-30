package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/i5heu/MentisEterna/internal/mcp"
	internaltags "github.com/i5heu/MentisEterna/internal/tags"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// mcpServerVersion is the protocol-reported server version.
const mcpServerVersion = "1.0.0"

// mcpMaxListLimit caps the list_todos limit parameter.
const mcpMaxListLimit = 200

var mcpDueDatePattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// newMCPRegistry wires the MCP protocol server with the tool implementations.
func newMCPRegistry(s *Server) *mcp.Server {
	reg := mcp.NewServer("MentisEterna", mcpServerVersion)
	reg.AddTool(mcp.ToolDefinition{
		Tool: mcp.Tool{
			Name:        "list_todos",
			Description: "List task notes from the personal notes app (MentisEterna). Returns open (not done) tasks by default, ordered open-first, then by due date and priority. Notes marked highly private are never listed.",
			InputSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"status": {"type": "string", "enum": ["open", "todo", "in_progress", "done", "all"], "description": "Which tasks to return. Default: open (status is todo or in_progress)."},
					"limit": {"type": "integer", "minimum": 1, "maximum": 200, "description": "Maximum tasks to return. Default: 50."}
				},
				"additionalProperties": false
			}`),
		},
		Handler: s.mcpListTodos,
	})
	reg.AddTool(mcp.ToolDefinition{
		Tool: mcp.Tool{
			Name:        "get_todo",
			Description: "Get one task note in full: status, priority, due date, description, note body, and its checklist of subtasks. Notes marked highly private are not readable via MCP.",
			InputSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"note_id": {"type": "integer", "description": "ID of the task note."}
				},
				"required": ["note_id"],
				"additionalProperties": false
			}`),
		},
		Handler: s.mcpGetTodo,
	})
	reg.AddTool(mcp.ToolDefinition{
		Tool: mcp.Tool{
			Name:        "add_todo",
			Description: "Create a new task (todo) in the personal notes app, with optional due date, priority, difficulty, tags, and a subtask checklist.",
			InputSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"title": {"type": "string", "description": "Short task title."},
					"description": {"type": "string", "description": "Detailed task description (shown in the task UI)."},
					"body": {"type": "string", "description": "Optional markdown note body for the task."},
					"due_date": {"type": "string", "description": "Due date in YYYY-MM-DD format, or empty."},
					"priority": {"type": "integer", "minimum": 0, "maximum": 10, "description": "0 = low, 10 = critical. Default 0."},
					"difficulty": {"type": "integer", "minimum": 0, "maximum": 10, "description": "0 = trivial, 10 = extremely hard. Default 0."},
					"tags": {"type": "array", "items": {"type": "string"}, "description": "Note tags."},
					"subtasks": {"type": "array", "items": {"type": "object", "properties": {"label": {"type": "string"}, "description": {"type": "string"}}, "required": ["label"], "additionalProperties": false}, "description": "Checklist items."}
				},
				"required": ["title"],
				"additionalProperties": false
			}`),
		},
		Handler: s.mcpAddTodo,
	})
	reg.AddTool(mcp.ToolDefinition{
		Tool: mcp.Tool{
			Name:        "set_todo_status",
			Description: "Change a task's status: mark it done, redo it (todo), or set it in progress.",
			InputSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"note_id": {"type": "integer", "description": "ID of the task note."},
					"status": {"type": "string", "enum": ["todo", "in_progress", "done"]}
				},
				"required": ["note_id", "status"],
				"additionalProperties": false
			}`),
		},
		Handler: s.mcpSetTodoStatus,
	})
	reg.AddTool(mcp.ToolDefinition{
		Tool: mcp.Tool{
			Name:        "toggle_subtask",
			Description: "Check or uncheck a subtask (checklist item) of a task. Subtask IDs come from get_todo.",
			InputSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"subtask_id": {"type": "integer", "description": "ID of the subtask."},
					"checked": {"type": "boolean", "description": "true = checked/done, false = unchecked."}
				},
				"required": ["subtask_id", "checked"],
				"additionalProperties": false
			}`),
		},
		Handler: s.mcpToggleSubtask,
	})
	return reg
}

// handleMCP serves the /mcp endpoint (MCP streamable-http transport, JSON only).
func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	if s.configOrDefault().MCP.Disabled {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if r.Method != http.MethodPost {
		// The server offers no server-initiated streams and no sessions:
		// GET/DELETE for the streamable-http transport are answered with 405.
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Brute-force guard: UNAUTHENTICATED failures are throttled per client IP
	// with exponential backoff (429 + Retry-After once blocked).
	// Authentication runs FIRST so a valid credential is never locked out by
	// an attacker poisoning the shared IP bucket (prior ordering throttled
	// before auth, letting 11 wrong tokens block the correct one).
	if !s.mcpAuthorized(r) {
		ipKey := throttleKeyIP(s.clientIP(r))
		if wait, allowed := s.mcpThrottle.allow(ipKey); !allowed {
			w.Header().Set("Retry-After", formatRetryAfter(wait))
			http.Error(w, "too many failed attempts", http.StatusTooManyRequests)
			return
		}
		s.mcpThrottle.recordFailure(ipKey)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// M-4 residual: bound the AUTHORIZED request rate too (per credential /
	// client IP), so a valid credential cannot spam tool fan-out — add_todo
	// enqueues jobs — without limit. Unauthenticated failures never reach
	// this bucket (they are answered above).
	if s.mcpAuthLimit != nil && !s.mcpAuthLimit.allow(s.mcpAuthKey(r)) {
		w.Header().Set("Retry-After", "1")
		http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.maxJSONBodyBytes()))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	resp, respond := s.mcpServer.Handle(r.Context(), body)
	if !respond {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// mcpAuthorized authenticates an MCP request. It accepts the static MCP_TOKEN
// (constant-time compare, same length-hiding digest pattern as the ingest
// token) or a regular session token via Authorization: Bearer / cookie.
func (s *Server) mcpAuthorized(r *http.Request) bool {
	if s.mcpToken != "" {
		provided := extractBearerToken(r)
		if provided != "" && mcpTokenEqual(provided, s.mcpToken) {
			return true
		}
	}
	_, _, err := s.sessionUsername(r)
	return err == nil
}

// mcpTokenEqual compares a provided MCP token against the configured one in
// constant time WITHOUT leaking the secret's length: both sides are hashed to
// fixed-size digests first, because subtle.ConstantTimeCompare returns
// immediately on a length mismatch (same pattern as ingestTokenEqual).
func mcpTokenEqual(provided, configured string) bool {
	if configured == "" {
		return false
	}
	providedSum := sha256.Sum256([]byte(provided))
	configuredSum := sha256.Sum256([]byte(configured))
	return subtle.ConstantTimeCompare(providedSum[:], configuredSum[:]) == 1
}

// mcpAuthKey derives the post-auth rate-limit bucket key: the SHA-256 digest
// of the bearer credential when one is presented (raw tokens are never used
// as map keys), otherwise the client IP. Cookie-authenticated requests fall
// back to the IP bucket.
func (s *Server) mcpAuthKey(r *http.Request) string {
	if tok := extractBearerToken(r); tok != "" {
		sum := sha256.Sum256([]byte(tok))
		return "tok:" + hex.EncodeToString(sum[:])
	}
	return "ip:" + s.clientIP(r)
}

// --- Task tool implementations ---

// mcpTodo is the wire representation of a task note in MCP tool results.
type mcpTodo struct {
	NoteID         int64        `json:"note_id"`
	Title          string       `json:"title"`
	Status         string       `json:"status"`
	Priority       int          `json:"priority"`
	Difficulty     int          `json:"difficulty"`
	Fun            int          `json:"fun"`
	Description    string       `json:"description"`
	Body           string       `json:"body,omitempty"`
	DueDate        string       `json:"due_date"`
	TimeEstimation string       `json:"time_estimation"`
	TimeUsed       string       `json:"time_used"`
	Recurring      string       `json:"recurring"`
	CompletedAt    string       `json:"completed_at"`
	SubtasksDone   int          `json:"subtasks_done"`
	SubtasksTotal  int          `json:"subtasks_total"`
	Subtasks       []mcpSubtask `json:"subtasks,omitempty"`
	CreatedAt      string       `json:"created_at"`
	UpdatedAt      string       `json:"updated_at"`
	ParentID       int64        `json:"parent_id"`
	Tags           []string     `json:"tags,omitempty"`
}

type mcpSubtask struct {
	ID          int64  `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description"`
	Checked     bool   `json:"checked"`
}

// mcpTodoSelectSQL loads task notes for the MCP tools. It never returns
// high_private notes: the external agents behind the MCP endpoint must not
// read them, so the filter is baked into the shared query as defense in
// depth — tools that resolve a note another way (mcpTaskAction) still check
// the flag explicitly and refuse with the same uniform not-found error
// (L-7: no existence/type/privacy oracle).
const mcpTodoSelectSQL = `
	SELECT n.id, n.title, COALESCE(n.parent_id, 0), n.created_at,
	       COALESCE(u.body, ''),
	       COALESCE(u.created_at, n.created_at),
	       COALESCE(tc.status, 'todo'),
	       COALESCE(tc.priority, 0),
	       COALESCE(tc.difficulty, 0),
	       COALESCE(tc.fun, 0),
	       COALESCE(tc.description, ''),
	       COALESCE(tc.due_date, ''),
	       COALESCE(tc.time_estimation, ''),
	       COALESCE(tc.time_used, ''),
	       COALESCE(tc.recurring, 'none'),
	       COALESCE(tc.completed_at, ''),
	       COALESCE(sc.done, 0),
	       COALESCE(sc.total, 0)
	FROM notes n
	LEFT JOIN updates u ON u.id = (
		SELECT id FROM updates WHERE note_id = n.id ORDER BY id DESC LIMIT 1
	)
	LEFT JOIN ct_task_config tc ON tc.note_id = n.id
	LEFT JOIN (
		SELECT note_id, COUNT(*) AS total, COALESCE(SUM(checked), 0) AS done
		FROM ct_task_subtasks GROUP BY note_id
	) sc ON sc.note_id = n.id
	WHERE n.type = 'task'
	  AND COALESCE(n.high_private, 0) = 0`

const mcpTodoOrderSQL = `
	ORDER BY CASE WHEN COALESCE(tc.status, 'todo') = 'done' THEN 1 ELSE 0 END,
	         CASE WHEN COALESCE(tc.due_date, '') = '' THEN 1 ELSE 0 END,
	         tc.due_date ASC,
	         COALESCE(tc.priority, 0) DESC,
	         n.created_at DESC`

func scanMCPTodo(row interface{ Scan(...any) error }) (mcpTodo, error) {
	var t mcpTodo
	err := row.Scan(&t.NoteID, &t.Title, &t.ParentID, &t.CreatedAt,
		&t.Body, &t.UpdatedAt,
		&t.Status, &t.Priority, &t.Difficulty, &t.Fun,
		&t.Description, &t.DueDate, &t.TimeEstimation, &t.TimeUsed,
		&t.Recurring, &t.CompletedAt,
		&t.SubtasksDone, &t.SubtasksTotal)
	if err != nil {
		return mcpTodo{}, err
	}
	return t, nil
}

// M-4: MCP response field caps. Task fields are user- and LLM-controlled and
// uncapped in the DB; without caps a single list_todos response can reach
// hundreds of megabytes (limit 200 x 1 MB fields). The caps are generous —
// far above any real task field — and applied on every read path.
const (
	mcpMaxTitleRunes        = 500
	mcpMaxDescriptionRunes  = 2000
	mcpMaxBodyRunes         = 20000
	mcpMaxSmallFieldRunes   = 100
	mcpMaxSubtaskLabelRunes = 500
	mcpMaxSubtaskDescRunes  = 2000
	mcpMaxInputTags         = 50
	mcpMaxInputSubtasks     = 100
)

// capMCPTodo bounds every free-text field of an MCP task response.
func capMCPTodo(t *mcpTodo) {
	t.Title = truncateRunes(t.Title, mcpMaxTitleRunes)
	t.Description = truncateRunes(t.Description, mcpMaxDescriptionRunes)
	t.Body = truncateRunes(t.Body, mcpMaxBodyRunes)
	t.DueDate = truncateRunes(t.DueDate, mcpMaxSmallFieldRunes)
	t.TimeEstimation = truncateRunes(t.TimeEstimation, mcpMaxSmallFieldRunes)
	t.TimeUsed = truncateRunes(t.TimeUsed, mcpMaxSmallFieldRunes)
	t.Recurring = truncateRunes(t.Recurring, mcpMaxSmallFieldRunes)
	t.CompletedAt = truncateRunes(t.CompletedAt, mcpMaxSmallFieldRunes)
	for i := range t.Tags {
		t.Tags[i] = truncateRunes(t.Tags[i], internaltags.MaxNameRunes)
	}
	for i := range t.Subtasks {
		t.Subtasks[i].Label = truncateRunes(t.Subtasks[i].Label, mcpMaxSubtaskLabelRunes)
		t.Subtasks[i].Description = truncateRunes(t.Subtasks[i].Description, mcpMaxSubtaskDescRunes)
	}
}

// mcpParseArgs decodes tool arguments into dst, mapping bad JSON to an
// InvalidParams error (JSON-RPC -32602).
func mcpParseArgs(args json.RawMessage, dst any) error {
	if err := json.Unmarshal(args, dst); err != nil {
		return mcp.InvalidParamsf("invalid arguments: %v", err)
	}
	return nil
}

func (s *Server) mcpListTodos(ctx context.Context, args json.RawMessage) (any, error) {
	var p struct {
		Status string `json:"status"`
		Limit  int    `json:"limit"`
	}
	if err := mcpParseArgs(args, &p); err != nil {
		return nil, err
	}
	if p.Status == "" {
		p.Status = "open"
	}

	query := mcpTodoSelectSQL
	var queryArgs []any
	switch p.Status {
	case "", "open":
		query += ` AND COALESCE(tc.status, 'todo') IN ('todo', 'in_progress')`
	case "todo", "in_progress", "done":
		query += ` AND COALESCE(tc.status, 'todo') = ?`
		queryArgs = append(queryArgs, p.Status)
	case "all":
	default:
		return nil, mcp.InvalidParamsf("invalid status %q (valid: open, todo, in_progress, done, all)", p.Status)
	}

	limit := 50
	if p.Limit > 0 {
		limit = p.Limit
	}
	if limit > mcpMaxListLimit {
		return nil, mcp.InvalidParamsf("limit must be at most %d", mcpMaxListLimit)
	}
	query += mcpTodoOrderSQL + ` LIMIT ?`
	queryArgs = append(queryArgs, limit)

	rows, err := s.db.Query(query, queryArgs...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	todos := []mcpTodo{}
	for rows.Next() {
		t, err := scanMCPTodo(rows)
		if err != nil {
			return nil, err
		}
		// The note body is omitted from list results; use get_todo for it.
		t.Body = ""
		capMCPTodo(&t)
		todos = append(todos, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return map[string]any{
		"todos": todos,
		"count": len(todos),
		"note":  fmt.Sprintf("%d matching task(s). Use get_todo for the subtask checklist of a task.", len(todos)),
	}, nil
}

func (s *Server) mcpGetTodo(ctx context.Context, args json.RawMessage) (any, error) {
	var p struct {
		NoteID int64 `json:"note_id"`
	}
	if err := mcpParseArgs(args, &p); err != nil {
		return nil, err
	}
	if p.NoteID <= 0 {
		return nil, mcp.InvalidParamsf("note_id is required")
	}

	// Privacy (L-7): high_private notes are never exposed over MCP, and the
	// refusal is deliberately indistinguishable from a missing note — a
	// distinct "marked highly private" error would let any MCP credential
	// holder map which note IDs exist and carry the privacy flag. The
	// filtered select below excludes private notes as well (defense in
	// depth); both paths answer the same not-found error.
	if private, err := s.mcpNotePrivate(p.NoteID); err != nil {
		return nil, err
	} else if private {
		return nil, mcp.InvalidParamsf("task note %d not found", p.NoteID)
	}

	t, err := s.mcpLoadTodo(p.NoteID)
	if err != nil {
		return nil, err
	}
	if err := s.mcpAttachSubtasks(&t); err != nil {
		return nil, err
	}
	capMCPTodo(&t)
	return t, nil
}

// mcpNotePrivate reports whether the note is marked high_private. Notes that
// do not exist count as not private: the caller's subsequent load produces
// the not-found error.
func (s *Server) mcpNotePrivate(noteID int64) (bool, error) {
	var flag int
	err := s.db.QueryRow(`SELECT COALESCE(high_private, 0) FROM notes WHERE id = ?`, noteID).Scan(&flag)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return flag != 0, nil
}

func (s *Server) mcpLoadTodo(noteID int64) (mcpTodo, error) {
	t, err := scanMCPTodo(s.db.QueryRow(mcpTodoSelectSQL+` AND n.id = ?`, noteID))
	if errors.Is(err, sql.ErrNoRows) {
		return mcpTodo{}, mcp.InvalidParamsf("task note %d not found", noteID)
	}
	if err != nil {
		return mcpTodo{}, err
	}
	tags, err := loadTags(s.db.DB, t.NoteID)
	if err != nil {
		return mcpTodo{}, err
	}
	if tags != nil {
		t.Tags = tags
	}
	return t, nil
}

func (s *Server) mcpAttachSubtasks(t *mcpTodo) error {
	rows, err := s.db.Query(`SELECT id, label, description, checked FROM ct_task_subtasks WHERE note_id = ? ORDER BY id`, t.NoteID)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	t.Subtasks = []mcpSubtask{}
	checked := 0
	for rows.Next() {
		var st mcpSubtask
		var flag int
		if err := rows.Scan(&st.ID, &st.Label, &st.Description, &flag); err != nil {
			return err
		}
		st.Checked = flag != 0
		if st.Checked {
			checked++
		}
		t.Subtasks = append(t.Subtasks, st)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	t.SubtasksDone = checked
	t.SubtasksTotal = len(t.Subtasks)
	return nil
}

func (s *Server) mcpAddTodo(ctx context.Context, args json.RawMessage) (any, error) {
	var p struct {
		Title       string `json:"title"`
		Description string `json:"description"`
		Body        string `json:"body"`
		DueDate     string `json:"due_date"`
		Priority    *int   `json:"priority"`
		Difficulty  *int   `json:"difficulty"`
		Tags        []string
		Subtasks    []struct {
			Label       string `json:"label"`
			Description string `json:"description"`
		} `json:"subtasks"`
	}
	if err := mcpParseArgs(args, &p); err != nil {
		return nil, err
	}
	p.Title = strings.TrimSpace(p.Title)
	if p.Title == "" {
		return nil, mcp.InvalidParamsf("title is required")
	}
	// M-4/M-24: input caps — MCP must not be the write vector for
	// megabyte-sized fields that every later read materializes.
	if utf8.RuneCountInString(p.Title) > mcpMaxTitleRunes {
		return nil, mcp.InvalidParamsf("title must be at most %d characters", mcpMaxTitleRunes)
	}
	if utf8.RuneCountInString(p.Description) > mcpMaxDescriptionRunes {
		return nil, mcp.InvalidParamsf("description must be at most %d characters", mcpMaxDescriptionRunes)
	}
	if utf8.RuneCountInString(p.Body) > mcpMaxBodyRunes {
		return nil, mcp.InvalidParamsf("body must be at most %d characters", mcpMaxBodyRunes)
	}
	if len(p.Tags) > mcpMaxInputTags {
		return nil, mcp.InvalidParamsf("at most %d tags per task", mcpMaxInputTags)
	}
	if len(p.Subtasks) > mcpMaxInputSubtasks {
		return nil, mcp.InvalidParamsf("at most %d subtasks per task", mcpMaxInputSubtasks)
	}
	p.DueDate = strings.TrimSpace(p.DueDate)
	if p.DueDate != "" && !mcpDueDatePattern.MatchString(p.DueDate) {
		return nil, mcp.InvalidParamsf("due_date must be YYYY-MM-DD, got %q", p.DueDate)
	}
	priority, difficulty := 0, 0
	if p.Priority != nil {
		priority = *p.Priority
	}
	if p.Difficulty != nil {
		difficulty = *p.Difficulty
	}
	if priority < 0 || priority > 10 {
		return nil, mcp.InvalidParamsf("priority must be 0-10")
	}
	if difficulty < 0 || difficulty > 10 {
		return nil, mcp.InvalidParamsf("difficulty must be 0-10")
	}

	subtasks := []map[string]any{}
	for _, st := range p.Subtasks {
		label := truncateRunes(strings.TrimSpace(st.Label), mcpMaxSubtaskLabelRunes)
		if label == "" {
			continue
		}
		subtasks = append(subtasks, map[string]any{
			"label":       label,
			"description": truncateRunes(strings.TrimSpace(st.Description), mcpMaxSubtaskDescRunes),
			"checked":     false,
		})
	}

	customData, err := json.Marshal(map[string]any{
		"status":                                 "todo",
		"difficulty":                             difficulty,
		"fun":                                    0,
		"priority":                               priority,
		"description":                            strings.TrimSpace(p.Description),
		"due_date":                               p.DueDate,
		"time_estimation":                        "",
		"time_used":                              "",
		"recurring":                              "none",
		"recurring_days":                         0,
		"completed_at":                           "",
		"pending_does_not_force_daily_inclusion": false,
		"subtasks":                               subtasks,
	})
	if err != nil {
		return nil, err
	}

	n, err := s.createNoteCore(ctx, createNoteInput{
		Title:      p.Title,
		Body:       p.Body,
		Type:       "task",
		CustomData: customData,
		Tags:       p.Tags,
	})
	if err != nil {
		var badReq *notetype.BadRequestError
		if errors.As(err, &badReq) {
			return nil, mcp.InvalidParamsf("%s", badReq.Error())
		}
		return nil, err
	}

	t, err := s.mcpLoadTodo(n.ID)
	if err != nil {
		return nil, err
	}
	if err := s.mcpAttachSubtasks(&t); err != nil {
		return nil, err
	}
	capMCPTodo(&t)
	return map[string]any{
		"created": true,
		"task":    t,
	}, nil
}

func (s *Server) mcpSetTodoStatus(ctx context.Context, args json.RawMessage) (any, error) {
	var p struct {
		NoteID int64  `json:"note_id"`
		Status string `json:"status"`
	}
	if err := mcpParseArgs(args, &p); err != nil {
		return nil, err
	}
	if p.NoteID <= 0 {
		return nil, mcp.InvalidParamsf("note_id is required")
	}
	switch p.Status {
	case "todo", "in_progress", "done":
	default:
		return nil, mcp.InvalidParamsf("invalid status %q (valid: todo, in_progress, done)", p.Status)
	}
	actionParams, err := json.Marshal(map[string]any{"status": p.Status})
	if err != nil {
		return nil, err
	}
	return s.mcpTaskAction(ctx, p.NoteID, "set_status", actionParams)
}

func (s *Server) mcpToggleSubtask(ctx context.Context, args json.RawMessage) (any, error) {
	var p struct {
		SubtaskID int64 `json:"subtask_id"`
		Checked   bool  `json:"checked"`
	}
	if err := mcpParseArgs(args, &p); err != nil {
		return nil, err
	}
	if p.SubtaskID <= 0 {
		return nil, mcp.InvalidParamsf("subtask_id is required")
	}

	// L-7 (misc #7 residual): resolve the subtask through a join that
	// filters high_private and non-task parents, so a private parent's
	// subtask answers the same not-found error as a missing subtask — the
	// parent note id, the note's existence, and the privacy flag are never
	// disclosed to an MCP credential holder. The message echoes only the
	// requested subtask id, consistent with the other tools.
	var noteID int64
	err := s.db.QueryRow(`SELECT st.note_id FROM ct_task_subtasks st
		JOIN notes n ON n.id = st.note_id
		WHERE st.id = ? AND COALESCE(n.high_private, 0) = 0 AND n.type = 'task'`, p.SubtaskID).Scan(&noteID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, mcp.InvalidParamsf("subtask %d not found", p.SubtaskID)
	}
	if err != nil {
		return nil, err
	}

	actionParams, err := json.Marshal(map[string]any{"subtask_id": p.SubtaskID, "checked": p.Checked})
	if err != nil {
		return nil, err
	}
	return s.mcpTaskAction(ctx, noteID, "toggle_subtask", actionParams)
}

// mcpTaskAction runs a task plugin action on behalf of an MCP client and
// mirrors the HTTP action dispatcher's post-processing (live notification).
// High_private notes are refused: MCP is an external-agent surface, and the
// action results (set_status returns the full task config) would disclose
// their content.
func (s *Server) mcpTaskAction(ctx context.Context, noteID int64, actionID string, params json.RawMessage) (any, error) {
	var noteType string
	var private int
	err := s.db.QueryRow(`SELECT type, COALESCE(high_private, 0) FROM notes WHERE id = ?`, noteID).Scan(&noteType, &private)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, mcp.InvalidParamsf("note %d not found", noteID)
	}
	if err != nil {
		return nil, err
	}
	// L-7: private and wrong-type notes answer the same not-found error as
	// missing ones — distinct messages would disclose existence, type, and
	// the privacy flag to any MCP credential holder.
	if private != 0 || noteType != "task" {
		return nil, mcp.InvalidParamsf("note %d not found", noteID)
	}

	plugin, ok := s.pluginRegistry()[noteType]
	if !ok {
		return nil, mcp.Publicf("task actions are not available")
	}
	ah, ok := plugin.(notetype.ActionHandler)
	if !ok {
		return nil, mcp.Publicf("task actions are not available")
	}

	result, err := ah.HandleAction(ctx, s.db.DB, 0, noteID, actionID, params)
	if err != nil {
		// The plugin's BadRequestErrors are deliberate, caller-safe messages
		// (validation failures, not-found cases). Everything else — e.g.
		// wrapped database errors — stays internal and is answered with the
		// generic in-band failure by the protocol core.
		var badReq *notetype.BadRequestError
		if errors.As(err, &badReq) {
			return nil, mcp.Publicf("%s", badReq.Error())
		}
		return nil, err
	}
	if shouldNotifyForAction(plugin, actionID) {
		s.notifyNotesChanged("plugin_action", actionRelatedNoteIDs(noteID, result)...)
	}
	return result, nil
}
