package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Info is the database as the /dev panel and /bot-stats show it.
type Info struct {
	Version   string        // PostgreSQL's server_version
	Migration int           // the newest applied migration
	Size      int64         // bytes, the whole database
	Ping      time.Duration // one round trip
	Tables    []Table
	Pool      Pool
}

// Table is one of ahorn's tables. Rows is PostgreSQL's estimate, cheap even for plays.
type Table struct {
	Name  string
	Rows  int64
	Bytes int64 // with indexes and TOAST
}

// Pool is this process's connection pool.
type Pool struct {
	Total, Idle, InUse, Max                    int32
	Acquires, WaitedAcquires, CanceledAcquires int64
	AcquireTime                                time.Duration // summed over all acquires
}

// Info reads the database's version, size, tables and pool.
func (s *Store) Info(ctx context.Context) (Info, error) {
	var info Info
	start := time.Now()
	if err := s.pool.Ping(ctx); err != nil {
		return info, err
	}
	info.Ping = time.Since(start)

	st := s.pool.Stat()
	info.Pool = Pool{
		Total: st.TotalConns(), Idle: st.IdleConns(), InUse: st.AcquiredConns(), Max: st.MaxConns(),
		Acquires: st.AcquireCount(), WaitedAcquires: st.EmptyAcquireCount(), CanceledAcquires: st.CanceledAcquireCount(),
		AcquireTime: st.AcquireDuration(),
	}
	err := s.pool.QueryRow(ctx, `SELECT current_setting('server_version'), pg_database_size(current_database()),
		(SELECT coalesce(max(version), 0) FROM schema_migrations)`).Scan(&info.Version, &info.Size, &info.Migration)
	if err != nil {
		return info, err
	}
	// to_regclass follows search_path, as the queries do.
	rows, err := s.pool.Query(ctx, `SELECT c.relname, greatest(c.reltuples, 0)::bigint, pg_total_relation_size(c.oid)
		FROM pg_class c
		WHERE c.oid = ANY (ARRAY[to_regclass('links'), to_regclass('items'), to_regclass('plays'), to_regclass('guild_users')])
		ORDER BY c.relname`)
	if err != nil {
		return info, err
	}
	info.Tables, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Table, error) {
		var t Table
		return t, r.Scan(&t.Name, &t.Rows, &t.Bytes)
	})
	return info, err
}

// PruneUnusedItems deletes the names no index counts anymore. plays has no foreign key to items,
// so the delete must not race an index write that counts a name again: it first locks out writes
// to items, then to plays, the order index writers take them in, so it cannot deadlock with them.
// Index writes wait meanwhile; lock_timeout gives up rather than queue behind a long rebuild.
func (s *Store) PruneUnusedItems(ctx context.Context) (int64, error) {
	var n int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for _, stmt := range []string{
			"SET LOCAL lock_timeout = '10s'",
			"LOCK TABLE items IN SHARE ROW EXCLUSIVE MODE",
			"LOCK TABLE plays IN SHARE MODE",
		} {
			if _, err := tx.Exec(ctx, stmt); err != nil {
				return err
			}
		}
		var err error
		n, err = s.WithTx(tx).PruneItems(ctx)
		return err
	})
	return n, err
}

// Analyze refreshes the planner's statistics, and with them the row estimates of Info.
func (s *Store) Analyze(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, "ANALYZE links, items, plays, guild_users")
	return err
}
