package femme

// NOTE: I SHOULD MOVE THIS TO A PUBLISHED SDK BUT
// I'M TOO LAZY OKKKKKKKKKK WIP

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type Named struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type Titled struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
}

type NowPlaying struct {
	Artist    Named   `json:"artist"`
	Track     Titled  `json:"track"`
	Album     *Titled `json:"album"`
	Client    *string `json:"client"`
	StartedAt int64   `json:"started_at"`
}

type Profile struct {
	Username            string      `json:"username"`
	CreatedAt           int64       `json:"created_at"`
	Plays               int         `json:"plays"`
	ListeningMS         int64       `json:"listening_ms"`
	UnknownDurationPlay int         `json:"unknown_duration_plays"`
	NowPlaying          *NowPlaying `json:"now_playing"`
}

type Scrobble struct {
	ID         int64   `json:"id"`
	ListenedAt int64   `json:"listened_at"`
	Artist     Named   `json:"artist"`
	Track      Titled  `json:"track"`
	Album      *Titled `json:"album"`
	Client     *string `json:"client"`
	Source     string  `json:"source"`
}

type History struct {
	Scrobbles []Scrobble `json:"scrobbles"`
	Next      *string    `json:"next"`
}

type Session struct {
	Token string `json:"token"`
	User  struct {
		Username string `json:"username"`
	} `json:"user"`
}

type APIError struct {
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("femme %d %s: %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("femme %d", e.Status)
}

type Client struct {
	BaseURL string
	HTTP    *http.Client
}

func New(baseURL string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		HTTP:    &http.Client{Timeout: 20 * time.Second},
	}
}

func (c *Client) do(ctx context.Context, method, path, token string, body any) (*http.Response, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return c.HTTP.Do(req)
}

func decodeJSON(res *http.Response, out any) error {
	defer res.Body.Close()
	if res.StatusCode >= 400 {
		var payload struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(res.Body, 1<<16)).Decode(&payload)
		return &APIError{Status: res.StatusCode, Code: payload.Error.Code, Message: payload.Error.Message}
	}
	return json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(out)
}

func (c *Client) Login(ctx context.Context, username, password string) (Session, error) {
	var session Session
	res, err := c.do(ctx, http.MethodPost, "/v1/auth/login", "", map[string]string{
		"username": username,
		"password": password,
	})
	if err != nil {
		return session, err
	}
	return session, decodeJSON(res, &session)
}

func (c *Client) Logout(ctx context.Context, token string) error {
	res, err := c.do(ctx, http.MethodPost, "/v1/auth/logout", token, nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 400 {
		return &APIError{Status: res.StatusCode}
	}
	return nil
}

func (c *Client) Profile(ctx context.Context, token, username string) (Profile, error) {
	var profile Profile
	res, err := c.do(ctx, http.MethodGet, "/v1/users/"+url.PathEscape(username), token, nil)
	if err != nil {
		return profile, err
	}
	return profile, decodeJSON(res, &profile)
}

func (c *Client) History(ctx context.Context, token, username, before string) (History, error) {
	path := "/v1/users/" + url.PathEscape(username) + "/scrobbles?limit=200"
	if before != "" {
		path += "&before=" + url.QueryEscape(before)
	}
	var history History
	res, err := c.do(ctx, http.MethodGet, path, token, nil)
	if err != nil {
		return history, err
	}
	return history, decodeJSON(res, &history)
}

// Art returns image bytes and a Discord-supported extension, or ("", nil) for the SVG placeholder.
func (c *Client) Art(ctx context.Context, kind string, id int) (string, []byte, error) {
	path := fmt.Sprintf("/v1/art/%s/%d?size=medium", kind, id)
	res, err := c.do(ctx, http.MethodGet, path, "", nil)
	if err != nil {
		return "", nil, err
	}
	defer res.Body.Close()
	if res.StatusCode >= 400 {
		return "", nil, &APIError{Status: res.StatusCode}
	}
	if res.Header.Get("X-Art-Source") == "placeholder" {
		return "", nil, nil
	}
	var ext string
	switch strings.Split(res.Header.Get("Content-Type"), ";")[0] {
	case "image/jpeg":
		ext = ".jpg"
	case "image/png":
		ext = ".png"
	case "image/webp":
		ext = ".webp"
	default:
		return "", nil, nil
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 10<<20))
	if err != nil {
		return "", nil, err
	}
	return ext, data, nil
}
