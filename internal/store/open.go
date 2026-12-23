package store

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"io"
	"os"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schema string

func Open(ctx context.Context, path string) (*Queries, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("apply schema: %w", err)
	}
	if path != ":memory:" {
		// Session tokens are stored in plaintext; keep the file private.
		if err := os.Chmod(path, 0o600); err != nil {
			db.Close()
			return nil, fmt.Errorf("chmod db: %w", err)
		}
	}
	return New(db), nil
}

func (q *Queries) Close() error {
	if closer, ok := q.db.(io.Closer); ok {
		return closer.Close()
	}
	return nil
}
