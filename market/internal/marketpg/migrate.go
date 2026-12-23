package marketpg

import (
	"context"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"quantsage/market/migrations"
)

// Migration describes one embedded goose-compatible SQL migration.
type Migration struct {
	Version int
	Name    string
	UpSQL   string
}

// LoadMigrations parses the embedded migrations in ascending version order.
func LoadMigrations() ([]Migration, error) {
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	out := make([]Migration, 0, len(names))
	for _, name := range names {
		prefix := name
		if idx := strings.IndexByte(name, '_'); idx > 0 {
			prefix = name[:idx]
		}
		version, err := strconv.Atoi(prefix)
		if err != nil || version <= 0 {
			return nil, fmt.Errorf("invalid migration filename %q", name)
		}
		data, err := fs.ReadFile(migrations.FS, name)
		if err != nil {
			return nil, err
		}
		up, err := upSection(string(data))
		if err != nil {
			return nil, fmt.Errorf("migration %s: %w", name, err)
		}
		out = append(out, Migration{Version: version, Name: name, UpSQL: up})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	for i := 1; i < len(out); i++ {
		if out[i].Version == out[i-1].Version {
			return nil, fmt.Errorf("duplicate migration version %d", out[i].Version)
		}
	}
	return out, nil
}

func upSection(sqlText string) (string, error) {
	lines := strings.Split(sqlText, "\n")
	inUp := false
	seenUp := false
	var b strings.Builder
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch trimmed {
		case "-- +goose Up":
			inUp = true
			seenUp = true
			continue
		case "-- +goose Down":
			inUp = false
			continue
		}
		if inUp {
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	if !seenUp {
		return "", fmt.Errorf("missing -- +goose Up section")
	}
	return b.String(), nil
}

// SplitSQLStatements splits a simple SQL script into statements while
// respecting single-quoted strings, double-quoted identifiers, dollar-quoted
// bodies, and SQL comments. Our migrations contain no procedural blocks, but
// the parser keeps those constructs safe for future migrations.
func SplitSQLStatements(script string) ([]string, error) {
	var statements []string
	var cur strings.Builder
	var quote rune
	var dollarTag string
	inLineComment := false
	inBlockComment := false
	runes := []rune(script)
	for i := 0; i < len(runes); i++ {
		ch := runes[i]
		if inLineComment {
			if ch == '\n' {
				inLineComment = false
				cur.WriteRune(ch)
			}
			continue
		}
		if inBlockComment {
			if ch == '*' && i+1 < len(runes) && runes[i+1] == '/' {
				inBlockComment = false
				i++
			}
			continue
		}
		if dollarTag != "" {
			cur.WriteRune(ch)
			if ch == '$' {
				// Check whether the closing tag ends at this position.
				tagRunes := []rune(dollarTag)
				if i-len(tagRunes)+1 >= 0 {
					start := i - len(tagRunes) + 1
					if string(runes[start:i+1]) == dollarTag {
						dollarTag = ""
					}
				}
			}
			continue
		}
		if quote != 0 {
			cur.WriteRune(ch)
			if ch == quote {
				if i+1 < len(runes) && runes[i+1] == quote {
					cur.WriteRune(runes[i+1])
					i++
				} else {
					quote = 0
				}
			}
			continue
		}
		if ch == '-' && i+1 < len(runes) && runes[i+1] == '-' {
			inLineComment = true
			i++
			continue
		}
		if ch == '/' && i+1 < len(runes) && runes[i+1] == '*' {
			inBlockComment = true
			i++
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			cur.WriteRune(ch)
			continue
		}
		if ch == '$' {
			// Find a dollar-quote tag like $tag$ or $$.
			j := i + 1
			for j < len(runes) && (runes[j] == '_' || (runes[j] >= 'a' && runes[j] <= 'z') || (runes[j] >= 'A' && runes[j] <= 'Z') || (runes[j] >= '0' && runes[j] <= '9')) {
				j++
			}
			if j < len(runes) && runes[j] == '$' {
				dollarTag = string(runes[i : j+1])
				cur.WriteString(dollarTag)
				i = j
				continue
			}
		}
		if ch == ';' {
			stmt := strings.TrimSpace(cur.String())
			if stmt != "" {
				statements = append(statements, stmt)
			}
			cur.Reset()
			continue
		}
		cur.WriteRune(ch)
	}
	if quote != 0 || dollarTag != "" || inBlockComment {
		return nil, fmt.Errorf("unterminated SQL literal/comment")
	}
	if stmt := strings.TrimSpace(cur.String()); stmt != "" {
		statements = append(statements, stmt)
	}
	return statements, nil
}

// Migrate applies all pending embedded migrations in version order and records
// them in market.schema_migrations. It is idempotent and safe to run at every
// startup.
func Migrate(ctx context.Context, pool *pgxpool.Pool) ([]Migration, error) {
	// Multiple market-core roles start concurrently against the same database;
	// a session-level advisory lock serializes schema bootstrap / migrations.
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	const migrationLockKey int64 = 0x51534d41 // "QSMA"
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, migrationLockKey); err != nil {
		return nil, fmt.Errorf("acquire migration lock: %w", err)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = conn.Exec(unlockCtx, `SELECT pg_advisory_unlock($1)`, migrationLockKey)
	}()
	if _, err := conn.Exec(ctx, `CREATE SCHEMA IF NOT EXISTS market`); err != nil {
		return nil, fmt.Errorf("create market schema: %w", err)
	}
	if _, err := conn.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS market.schema_migrations (
			version BIGINT PRIMARY KEY,
			name TEXT NOT NULL,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`); err != nil {
		return nil, fmt.Errorf("create schema_migrations: %w", err)
	}
	all, err := LoadMigrations()
	if err != nil {
		return nil, err
	}
	var applied []Migration
	for _, mig := range all {
		var exists bool
		if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM market.schema_migrations WHERE version=$1)`, mig.Version).Scan(&exists); err != nil {
			return nil, err
		}
		if exists {
			continue
		}
		statements, err := SplitSQLStatements(mig.UpSQL)
		if err != nil {
			return nil, fmt.Errorf("migration %s parse: %w", mig.Name, err)
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return nil, err
		}
		for _, stmt := range statements {
			if _, err := tx.Exec(ctx, stmt); err != nil {
				_ = tx.Rollback(ctx)
				return nil, fmt.Errorf("migration %s failed: %w", mig.Name, err)
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO market.schema_migrations (version, name) VALUES ($1, $2)`, mig.Version, mig.Name); err != nil {
			_ = tx.Rollback(ctx)
			return nil, err
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		applied = append(applied, mig)
	}
	return applied, nil
}

// MigrationVersion returns the maximum applied migration version (0 when none).
func MigrationVersion(ctx context.Context, pool *pgxpool.Pool) (int, error) {
	var version int
	err := pool.QueryRow(ctx, `SELECT COALESCE(MAX(version), 0) FROM market.schema_migrations`).Scan(&version)
	return version, err
}
