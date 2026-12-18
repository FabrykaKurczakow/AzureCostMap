// Package neo4j is the outbound adapter implementing port.GraphStore over Neo4j:
// schema migrations (applied on Open) and the batched upsert + archive-stale
// reconciliation that turns an ARG crawl into the property graph.
package neo4j

import (
	"context"
	"fmt"
	"time"

	neo4jdriver "github.com/neo4j/neo4j-go-driver/v6/neo4j"
	neo4jconfig "github.com/neo4j/neo4j-go-driver/v6/neo4j/config"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

const (
	defaultDatabase              = "neo4j"
	defaultMaxPoolSize           = 50
	defaultConnectionTimeout     = 30 * time.Second
	defaultMaxConnectionLifetime = 1 * time.Hour
	queryTimeout                 = 60 * time.Second
	// upsertBatchSize bounds how many rows ride in a single UNWIND-driven MERGE
	// transaction. 1k keeps per-tx state cheap and each chunk inside queryTimeout
	// even for estates far larger than today's 676 resources.
	upsertBatchSize = 1000
)

// Config holds the parameters needed to open a Neo4j connection.
type Config struct {
	URI      string
	Username string
	Password string
}

// Store is a thin wrapper around the Neo4j driver with the write + read
// operations azurecostmap needs. It implements port.GraphStore.
type Store struct {
	driver   neo4jdriver.Driver
	database string
	logger   zerolog.Logger
}

// Open creates a Store, verifies connectivity, and applies the embedded schema
// migration (idempotent). Callers must invoke Close when done.
func Open(ctx context.Context, cfg Config, logger zerolog.Logger) (*Store, error) {
	driver, err := neo4jdriver.NewDriver(
		cfg.URI,
		neo4jdriver.BasicAuth(cfg.Username, cfg.Password, ""),
		func(c *neo4jconfig.Config) {
			c.MaxConnectionPoolSize = defaultMaxPoolSize
			c.ConnectionAcquisitionTimeout = defaultConnectionTimeout
			c.MaxConnectionLifetime = defaultMaxConnectionLifetime
		},
	)
	if err != nil {
		return nil, fmt.Errorf("creating neo4j driver: %w", err)
	}

	if err := driver.VerifyConnectivity(ctx); err != nil {
		closeDriver(ctx, driver)
		return nil, fmt.Errorf("verifying neo4j connectivity: %w", err)
	}

	if err := applyMigrations(ctx, driver, defaultDatabase); err != nil {
		closeDriver(ctx, driver)
		return nil, fmt.Errorf("applying migrations: %w", err)
	}

	return &Store{
		driver:   driver,
		database: defaultDatabase,
		logger:   logger,
	}, nil
}

// Close shuts down the underlying driver.
func (s *Store) Close(ctx context.Context) error {
	return s.driver.Close(ctx)
}

// VerifyConnectivity checks that the store can reach Neo4j. It backs the serve
// readiness probe; callers supply a bounded context.
func (s *Store) VerifyConnectivity(ctx context.Context) error {
	if err := s.driver.VerifyConnectivity(ctx); err != nil {
		return fmt.Errorf("verifying neo4j connectivity: %w", err)
	}
	return nil
}

// runWriteBatches splits batch into upsertBatchSize chunks, each executed in its
// own queryTimeout-bounded ExecuteWrite under a fresh session. paramName is the
// UNWIND parameter the query expects (e.g. "resources"). On any chunk failure it
// returns immediately with the batch index annotated.
func (s *Store) runWriteBatches(ctx context.Context, query, paramName string, batch []map[string]any, extra map[string]any) error {
	totalBatches := (len(batch) + upsertBatchSize - 1) / upsertBatchSize
	for start, batchIdx := 0, 0; start < len(batch); start, batchIdx = start+upsertBatchSize, batchIdx+1 {
		end := start + upsertBatchSize
		if end > len(batch) {
			end = len(batch)
		}
		chunk := batch[start:end]
		if err := s.runWriteChunk(ctx, query, paramName, chunk, extra); err != nil {
			return fmt.Errorf("batch %d/%d: %w", batchIdx+1, totalBatches, err)
		}
	}
	return nil
}

// runWriteChunk runs one chunk's write in a fresh session bounded by its own
// queryTimeout. extra carries scalar parameters (run id, timestamp) shared by
// every row in the chunk.
func (s *Store) runWriteChunk(ctx context.Context, query, paramName string, chunk []map[string]any, extra map[string]any) error {
	chunkCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(chunkCtx, neo4jdriver.SessionConfig{DatabaseName: s.database})
	defer closeSession(chunkCtx, session, "upsert "+paramName)

	params := map[string]any{paramName: chunk}
	for k, v := range extra {
		params[k] = v
	}

	_, err := session.ExecuteWrite(chunkCtx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		result, err := tx.Run(chunkCtx, query, params)
		if err != nil {
			return nil, fmt.Errorf("running upsert: %w", err)
		}
		if _, err := result.Consume(chunkCtx); err != nil {
			return nil, fmt.Errorf("consuming result: %w", err)
		}
		return nil, nil
	})
	if err != nil {
		return fmt.Errorf("transaction: %w", err)
	}
	return nil
}

// runCountedWriteBatches is runWriteBatches for a query that ends in
// `RETURN count(...) AS written`: it returns the sum of written over every chunk.
func (s *Store) runCountedWriteBatches(ctx context.Context, query, paramName string, batch []map[string]any, extra map[string]any) (int, error) {
	total := 0
	for start := 0; start < len(batch); start += upsertBatchSize {
		end := min(start+upsertBatchSize, len(batch))
		n, err := s.runCountedWriteChunk(ctx, query, paramName, batch[start:end], extra)
		if err != nil {
			return total, fmt.Errorf("batch starting at row %d: %w", start, err)
		}
		total += n
	}
	return total, nil
}

func (s *Store) runCountedWriteChunk(ctx context.Context, query, paramName string, chunk []map[string]any, extra map[string]any) (int, error) {
	chunkCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(chunkCtx, neo4jdriver.SessionConfig{DatabaseName: s.database})
	defer closeSession(chunkCtx, session, "upsert "+paramName)

	params := map[string]any{paramName: chunk}
	for k, v := range extra {
		params[k] = v
	}
	written, err := session.ExecuteWrite(chunkCtx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		result, err := tx.Run(chunkCtx, query, params)
		if err != nil {
			return nil, fmt.Errorf("running upsert: %w", err)
		}
		rec, err := result.Single(chunkCtx)
		if err != nil {
			return nil, fmt.Errorf("reading written count: %w", err)
		}
		v, _ := rec.Get("written")
		return v, nil
	})
	if err != nil {
		return 0, fmt.Errorf("transaction: %w", err)
	}
	return asInt(written), nil
}

// runCollectBatches is runWriteBatches for a query that returns rows: it returns every
// chunk's rows in order. Rows are collected inside the transaction function and
// returned from it, so a driver retry of the function never duplicates them.
func (s *Store) runCollectBatches(ctx context.Context, query, paramName string, batch []map[string]any, extra map[string]any) ([]*neo4jdriver.Record, error) {
	out := make([]*neo4jdriver.Record, 0, len(batch))
	for start := 0; start < len(batch); start += upsertBatchSize {
		end := min(start+upsertBatchSize, len(batch))
		rows, err := s.runCollectChunk(ctx, query, paramName, batch[start:end], extra)
		if err != nil {
			return nil, fmt.Errorf("batch starting at row %d: %w", start, err)
		}
		out = append(out, rows...)
	}
	return out, nil
}

func (s *Store) runCollectChunk(ctx context.Context, query, paramName string, chunk []map[string]any, extra map[string]any) ([]*neo4jdriver.Record, error) {
	chunkCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	session := s.driver.NewSession(chunkCtx, neo4jdriver.SessionConfig{DatabaseName: s.database})
	defer closeSession(chunkCtx, session, "upsert "+paramName)

	params := map[string]any{paramName: chunk}
	for k, v := range extra {
		params[k] = v
	}
	rows, err := session.ExecuteWrite(chunkCtx, func(tx neo4jdriver.ManagedTransaction) (any, error) {
		result, err := tx.Run(chunkCtx, query, params)
		if err != nil {
			return nil, fmt.Errorf("running upsert: %w", err)
		}
		recs, err := result.Collect(chunkCtx)
		if err != nil {
			return nil, fmt.Errorf("collecting rows: %w", err)
		}
		return recs, nil
	})
	if err != nil {
		return nil, fmt.Errorf("transaction: %w", err)
	}
	recs, _ := rows.([]*neo4jdriver.Record)
	return recs, nil
}

// closeSession closes a Neo4j session and logs any error at warn level. Used in
// defer paths where returning the close error would mask the caller's primary
// result.
func closeSession(ctx context.Context, session neo4jdriver.Session, op string) {
	if err := session.Close(ctx); err != nil {
		log.Warn().Err(err).Str("operation", op).Msg("closing neo4j session")
	}
}

// closeDriver closes the driver on an Open failure path, logging any error so it
// is not silently dropped.
func closeDriver(ctx context.Context, driver neo4jdriver.Driver) {
	if err := driver.Close(ctx); err != nil {
		log.Warn().Err(err).Msg("closing neo4j driver after open failure")
	}
}
