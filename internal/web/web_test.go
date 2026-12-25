package web

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	fmtracker "github.com/fmtracker/libgo"
)

const session = "0123456789abcdef0123456789abcdef"

type fakeFemme struct {
	t        *testing.T
	mu       sync.Mutex
	forwards []string
	decided  map[string]any
	logouts  int
}

func (f *fakeFemme) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	authed := r.Header.Get("Authorization") == "Bearer "+session
	switch r.URL.Path {
	case "/v1/auth/login":
		f.forwards = append(f.forwards, r.Header.Get("X-Forwarded-For"))
		var creds map[string]string
		_ = json.NewDecoder(r.Body).Decode(&creds)
		if creds["password"] != "right" {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"error":{"code":"unauthorized","message":"wrong username or password"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"token":"` + session + `","user":{"username":"elisiei","is_private":false,"created_at":1}}`))
	case "/v1/auth/logout":
		f.logouts++
		w.WriteHeader(204)
	case "/v1/me":
		if !authed {
			w.WriteHeader(401)
			return
		}
		_, _ = w.Write([]byte(`{"username":"elisiei","is_private":false,"created_at":1}`))
	case "/v1/me/oauth/device/BCDF-GHJK":
		_, _ = w.Write([]byte(`{"name":"ahorn","owner":"elisiei","scope":"read:private"}`))
	case "/v1/me/oauth/device":
		_ = json.NewDecoder(r.Body).Decode(&f.decided)
		w.WriteHeader(204)
	case "/v1/apps/c1":
		_, _ = w.Write([]byte(`{"name":"<script>x</script>","owner":"dev"}`))
	case "/v1/me/oauth/authorize":
		_ = json.NewDecoder(r.Body).Decode(&f.decided)
		_, _ = w.Write([]byte(`{"redirect_to":"https://app.example/cb?code=abc&state=s1"}`))
	default:
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"no such code"}}`))
	}
}

func setup(t *testing.T) (*fakeFemme, *httptest.Server, *http.Client) {
	fake := &fakeFemme{t: t}
	api := httptest.NewServer(fake)
	t.Cleanup(api.Close)
	femme, err := fmtracker.NewClient(api.URL, fmtracker.WithAPIKey("c0"), fmtracker.WithHTTPClient(&http.Client{Transport: ForwardClientIP(nil)}))
	if err != nil {
		t.Fatal(err)
	}
	site := httptest.NewServer((&Server{API: femme, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}).Handler())
	t.Cleanup(site.Close)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, CheckRedirect: func(req *http.Request, _ []*http.Request) error {
		if req.URL.Host != strings.TrimPrefix(site.URL, "http://") {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	return fake, site, client
}

var csrfRe = regexp.MustCompile(`name="csrf" value="([0-9a-f]{32})"`)

func get(t *testing.T, c *http.Client, u string) (int, string) {
	t.Helper()
	res, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

func post(t *testing.T, c *http.Client, u string, form url.Values) (*http.Response, string) {
	t.Helper()
	res, err := c.PostForm(u, form)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res, string(body)
}

func csrfOf(t *testing.T, body string) string {
	t.Helper()
	m := csrfRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no csrf field in %s", body)
	}
	return m[1]
}

func TestDeviceFlow(t *testing.T) {
	fake, site, c := setup(t)

	status, body := get(t, c, site.URL+"/oauth/device?user_code=bcdf-ghjk")
	if status != 200 || !strings.Contains(body, `value="BCDF-GHJK"`) || !strings.Contains(body, `type="password"`) {
		t.Fatalf("device page %d: %s", status, body)
	}
	csrf := csrfOf(t, body)

	if res, _ := post(t, c, site.URL+"/oauth/device", url.Values{"action": {"login"}, "user_code": {"BCDF-GHJK"}, "username": {"elisiei"}, "password": {"right"}}); res.StatusCode != 403 {
		t.Fatalf("login without csrf = %d", res.StatusCode)
	}
	form := url.Values{"csrf": {csrf}, "action": {"login"}, "user_code": {"BCDF-GHJK"}, "username": {"elisiei"}}

	form.Set("password", "wrong")
	res, body := post(t, c, site.URL+"/oauth/device", form)
	if res.StatusCode != 401 || !strings.Contains(body, "Wrong username or password") || !strings.Contains(body, `value="elisiei"`) {
		t.Fatalf("wrong password %d: %s", res.StatusCode, body)
	}

	form.Set("password", "right")
	res, body = post(t, c, site.URL+"/oauth/device", form)
	if res.StatusCode != 200 || !strings.Contains(body, "Connect ahorn?") || !strings.Contains(body, "even if your profile is private") || !strings.Contains(body, "elisiei") {
		t.Fatalf("review %d: %s", res.StatusCode, body)
	}
	if res.Header.Get("X-Frame-Options") != "DENY" || !strings.Contains(res.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatal("missing anti-framing headers")
	}

	res, body = post(t, c, site.URL+"/oauth/device", url.Values{"csrf": {csrf}, "action": {"approve"}, "user_code": {"BCDF-GHJK"}})
	if res.StatusCode != 200 || !strings.Contains(body, "Connected") {
		t.Fatalf("approve %d: %s", res.StatusCode, body)
	}
	if fake.decided["user_code"] != "BCDF-GHJK" || fake.decided["approve"] != true {
		t.Fatalf("decision = %v", fake.decided)
	}
	if fake.logouts != 1 {
		t.Fatalf("logouts = %d, want the session ended after deciding", fake.logouts)
	}
	for _, ip := range fake.forwards {
		if ip != "127.0.0.1" {
			t.Fatalf("X-Forwarded-For = %q, want the visitor address", ip)
		}
	}
	// The session cookie is gone: the next visit asks for a password again.
	if _, body := get(t, c, site.URL+"/oauth/device?user_code=BCDF-GHJK"); !strings.Contains(body, `type="password"`) {
		t.Fatal("session survived the decision")
	}
}

func TestDeviceWrongCodeKeepsSession(t *testing.T) {
	_, site, c := setup(t)
	_, body := get(t, c, site.URL+"/oauth/device")
	csrf := csrfOf(t, body)
	res, body := post(t, c, site.URL+"/oauth/device", url.Values{"csrf": {csrf}, "action": {"login"}, "user_code": {"ZZZZ-ZZZZ"}, "username": {"elisiei"}, "password": {"right"}})
	if res.StatusCode != 200 || !strings.Contains(body, "wrong or has expired") {
		t.Fatalf("wrong code %d: %s", res.StatusCode, body)
	}
}

func TestAuthorizeFlow(t *testing.T) {
	fake, site, c := setup(t)
	q := url.Values{"client_id": {"c1"}, "redirect_uri": {"https://app.example/cb"}, "scope": {"scrobble"}, "state": {"s1"}, "code_challenge": {strings.Repeat("a", 43)}}

	status, body := get(t, c, site.URL+"/oauth/authorize?"+q.Encode())
	if status != 200 || strings.Contains(body, "<script>x") || !strings.Contains(body, "&lt;script&gt;") {
		t.Fatalf("authorize page must escape the app name (%d): %s", status, body)
	}
	form := url.Values{"csrf": {csrfOf(t, body)}, "action": {"login"}, "username": {"elisiei"}, "password": {"right"}}
	for k, v := range q {
		form[k] = v
	}
	res, body := post(t, c, site.URL+"/oauth/authorize", form)
	if res.StatusCode != 200 || !strings.Contains(body, "app.example") || !strings.Contains(body, "Add plays") {
		t.Fatalf("review %d: %s", res.StatusCode, body)
	}

	form.Set("action", "approve")
	res, _ = post(t, c, site.URL+"/oauth/authorize", form)
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "https://app.example/cb?code=abc&state=s1" {
		t.Fatalf("approve = %d %q", res.StatusCode, res.Header.Get("Location"))
	}
	if fake.decided["client_id"] != "c1" || fake.decided["state"] != "s1" || fake.decided["approve"] != true || fake.decided["code_challenge"] != strings.Repeat("a", 43) {
		t.Fatalf("decision = %v", fake.decided)
	}

	if status, _ := get(t, c, site.URL+"/oauth/authorize?client_id=c1"); status != 400 {
		t.Fatalf("incomplete request = %d", status)
	}
}

func TestHelpers(t *testing.T) {
	if got := normalizeCode(" bcdf ghjk "); got != "BCDF-GHJK" {
		t.Fatalf("normalizeCode = %q", got)
	}
	if got := returnTo("com.example.app:/cb"); got != "com.example.app" {
		t.Fatalf("returnTo scheme = %q", got)
	}
	trusted := &Server{TrustProxy: true}
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("X-Forwarded-For", "203.0.113.9, 198.51.100.7")
	if trusted.clientIP(r) != "198.51.100.7" || (&Server{}).clientIP(r) != "192.0.2.1" {
		t.Fatalf("clientIP trusted=%q untrusted=%q", trusted.clientIP(r), (&Server{}).clientIP(r))
	}
}
