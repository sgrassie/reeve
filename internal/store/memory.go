package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

func (s *Store) PutMemory(ctx context.Context, entry *MemoryEntry) (*MemoryEntry, error) {
	now := time.Now().UTC()
	if entry.ID == "" {
		entry.ID = newID("mem")
	}
	if entry.Kind == "" {
		entry.Kind = MemoryKindFact
	}
	if entry.Status == "" {
		entry.Status = MemoryStatusDraft
	}
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = now
	}
	entry.UpdatedAt = now
	tagsJSON := "[]"
	if len(entry.Tags) > 0 {
		b, err := json.Marshal(entry.Tags)
		if err != nil {
			return nil, fmt.Errorf("marshal memory tags: %w", err)
		}
		tagsJSON = string(b)
	}
	var wsID, runID sql.NullString
	if entry.WorkspaceID != "" {
		wsID = sql.NullString{String: entry.WorkspaceID, Valid: true}
	}
	if entry.RunID != "" {
		runID = sql.NullString{String: entry.RunID, Valid: true}
	}

	_, err := s.db.ExecContext(ctx,
		`INSERT INTO memory_entries (id, project_id, workspace_id, topic_key, kind, status, content, tags_json, author_agent, run_id, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		entry.ID, entry.ProjectID, wsID, entry.TopicKey, entry.Kind, entry.Status, entry.Content, tagsJSON, entry.AuthorAgent, runID, formatTime(entry.CreatedAt), formatTime(entry.UpdatedAt),
	)
	if err != nil {
		return nil, fmt.Errorf("insert memory entry: %w", err)
	}
	s.notifyMemory(entry.ProjectID)
	return entry, nil
}

func (s *Store) GetMemory(ctx context.Context, id string) (*MemoryEntry, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, project_id, workspace_id, topic_key, kind, status, content, tags_json, author_agent, run_id, created_at, updated_at
		 FROM memory_entries WHERE id = ?`, id)
	return scanMemory(row)
}

func (s *Store) GetMemoryByKey(ctx context.Context, projectID, topicKey string) ([]*MemoryEntry, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, project_id, workspace_id, topic_key, kind, status, content, tags_json, author_agent, run_id, created_at, updated_at
		 FROM memory_entries
		 WHERE project_id = ? AND topic_key = ? AND status != 'archived'
		 ORDER BY CASE status WHEN 'canonical' THEN 0 ELSE 1 END, updated_at DESC`,
		projectID, topicKey)
	if err != nil {
		return nil, fmt.Errorf("get memory by key: %w", err)
	}
	defer rows.Close()
	return collectMemoryRows(rows)
}

const (
	maxMemoryLimit  = 200
	maxFTSTermCount = 32
)

func clampMemoryLimit(limit, def int) int {
	if limit <= 0 {
		return def
	}
	if limit > maxMemoryLimit {
		return maxMemoryLimit
	}
	return limit
}

func (s *Store) ListMemory(ctx context.Context, projectID, workspaceID, kind, status string, limit int) ([]*MemoryEntry, error) {
	limit = clampMemoryLimit(limit, 50)
	query := `SELECT id, project_id, workspace_id, topic_key, kind, status, content, tags_json, author_agent, run_id, created_at, updated_at
	          FROM memory_entries WHERE project_id = ?`
	args := []any{projectID}
	if workspaceID != "" {
		query += ` AND workspace_id = ?`
		args = append(args, workspaceID)
	}
	if kind != "" {
		query += ` AND kind = ?`
		args = append(args, kind)
	}
	if status != "" {
		query += ` AND status = ?`
		args = append(args, status)
	} else {
		query += ` AND status != 'archived'`
	}
	query += ` ORDER BY CASE status WHEN 'canonical' THEN 0 ELSE 1 END, updated_at DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list memory: %w", err)
	}
	defer rows.Close()
	return collectMemoryRows(rows)
}

func (s *Store) SearchMemory(ctx context.Context, projectID, queryText, kind, status string, limit int) ([]*MemoryEntry, error) {
	limit = clampMemoryLimit(limit, 10)
	queryText = strings.TrimSpace(strings.ReplaceAll(queryText, "\x00", ""))
	if queryText == "" {
		return s.ListMemory(ctx, projectID, "", kind, status, limit)
	}

	ftsQuery := sanitizeFTSQuery(queryText)
	q := `SELECT m.id, m.project_id, m.workspace_id, m.topic_key, m.kind, m.status, m.content, m.tags_json, m.author_agent, m.run_id, m.created_at, m.updated_at
	      FROM memory_fts f
	      JOIN memory_entries m ON m.rowid = f.rowid
	      WHERE memory_fts MATCH ? AND m.project_id = ?`
	args := []any{ftsQuery, projectID}
	if kind != "" {
		q += ` AND m.kind = ?`
		args = append(args, kind)
	}
	if status != "" {
		q += ` AND m.status = ?`
		args = append(args, status)
	} else {
		q += ` AND m.status != 'archived'`
	}
	q += ` ORDER BY CASE m.status WHEN 'canonical' THEN 0 ELSE 1 END, bm25(memory_fts) LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err == nil {
		defer rows.Close()
		return collectMemoryRows(rows)
	}
	if !strings.Contains(strings.ToLower(err.Error()), "fts5") {
		return nil, fmt.Errorf("search memory: %w", err)
	}

	// Fall back to LIKE only when FTS5 rejects punctuation/syntax.
	like := "%" + escapeLike(queryText) + "%"
	fb := `SELECT id, project_id, workspace_id, topic_key, kind, status, content, tags_json, author_agent, run_id, created_at, updated_at
	       FROM memory_entries
	       WHERE project_id = ? AND (topic_key LIKE ? ESCAPE '\' OR content LIKE ? ESCAPE '\' OR tags_json LIKE ? ESCAPE '\')`
	fbArgs := []any{projectID, like, like, like}
	if kind != "" {
		fb += ` AND kind = ?`
		fbArgs = append(fbArgs, kind)
	}
	if status != "" {
		fb += ` AND status = ?`
		fbArgs = append(fbArgs, status)
	} else {
		fb += ` AND status != 'archived'`
	}
	fb += ` ORDER BY updated_at DESC LIMIT ?`
	fbArgs = append(fbArgs, limit)
	rows2, err2 := s.db.QueryContext(ctx, fb, fbArgs...)
	if err2 != nil {
		return nil, fmt.Errorf("search memory: %w", err2)
	}
	defer rows2.Close()
	return collectMemoryRows(rows2)
}

func (s *Store) PromoteMemory(ctx context.Context, id, newStatus string) (*MemoryEntry, error) {
	switch newStatus {
	case MemoryStatusCanonical, MemoryStatusDraft, MemoryStatusArchived:
	default:
		return nil, fmt.Errorf("invalid memory status %q", newStatus)
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE memory_entries SET status = ?, updated_at = ? WHERE id = ?`,
		newStatus, formatTime(time.Now().UTC()), id,
	)
	if err != nil {
		return nil, fmt.Errorf("promote memory: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return nil, ErrNotFound
	}
	entry, err := s.GetMemory(ctx, id)
	if err != nil {
		return nil, err
	}
	s.notifyMemory(entry.ProjectID)
	return entry, nil
}

// ProjectBrief renders a concise, byte-budgeted summary of canonical project memory
// for passive prompt injection into worker runs.
func (s *Store) ProjectBrief(ctx context.Context, projectID string, maxBytes int) (string, error) {
	if maxBytes <= 0 {
		maxBytes = 4096
	}
	entries, err := s.ListMemory(ctx, projectID, "", "", MemoryStatusCanonical, 30)
	if err != nil {
		return "", err
	}
	if len(entries) == 0 {
		return "", nil
	}
	var b strings.Builder
	b.WriteString("## Shared Project Memory (Canonical)\n")
	for _, e := range entries {
		line := fmt.Sprintf("- [%s] %s: %s\n", e.Kind, e.TopicKey, strings.TrimSpace(e.Content))
		if b.Len()+len(line) > maxBytes {
			b.WriteString("... (use memory_search MCP tool for more)\n")
			break
		}
		b.WriteString(line)
	}
	return b.String(), nil
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func sanitizeFTSQuery(raw string) string {
	fields := strings.Fields(raw)
	if len(fields) > maxFTSTermCount {
		fields = fields[:maxFTSTermCount]
	}
	quoted := make([]string, 0, len(fields))
	for _, f := range fields {
		clean := strings.ReplaceAll(f, `"`, `""`)
		quoted = append(quoted, `"`+clean+`"`)
	}
	return strings.Join(quoted, " OR ")
}

func collectMemoryRows(rows *sql.Rows) ([]*MemoryEntry, error) {
	var out []*MemoryEntry
	for rows.Next() {
		e, err := scanMemory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func scanMemory(r scanner) (*MemoryEntry, error) {
	var e MemoryEntry
	var wsID, runID sql.NullString
	var tagsJSON, created, updated string
	if err := r.Scan(&e.ID, &e.ProjectID, &wsID, &e.TopicKey, &e.Kind, &e.Status, &e.Content, &tagsJSON, &e.AuthorAgent, &runID, &created, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("scan memory entry: %w", err)
	}
	e.WorkspaceID = wsID.String
	e.RunID = runID.String
	e.CreatedAt = parseTime(created)
	e.UpdatedAt = parseTime(updated)
	_ = json.Unmarshal([]byte(tagsJSON), &e.Tags)
	if e.Tags == nil {
		e.Tags = []string{}
	}
	return &e, nil
}
