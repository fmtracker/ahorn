package femme

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/login":
			var creds map[string]string
			if err := json.NewDecoder(r.Body).Decode(&creds); err != nil {
				t.Error(err)
			}
			if creds["username"] == "bad" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"code":"unauthorized","message":"wrong username or password"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"token":"sess-1","user":{"username":"alice","is_private":false,"created_at":1}}`))
		case "/v1/auth/logout":
			if r.Header.Get("Authorization") != "Bearer sess-1" {
				t.Errorf("logout auth = %q", r.Header.Get("Authorization"))
			}
			w.WriteHeader(http.StatusNoContent)
		case "/v1/users/alice":
			if r.Header.Get("Authorization") != "Bearer sess-1" {
				t.Errorf("profile auth = %q", r.Header.Get("Authorization"))
			}
			_, _ = w.Write([]byte(`{"username":"alice","created_at":1,"plays":42,"listening_ms":60000,"unknown_duration_plays":0,"now_playing":{"artist":{"id":7,"name":"Architects"},"track":{"id":9,"title":"Seeing Red"},"album":{"id":11,"title":"The Sky"},"client":"mpd","started_at":1700000000}}`))
		case "/v1/art/albums/11":
			if r.URL.Query().Get("size") != "medium" {
				t.Errorf("art size = %q", r.URL.Query().Get("size"))
			}
			w.Header().Set("Content-Type", "image/jpeg")
			w.Header().Set("X-Art-Source", "liebe")
			_, _ = w.Write([]byte{0xff, 0xd8, 0xff, 0x00})
		case "/v1/art/artists/7":
			w.Header().Set("Content-Type", "image/svg+xml")
			w.Header().Set("X-Art-Source", "placeholder")
			_, _ = w.Write([]byte("<svg/>"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := New(srv.URL)
	ctx := context.Background()

	session, err := c.Login(ctx, "alice", "secret123")
	if err != nil || session.Token != "sess-1" || session.User.Username != "alice" {
		t.Fatalf("Login = %+v, %v", session, err)
	}
	if err := c.Logout(ctx, session.Token); err != nil {
		t.Fatalf("Logout = %v", err)
	}
	_, err = c.Login(ctx, "bad", "secret123")
	var apiErr *APIError
	if !asAPIError(err, &apiErr) || apiErr.Status != 401 || apiErr.Message != "wrong username or password" {
		t.Fatalf("bad login error = %v", err)
	}
	profile, err := c.Profile(ctx, session.Token, "alice")
	if err != nil || profile.NowPlaying == nil || profile.NowPlaying.Track.Title != "Seeing Red" {
		t.Fatalf("Profile = %+v, %v", profile, err)
	}
	ext, data, err := c.Art(ctx, "albums", 11)
	if err != nil || ext != ".jpg" || len(data) != 4 {
		t.Fatalf("Art = %q %v, %v", ext, data, err)
	}
	ext, data, err = c.Art(ctx, "artists", 7)
	if err != nil || ext != "" || data != nil {
		t.Fatalf("placeholder Art = %q %v, %v", ext, data, err)
	}
}

func asAPIError(err error, target **APIError) bool {
	if e, ok := err.(*APIError); ok {
		*target = e
		return true
	}
	return false
}
