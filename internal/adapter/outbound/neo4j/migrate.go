package neo4j

import (
	"context"
	"embed"
	"fmt"
	"sort"
	"strings"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"
)

//go:embed migrations/*.cypher
var migrationsFS embed.FS

// applyMigrations reads every embedded .cypher migration in alphanumeric order
// and executes each statement against Neo4j. Files are split on `;`, with `//`
// comments and blank lines stripped. The same session is reused across statements
// within a file to amortize handshake cost.
//
// Ordering by filename gives a stable run sequence (001_, 002_, …) without a
// manifest. Constraints/indexes use `IF NOT EXISTS`, so re-running on an
// already-migrated database is a no-op — which is why Open can apply migrations
// unconditionally on every start.
func applyMigrations(ctx context.Context, driver neo4jdriver.Driver, database string) error {
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		return fmt.Errorf("listing migrations: %w", err)
	}

	files := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".cypher") {
			continue
		}
		files = append(files, name)
	}
	sort.Strings(files)

	session := driver.NewSession(ctx, neo4jdriver.SessionConfig{
		DatabaseName: database,
		AccessMode:   neo4jdriver.AccessModeWrite,
	})
	defer closeSession(ctx, session, "apply migrations")

	for _, file := range files {
		content, err := migrationsFS.ReadFile("migrations/" + file)
		if err != nil {
			return fmt.Errorf("reading migration %s: %w", file, err)
		}
		statements := parseCypherStatements(string(content))
		for i, stmt := range statements {
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("migration %s cancelled before statement %d: %w", file, i+1, err)
			}
			result, err := session.Run(ctx, stmt, nil)
			if err != nil {
				return fmt.Errorf("execute migration %s statement %d: %w", file, i+1, err)
			}
			if _, err := result.Consume(ctx); err != nil {
				return fmt.Errorf("consume migration %s result %d: %w", file, i+1, err)
			}
		}
	}
	return nil
}

// parseCypherStatements splits a Cypher script into individual statements,
// discarding `//` comments and empty lines.
func parseCypherStatements(content string) []string {
	var statements []string
	var current strings.Builder

	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") {
			continue
		}
		current.WriteString(line)
		current.WriteString("\n")
		if strings.HasSuffix(trimmed, ";") {
			stmt := strings.TrimSpace(current.String())
			stmt = strings.TrimSuffix(stmt, ";")
			stmt = strings.TrimSpace(stmt)
			if stmt != "" {
				statements = append(statements, stmt)
			}
			current.Reset()
		}
	}
	if remaining := strings.TrimSpace(current.String()); remaining != "" {
		statements = append(statements, remaining)
	}
	return statements
}
