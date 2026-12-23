package bot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"

	"github.com/elisiei/ahorn/internal/femme"
	"github.com/elisiei/ahorn/internal/store"
)

func TestRegisterRoutes(t *testing.T) {
	b := &Bot{}
	b.Register(handler.New())
}

func fakeFemme(t *testing.T, placeholder bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/art/albums/11":
			if placeholder {
				w.Header().Set("Content-Type", "image/svg+xml")
				w.Header().Set("X-Art-Source", "placeholder")
				_, _ = w.Write([]byte("<svg/>"))
			} else {
				w.Header().Set("Content-Type", "image/png")
				w.Header().Set("X-Art-Source", "liebe")
				_, _ = w.Write([]byte{0x89, 'P', 'N', 'G'})
			}
		case "/v1/users/alice/scrobbles":
			before := r.URL.Query().Get("before")
			if before == "" {
				_, _ = w.Write([]byte(`{"scrobbles":[{"id":1,"listened_at":1700000100,"artist":{"id":7,"name":"Architects"},"track":{"id":9,"title":"Seeing Red"},"album":{"id":11,"title":"The Sky"},"source":"native"}],"next":"1700000100_1"}`))
			} else if before == "1700000100_1" {
				_, _ = w.Write([]byte(`{"scrobbles":[{"id":2,"listened_at":1700000000,"artist":{"id":8,"name":"Gojira"},"track":{"id":10,"title":"Stranded"},"source":"native"}],"next":null}`))
			} else {
				http.Error(w, "bad cursor", http.StatusBadRequest)
			}
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestNowPlayingRendering(t *testing.T) {
	for _, tc := range []struct {
		name        string
		placeholder bool
		wantCover   bool
	}{
		{"with cover", false, true},
		{"placeholder art", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := fakeFemme(t, tc.placeholder)
			defer srv.Close()
			q, err := store.Open(context.Background(), ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			b := &Bot{API: femme.New(srv.URL), Store: q}
			profile := femme.Profile{
				Username: "alice",
				NowPlaying: &femme.NowPlaying{
					Artist:    femme.Named{ID: 7, Name: "Architects"},
					Track:     femme.Titled{ID: 9, Title: "Seeing Red"},
					Album:     &femme.Titled{ID: 11, Title: "The Sky"},
					StartedAt: 1_700_000_000,
				},
			}
			view := b.nowPlayingView(context.Background(), profile)
			msg := renderNowPlaying(view)
			if msg.Flags != discord.MessageFlagIsComponentsV2 {
				t.Fatalf("flags = %v", msg.Flags)
			}
			if got := len(msg.Files) > 0; got != tc.wantCover {
				t.Fatalf("has cover file = %v, want %v", got, tc.wantCover)
			}
			body, err := json.Marshal(msg)
			if err != nil {
				t.Fatal(err)
			}
			jsonStr := strings.NewReplacer(`\u003c`, "<", `\u003e`, ">").Replace(string(body))
			for _, want := range []string{"Now playing · alice", "Seeing Red", "Architects", "The Sky"} {
				if !strings.Contains(jsonStr, want) {
					t.Errorf("rendered message missing %q", want)
				}
			}
			for _, clutter := range []string{"Genres", "Track plays", "Listeners", "Total plays", "Started", "Length", "Client"} {
				if strings.Contains(jsonStr, clutter) {
					t.Errorf("rendered message still has %q", clutter)
				}
			}
			if tc.wantCover {
				wantRef := "attachment://cover" + view.CoverExt
				if !strings.Contains(jsonStr, wantRef) || !strings.Contains(jsonStr, `"type":11`) {
					t.Errorf("missing thumbnail reference %q or thumbnail component", wantRef)
				}
			} else if strings.Contains(jsonStr, "attachment://") {
				t.Error("placeholder art should not produce an attachment reference")
			}
		})
	}
}

func TestRecentTracksPaginationAndRendering(t *testing.T) {
	srv := fakeFemme(t, false)
	defer srv.Close()
	b := &Bot{API: femme.New(srv.URL)}
	scrobbles, err := b.recentTracks(context.Background(), store.Link{FmUsername: "alice", SessionToken: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	if len(scrobbles) != 2 || scrobbles[0].Track.Title != "Seeing Red" || scrobbles[1].Track.Title != "Stranded" {
		t.Fatalf("scrobbles = %+v", scrobbles)
	}
	update := renderRecent(scrobbles)
	if update.Flags == nil || *update.Flags != discord.MessageFlagIsComponentsV2 || update.Components == nil {
		t.Fatalf("not a components v2 update: %+v", update)
	}
	body, err := json.Marshal(update)
	if err != nil {
		t.Fatal(err)
	}
	jsonStr := strings.NewReplacer(`\u003c`, "<", `\u003e`, ">").Replace(string(body))
	for _, want := range []string{"Recent tracks", "<t:1700000100:t> Architects — Seeing Red", "The Sky", "<t:1700000000:t> Gojira — Stranded"} {
		if !strings.Contains(jsonStr, want) {
			t.Errorf("rendered recent missing %q", want)
		}
	}
	empty, err := json.Marshal(renderRecent(nil))
	if err != nil || !strings.Contains(string(empty), "No recent tracks yet.") {
		t.Fatalf("empty recent = %s, %v", empty, err)
	}
}

func TestRecentTracksRespectsDiscordLimit(t *testing.T) {
	var scrobbles []femme.Scrobble
	for i := range 300 {
		scrobbles = append(scrobbles, femme.Scrobble{
			ListenedAt: int64(1700000000 - i),
			Artist:     femme.Named{Name: "Artist"},
			Track:      femme.Titled{Title: fmt.Sprintf("Track %d", i)},
		})
	}
	update := renderRecent(scrobbles)
	components := *update.Components
	body, err := json.Marshal(components)
	if err != nil {
		t.Fatal(err)
	}
	var parsed []struct {
		Components []struct {
			Content string `json:"content"`
		} `json:"components"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatal(err)
	}
	content := parsed[0].Components[1].Content
	if len(content) > maxRecentText {
		t.Fatalf("content length = %d > %d", len(content), maxRecentText)
	}
	if strings.Count(content, "\n") != len(strings.Split(strings.TrimSpace(content), "\n"))-1 {
		t.Fatal("unexpected newline count")
	}
}

func TestRecentTracksStopsPagingAtTextLimit(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		entries := make([]femme.Scrobble, 200)
		for i := range entries {
			entries[i] = femme.Scrobble{
				ListenedAt: int64(1700000000 - i),
				Artist:     femme.Named{Name: "Artist"},
				Track:      femme.Titled{Title: fmt.Sprintf("Track %d", i)},
			}
		}
		next := "1700000000_1"
		_ = json.NewEncoder(w).Encode(femme.History{Scrobbles: entries, Next: &next})
	}))
	defer srv.Close()

	b := &Bot{API: femme.New(srv.URL)}
	scrobbles, err := b.recentTracks(context.Background(), store.Link{FmUsername: "alice", SessionToken: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	if requests != 1 {
		t.Fatalf("history requests = %d, want 1", requests)
	}
	if len(scrobbles) >= 200 {
		t.Fatalf("fetched %d scrobbles, expected cutoff", len(scrobbles))
	}
}

func TestAPIErrorUnlinksOnUnauthorized(t *testing.T) {
	ctx := context.Background()
	q, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := q.UpsertLink(ctx, store.UpsertLinkParams{DiscordUserID: "123", FmUsername: "alice", SessionToken: "tok"}); err != nil {
		t.Fatal(err)
	}
	b := &Bot{Store: q}
	if err := b.apiError(ctx, "123", &femme.APIError{Status: http.StatusUnauthorized}); !errors.Is(err, errExpired) {
		t.Fatalf("401 error = %v, want errExpired", err)
	}
	if _, err := q.GetLink(ctx, "123"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("link after 401 = %v, want sql.ErrNoRows", err)
	}
	if err := q.UpsertLink(ctx, store.UpsertLinkParams{DiscordUserID: "123", FmUsername: "alice", SessionToken: "tok"}); err != nil {
		t.Fatal(err)
	}
	if err := b.apiError(ctx, "123", &femme.APIError{Status: http.StatusInternalServerError}); !errors.Is(err, errBadSession) {
		t.Fatalf("500 error = %v, want errBadSession", err)
	}
	if _, err := q.GetLink(ctx, "123"); err != nil {
		t.Fatalf("link after 500 = %v", err)
	}
}
