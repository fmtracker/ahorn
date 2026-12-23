package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestLinkLifecycle(t *testing.T) {
	ctx := context.Background()
	q, err := Open(ctx, filepath.Join(t.TempDir(), "ahorn.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.GetLink(ctx, "123"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("GetLink missing = %v", err)
	}
	params := UpsertLinkParams{DiscordUserID: "123", FmUsername: "alice", SessionToken: "tok", CreatedAt: 1}
	if err := q.UpsertLink(ctx, params); err != nil {
		t.Fatal(err)
	}
	params.SessionToken = "tok2"
	if err := q.UpsertLink(ctx, params); err != nil {
		t.Fatal(err)
	}
	link, err := q.GetLink(ctx, "123")
	if err != nil || link.SessionToken != "tok2" || link.FmUsername != "alice" {
		t.Fatalf("GetLink = %+v, %v", link, err)
	}
	if err := q.DeleteLink(ctx, "123"); err != nil {
		t.Fatal(err)
	}
	if _, err := q.GetLink(ctx, "123"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("GetLink after delete = %v", err)
	}
}
