package main

import (
	"database/sql"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

type Store struct {
	db *sql.DB
}

type DailyUsage struct {
	Date                string  `json:"date"`
	InputTokens         int64   `json:"input_tokens"`
	OutputTokens        int64   `json:"output_tokens"`
	CacheCreationTokens int64   `json:"cache_creation_tokens"`
	CacheReadTokens     int64   `json:"cache_read_tokens"`
	TotalTokens         int64   `json:"total_tokens"`
	EstCostUSD          float64 `json:"est_cost_usd"`
	MessageCount        int64   `json:"message_count"`
	SessionCount        int64   `json:"session_count"`
}

type ModelUsage struct {
	Model        string  `json:"model"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	TotalTokens  int64   `json:"total_tokens"`
	EstCostUSD   float64 `json:"est_cost_usd"`
	MessageCount int64   `json:"message_count"`
}

type ProjectUsage struct {
	Project      string  `json:"project"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	TotalTokens  int64   `json:"total_tokens"`
	EstCostUSD   float64 `json:"est_cost_usd"`
	MessageCount int64   `json:"message_count"`
}

type SessionSummary struct {
	SessionID    string `json:"session_id"`
	Project      string `json:"project"`
	Model        string `json:"model"`
	FirstSeen    string `json:"first_seen"`
	LastSeen     string `json:"last_seen"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
	TotalTokens  int64  `json:"total_tokens"`
	MessageCount int64  `json:"message_count"`
}

type TodaySummary struct {
	InputTokens         int64   `json:"input_tokens"`
	OutputTokens        int64   `json:"output_tokens"`
	CacheCreationTokens int64   `json:"cache_creation_tokens"`
	CacheReadTokens     int64   `json:"cache_read_tokens"`
	TotalTokens         int64   `json:"total_tokens"`
	EstCostUSD          float64 `json:"est_cost_usd"`
	SessionCount        int64   `json:"session_count"`
	MessageCount        int64   `json:"message_count"`
}

func NewStore(dbPath string) (*Store, error) {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open db: %w", err)
	}

	// Enable WAL mode for better concurrent reads
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		db.Close()
		return nil, fmt.Errorf("set WAL mode: %w", err)
	}

	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return s, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) migrate() error {
	_, err := s.db.Exec(`
		CREATE TABLE IF NOT EXISTS messages (
			message_id   TEXT PRIMARY KEY,
			session_id   TEXT NOT NULL,
			project      TEXT NOT NULL,
			model        TEXT NOT NULL,
			role         TEXT NOT NULL,
			timestamp    TEXT NOT NULL,
			date         TEXT NOT NULL,
			input_tokens         INTEGER NOT NULL DEFAULT 0,
			output_tokens        INTEGER NOT NULL DEFAULT 0,
			cache_creation_tokens INTEGER NOT NULL DEFAULT 0,
			cache_read_tokens    INTEGER NOT NULL DEFAULT 0
		);

		CREATE INDEX IF NOT EXISTS idx_messages_date ON messages(date);
		CREATE INDEX IF NOT EXISTS idx_messages_session ON messages(session_id);
		CREATE INDEX IF NOT EXISTS idx_messages_project ON messages(project);
		CREATE INDEX IF NOT EXISTS idx_messages_model ON messages(model);
		CREATE INDEX IF NOT EXISTS idx_messages_timestamp ON messages(timestamp);
	`)
	return err
}

// InsertMessages stores parsed messages, skipping duplicates. Returns count of newly inserted rows.
func (s *Store) InsertMessages(messages []ParsedMessage) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	stmt, err := tx.Prepare(`
		INSERT OR IGNORE INTO messages
			(message_id, session_id, project, model, role, timestamp, date,
			 input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()

	inserted := 0
	for _, m := range messages {
		date := m.Timestamp.Format("2006-01-02")
		result, err := stmt.Exec(
			m.MessageID, m.SessionID, m.Project, m.Model, m.Role,
			m.Timestamp.Format(time.RFC3339), date,
			m.InputTokens, m.OutputTokens, m.CacheCreationTokens, m.CacheReadTokens,
		)
		if err != nil {
			return inserted, fmt.Errorf("insert message %s: %w", m.MessageID, err)
		}
		n, _ := result.RowsAffected()
		inserted += int(n)
	}

	return inserted, tx.Commit()
}

// GetDailyUsage returns aggregated daily usage for the last N days.
func (s *Store) GetDailyUsage(days int) ([]DailyUsage, error) {
	rows, err := s.db.Query(`
		SELECT
			date,
			SUM(input_tokens) as input_tokens,
			SUM(output_tokens) as output_tokens,
			SUM(cache_creation_tokens) as cache_creation_tokens,
			SUM(cache_read_tokens) as cache_read_tokens,
			SUM(input_tokens + output_tokens + cache_creation_tokens + cache_read_tokens) as total_tokens,
			COUNT(*) as message_count,
			COUNT(DISTINCT session_id) as session_count
		FROM messages
		WHERE date >= date('now', ?)
		GROUP BY date
		ORDER BY date ASC
	`, fmt.Sprintf("-%d days", days))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []DailyUsage
	for rows.Next() {
		var d DailyUsage
		if err := rows.Scan(&d.Date, &d.InputTokens, &d.OutputTokens,
			&d.CacheCreationTokens, &d.CacheReadTokens, &d.TotalTokens,
			&d.MessageCount, &d.SessionCount); err != nil {
			return nil, err
		}
		d.EstCostUSD = s.estimateDailyCost(d)
		results = append(results, d)
	}
	return results, rows.Err()
}

// GetModelUsage returns usage broken down by model for a date range.
func (s *Store) GetModelUsage(days int) ([]ModelUsage, error) {
	rows, err := s.db.Query(`
		SELECT
			model,
			SUM(input_tokens) as input_tokens,
			SUM(output_tokens) as output_tokens,
			SUM(input_tokens + output_tokens) as total_tokens,
			COUNT(*) as message_count
		FROM messages
		WHERE date >= date('now', ?)
		GROUP BY model
		ORDER BY total_tokens DESC
	`, fmt.Sprintf("-%d days", days))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []ModelUsage
	for rows.Next() {
		var m ModelUsage
		if err := rows.Scan(&m.Model, &m.InputTokens, &m.OutputTokens,
			&m.TotalTokens, &m.MessageCount); err != nil {
			return nil, err
		}
		m.EstCostUSD = estimateCostForModel(m.Model, m.InputTokens, m.OutputTokens)
		results = append(results, m)
	}
	return results, rows.Err()
}

// GetProjectUsage returns usage broken down by project for a date range.
func (s *Store) GetProjectUsage(days int) ([]ProjectUsage, error) {
	rows, err := s.db.Query(`
		SELECT
			project,
			SUM(input_tokens) as input_tokens,
			SUM(output_tokens) as output_tokens,
			SUM(input_tokens + output_tokens) as total_tokens,
			COUNT(*) as message_count
		FROM messages
		WHERE date >= date('now', ?)
		GROUP BY project
		ORDER BY total_tokens DESC
	`, fmt.Sprintf("-%d days", days))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []ProjectUsage
	for rows.Next() {
		var p ProjectUsage
		if err := rows.Scan(&p.Project, &p.InputTokens, &p.OutputTokens,
			&p.TotalTokens, &p.MessageCount); err != nil {
			return nil, err
		}
		results = append(results, p)
	}
	return results, rows.Err()
}

// GetRecentSessions returns recent sessions with aggregated stats.
func (s *Store) GetRecentSessions(limit int) ([]SessionSummary, error) {
	rows, err := s.db.Query(`
		SELECT
			session_id,
			project,
			model,
			MIN(timestamp) as first_seen,
			MAX(timestamp) as last_seen,
			SUM(input_tokens) as input_tokens,
			SUM(output_tokens) as output_tokens,
			SUM(input_tokens + output_tokens) as total_tokens,
			COUNT(*) as message_count
		FROM messages
		GROUP BY session_id
		ORDER BY last_seen DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []SessionSummary
	for rows.Next() {
		var s SessionSummary
		if err := rows.Scan(&s.SessionID, &s.Project, &s.Model,
			&s.FirstSeen, &s.LastSeen, &s.InputTokens, &s.OutputTokens,
			&s.TotalTokens, &s.MessageCount); err != nil {
			return nil, err
		}
		results = append(results, s)
	}
	return results, rows.Err()
}

// GetTodaySummary returns aggregated usage for today.
func (s *Store) GetTodaySummary() (*TodaySummary, error) {
	return s.getPeriodSummary("date = date('now')", "date = date('now')")
}

// GetMonthSummary returns aggregated usage for the current calendar month.
func (s *Store) GetMonthSummary() (*TodaySummary, error) {
	return s.getPeriodSummary(
		"strftime('%Y-%m', date) = strftime('%Y-%m', 'now')",
		"strftime('%Y-%m', date) = strftime('%Y-%m', 'now')",
	)
}

// GetYearSummary returns aggregated usage for the current calendar year.
func (s *Store) GetYearSummary() (*TodaySummary, error) {
	return s.getPeriodSummary(
		"strftime('%Y', date) = strftime('%Y', 'now')",
		"strftime('%Y', date) = strftime('%Y', 'now')",
	)
}

func (s *Store) getPeriodSummary(whereClause, costWhereClause string) (*TodaySummary, error) {
	row := s.db.QueryRow(`
		SELECT
			COALESCE(SUM(input_tokens), 0),
			COALESCE(SUM(output_tokens), 0),
			COALESCE(SUM(cache_creation_tokens), 0),
			COALESCE(SUM(cache_read_tokens), 0),
			COALESCE(SUM(input_tokens + output_tokens + cache_creation_tokens + cache_read_tokens), 0),
			COUNT(*),
			COUNT(DISTINCT session_id)
		FROM messages
		WHERE `+whereClause)

	var t TodaySummary
	if err := row.Scan(&t.InputTokens, &t.OutputTokens,
		&t.CacheCreationTokens, &t.CacheReadTokens, &t.TotalTokens,
		&t.MessageCount, &t.SessionCount); err != nil {
		return nil, err
	}

	rows, err := s.db.Query(`
		SELECT model, SUM(input_tokens), SUM(output_tokens),
		       SUM(cache_creation_tokens), SUM(cache_read_tokens)
		FROM messages WHERE `+costWhereClause+` GROUP BY model`)
	if err != nil {
		return &t, nil
	}
	defer rows.Close()
	for rows.Next() {
		var model string
		var inp, out, cacheCreate, cacheRead int64
		if err := rows.Scan(&model, &inp, &out, &cacheCreate, &cacheRead); err != nil {
			continue
		}
		t.EstCostUSD += estimateCostDetailed(model, inp, out, cacheCreate, cacheRead)
	}
	return &t, nil
}

// estimateDailyCost calculates API-equivalent cost for a day's usage.
func (s *Store) estimateDailyCost(d DailyUsage) float64 {
	rows, err := s.db.Query(`
		SELECT model, SUM(input_tokens), SUM(output_tokens),
		       SUM(cache_creation_tokens), SUM(cache_read_tokens)
		FROM messages WHERE date = ? GROUP BY model
	`, d.Date)
	if err != nil {
		return 0
	}
	defer rows.Close()

	var total float64
	for rows.Next() {
		var model string
		var inp, out, cacheCreate, cacheRead int64
		if err := rows.Scan(&model, &inp, &out, &cacheCreate, &cacheRead); err != nil {
			continue
		}
		total += estimateCostDetailed(model, inp, out, cacheCreate, cacheRead)
	}
	return total
}

// estimateCostForModel calculates API-equivalent cost for a model.
func estimateCostForModel(model string, inputTokens, outputTokens int64) float64 {
	return estimateCostDetailed(model, inputTokens, outputTokens, 0, 0)
}

// estimateCostDetailed calculates API-equivalent cost with cache token details.
func estimateCostDetailed(model string, inputTokens, outputTokens, cacheCreation, cacheRead int64) float64 {
	var inputPricePerM, outputPricePerM float64

	switch {
	case contains(model, "opus"):
		inputPricePerM = 15.0
		outputPricePerM = 75.0
	case contains(model, "sonnet"):
		inputPricePerM = 3.0
		outputPricePerM = 15.0
	case contains(model, "haiku"):
		inputPricePerM = 0.80
		outputPricePerM = 4.0
	default:
		// Default to sonnet pricing
		inputPricePerM = 3.0
		outputPricePerM = 15.0
	}

	inputCost := float64(inputTokens) / 1_000_000 * inputPricePerM
	outputCost := float64(outputTokens) / 1_000_000 * outputPricePerM
	cacheCreateCost := float64(cacheCreation) / 1_000_000 * inputPricePerM * 1.25
	cacheReadCost := float64(cacheRead) / 1_000_000 * inputPricePerM * 0.10

	return inputCost + outputCost + cacheCreateCost + cacheReadCost
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && searchString(s, substr)
}

func searchString(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
