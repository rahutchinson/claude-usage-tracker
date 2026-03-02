package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Parser struct {
	ProjectsDir string
}

// ParsedMessage represents a single API call with token usage.
type ParsedMessage struct {
	MessageID   string    // API message ID (message.id) - used for dedup
	SessionID   string    // Session UUID from the JSONL
	Project     string    // Project directory name
	Model       string    // e.g., "claude-opus-4-6"
	Role        string    // "assistant" or "user"
	Timestamp   time.Time // When the message was recorded
	InputTokens int64
	OutputTokens int64
	CacheCreationTokens int64
	CacheReadTokens     int64
}

// jsonlLine represents the top-level structure of a JSONL line.
type jsonlLine struct {
	Type      string          `json:"type"`
	SessionID string          `json:"sessionId"`
	Timestamp string          `json:"timestamp"`
	UUID      string          `json:"uuid"`
	Message   json.RawMessage `json:"message"`
}

// messagePayload represents the message object within an assistant line.
type messagePayload struct {
	ID    string       `json:"id"`
	Model string       `json:"model"`
	Role  string       `json:"role"`
	Usage *usageData   `json:"usage"`
}

type usageData struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
}

// ParseAll walks the projects directory and parses all JSONL files.
func (p *Parser) ParseAll() ([]ParsedMessage, error) {
	var allMessages []ParsedMessage
	var errs []error

	// Track seen message IDs within this parse to deduplicate streaming chunks.
	seen := make(map[string]bool)

	err := filepath.WalkDir(p.ProjectsDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			errs = append(errs, fmt.Errorf("walk error at %s: %w", path, err))
			return nil // continue walking
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}

		project := extractProject(path, p.ProjectsDir)
		msgs, parseErrs := p.parseFile(path, project, seen)
		allMessages = append(allMessages, msgs...)
		errs = append(errs, parseErrs...)
		return nil
	})
	if err != nil {
		errs = append(errs, err)
	}

	if len(errs) > 0 {
		return allMessages, fmt.Errorf("encountered %d errors during parsing (first: %v)", len(errs), errs[0])
	}
	return allMessages, nil
}

func (p *Parser) parseFile(path, project string, seen map[string]bool) ([]ParsedMessage, []error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, []error{fmt.Errorf("open %s: %w", path, err)}
	}
	defer f.Close()

	var messages []ParsedMessage
	var errs []error

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 1024*1024), 10*1024*1024) // up to 10MB lines

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}

		var entry jsonlLine
		if err := json.Unmarshal(line, &entry); err != nil {
			continue // skip malformed lines
		}

		if entry.Type != "assistant" {
			continue
		}

		var msg messagePayload
		if err := json.Unmarshal(entry.Message, &msg); err != nil {
			continue
		}

		// Skip lines without usage data or message ID
		if msg.Usage == nil || msg.ID == "" {
			continue
		}

		// Deduplicate: same message.id appears on multiple streaming chunks
		if seen[msg.ID] {
			continue
		}
		seen[msg.ID] = true

		ts, err := time.Parse(time.RFC3339Nano, entry.Timestamp)
		if err != nil {
			ts = time.Now()
		}

		sessionID := entry.SessionID
		if sessionID == "" {
			// Try to extract from file path
			sessionID = extractSessionID(path)
		}

		messages = append(messages, ParsedMessage{
			MessageID:           msg.ID,
			SessionID:           sessionID,
			Project:             project,
			Model:               msg.Model,
			Role:                msg.Role,
			Timestamp:           ts,
			InputTokens:         msg.Usage.InputTokens,
			OutputTokens:        msg.Usage.OutputTokens,
			CacheCreationTokens: msg.Usage.CacheCreationInputTokens,
			CacheReadTokens:     msg.Usage.CacheReadInputTokens,
		})
	}

	if err := scanner.Err(); err != nil {
		errs = append(errs, fmt.Errorf("scan %s: %w", path, err))
	}

	return messages, errs
}

// extractProject gets a human-readable project name from the path.
// Projects dirs look like: -home-ryanahutchinson-code-project-name
func extractProject(filePath, projectsDir string) string {
	rel, err := filepath.Rel(projectsDir, filePath)
	if err != nil {
		return "unknown"
	}
	// First path component is the project directory
	parts := strings.SplitN(rel, string(filepath.Separator), 2)
	if len(parts) == 0 {
		return "unknown"
	}
	dirName := parts[0]

	// Convert dash-encoded path to just the last meaningful segment
	// e.g., "-home-user-code-my-project" -> "my-project"
	segments := strings.Split(dirName, "-")
	// Find the last non-empty meaningful segments after common prefixes
	// The encoding replaces / with -, so we look for the project name at the end
	if len(segments) > 2 {
		// Try to find "code" or similar marker and take everything after
		for i, s := range segments {
			if s == "code" && i+1 < len(segments) {
				return strings.Join(segments[i+1:], "-")
			}
		}
		// Fallback: take last 2 segments
		if len(segments) > 2 {
			return strings.Join(segments[len(segments)-2:], "-")
		}
	}
	return dirName
}

// extractSessionID gets the session ID from a file path.
func extractSessionID(path string) string {
	base := filepath.Base(path)
	return strings.TrimSuffix(base, ".jsonl")
}
