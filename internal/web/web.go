// Package web is the femme "website" for a self-hosted femme: the consent pages femme sends
// browsers to when its FEMME_WEB_URL points at ahorn. /oauth/device serves the device flow
// (ahorn's own /login, and any other app's), /oauth/authorize the authorization code flow.
// A femme with a real website does not need this; ahorn then only uses the device flow.
//
// It is stateless, so any number of ahorn processes can serve it: the femme session lives in an
// HttpOnly cookie for the few minutes between signing in and deciding, and is logged out after.
package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"errors"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	fmtracker "github.com/fmtracker/libgo"
)

const (
	sessionCookie = "ahorn_session"
	csrfCookie    = "ahorn_csrf"
	sessionMaxAge = 15 * time.Minute
	maxFormBytes  = 16 << 10
)

//go:embed page.html
var pageHTML string

var pageTmpl = template.Must(template.New("page").Parse(pageHTML))

type Server struct {
	// API must not carry a token: each request uses the visitor's session. Give it an HTTP client
	// whose transport is wrapped with [ForwardClientIP].
	API *fmtracker.Client
	Log *slog.Logger
	// TrustProxy takes the visitor's address and scheme from X-Forwarded-For and
	// X-Forwarded-Proto. Only enable it behind a reverse proxy that sets them.
	TrustProxy bool
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /oauth/device", s.deviceGet)
	mux.HandleFunc("POST /oauth/device", s.devicePost)
	mux.HandleFunc("GET /oauth/authorize", s.authorizeGet)
	mux.HandleFunc("POST /oauth/authorize", s.authorizePost)
	return securityHeaders(mux)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		// No form-action: approving redirects to the app's own redirect URI.
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

type field struct{ Name, Value string }

type page struct {
	Step                                 string // login, review or done
	Title, Lead, Error                   string
	Action, CSRF                         string
	AskCode                              bool
	UserCode, Username                   string
	AppName, AppOwner, Initial, ReturnTo string
	Scopes                               []string
	Hidden                               []field
	OK                                   bool
}

func (s *Server) render(w http.ResponseWriter, status int, p page) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := pageTmpl.Execute(w, p); err != nil {
		s.Log.Error("render page", "err", err)
	}
}

func done(ok bool, title, lead string) page {
	return page{Step: "done", OK: ok, Title: title, Lead: lead}
}

// Requests and cookies.

func (s *Server) clientIP(r *http.Request) string {
	if s.TrustProxy {
		if list := r.Header.Get("X-Forwarded-For"); list != "" {
			parts := strings.Split(list, ",")
			if ip := strings.TrimSpace(parts[len(parts)-1]); ip != "" {
				return ip
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

type clientIPKey struct{}

// ctx is the request's context, marked with the visitor's address for [ForwardClientIP].
func (s *Server) ctx(r *http.Request) context.Context {
	return context.WithValue(r.Context(), clientIPKey{}, s.clientIP(r))
}

// ForwardClientIP wraps the transport of the femme client the pages use. femme counts login
// attempts per address, and every request from these pages comes from ahorn's; this passes on the
// visitor's address as X-Forwarded-For, which femme reads with FEMME_TRUST_PROXY=1. Requests
// without one, such as the bot's, go through unchanged.
func ForwardClientIP(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return roundTripper(func(req *http.Request) (*http.Response, error) {
		if ip, _ := req.Context().Value(clientIPKey{}).(string); ip != "" {
			req = req.Clone(req.Context())
			req.Header.Set("X-Forwarded-For", ip)
		}
		return base.RoundTrip(req)
	})
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func (s *Server) secure(r *http.Request) bool {
	return r.TLS != nil || (s.TrustProxy && r.Header.Get("X-Forwarded-Proto") == "https")
}

func (s *Server) setCookie(w http.ResponseWriter, r *http.Request, name, value string, maxAge time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/oauth", MaxAge: int(maxAge.Seconds()),
		HttpOnly: true, Secure: s.secure(r), SameSite: http.SameSiteStrictMode,
	})
}

func hexCookie(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil || len(c.Value) != 32 {
		return ""
	}
	if _, err := hex.DecodeString(c.Value); err != nil {
		return ""
	}
	return c.Value
}

func randomHex() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// csrf is the double-submit token: a cookie the page echoes in every form.
func (s *Server) csrf(w http.ResponseWriter, r *http.Request) string {
	if t := hexCookie(r, csrfCookie); t != "" {
		return t
	}
	t := randomHex()
	s.setCookie(w, r, csrfCookie, t, 24*time.Hour)
	return t
}

func checkCSRF(r *http.Request) bool {
	want := hexCookie(r, csrfCookie)
	got := r.PostFormValue("csrf")
	return want != "" && subtle.ConstantTimeCompare([]byte(want), []byte(got)) == 1
}

func (s *Server) parseForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		s.render(w, http.StatusBadRequest, done(false, "Something went wrong", "The form could not be read. Go back and try again."))
		return false
	}
	if !checkCSRF(r) {
		s.render(w, http.StatusForbidden, done(false, "Page expired", "Go back, reload the page and try again."))
		return false
	}
	return true
}

// signIn handles the login form: a femme session goes into a short-lived cookie.
// It returns false after rendering the form again with the error.
func (s *Server) signIn(w http.ResponseWriter, r *http.Request, p page) bool {
	username := strings.TrimSpace(r.PostFormValue("username"))
	session, err := s.API.Login(s.ctx(r), username, r.PostFormValue("password"))
	if err != nil {
		p.Username = username
		status := http.StatusUnauthorized
		switch {
		case errors.Is(err, fmtracker.ErrRateLimited):
			p.Error, status = "Too many attempts. Wait a few minutes and try again.", http.StatusTooManyRequests
		case errors.Is(err, fmtracker.ErrUnauthorized), errors.Is(err, fmtracker.ErrInvalidRequest):
			p.Error = "Wrong username or password."
		default:
			s.Log.Warn("femme login failed", "err", err)
			p.Error, status = "FmTracker is unreachable. Try again in a moment.", http.StatusBadGateway
		}
		s.render(w, status, p)
		return false
	}
	s.setCookie(w, r, sessionCookie, session.Token, sessionMaxAge)
	return true
}

// endSession logs the femme session out once a decision is made; it is not needed anymore.
func (s *Server) endSession(w http.ResponseWriter, r *http.Request, session string) {
	if err := s.API.WithToken(session).Logout(s.ctx(r)); err != nil {
		s.Log.Warn("femme logout failed", "err", err)
	}
	s.setCookie(w, r, sessionCookie, "", -time.Second)
}

func failureText(err error) string {
	var apiErr *fmtracker.Error
	switch {
	case errors.Is(err, fmtracker.ErrRateLimited):
		return "Too many attempts. Wait a few minutes and try again."
	case errors.As(err, &apiErr) && apiErr.StatusCode < 500 && apiErr.Message != "":
		return upperFirst(apiErr.Message) + "."
	default:
		return "FmTracker is unreachable. Try again in a moment."
	}
}

// signedOut is a session femme no longer knows: sign in again.
func signedOut(err error) bool {
	return errors.Is(err, fmtracker.ErrUnauthorized) || errors.Is(err, fmtracker.ErrForbidden)
}

// Presentation.

var scopeText = map[fmtracker.Scope]string{
	fmtracker.ScopeScrobble:    "Add plays and set what you're listening to",
	fmtracker.ScopeReadPrivate: "Read your plays and stats, even if your profile is private",
}

func describeScopes(scopes fmtracker.Scopes) []string {
	out := []string{"See your username and public profile"}
	for _, s := range scopes {
		if text, ok := scopeText[s]; ok {
			out = append(out, text)
		} else {
			out = append(out, string(s))
		}
	}
	return out
}

func initial(name string) string {
	r, _ := utf8.DecodeRuneInString(name)
	if r == utf8.RuneError {
		return "?"
	}
	return string(unicode.ToUpper(r))
}

func upperFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
}

// normalizeCode keeps the letters of a typed code and shows it the way femme prints it.
func normalizeCode(s string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		if r >= 'A' && r <= 'Z' {
			b.WriteRune(r)
		}
		if b.Len() == 16 {
			break
		}
	}
	code := b.String()
	if len(code) == 8 {
		return code[:4] + "-" + code[4:]
	}
	return code
}

// returnTo is the host (or app scheme) a redirect URI leads to, for the consent page.
func returnTo(redirectURI string) string {
	u, err := url.Parse(redirectURI)
	if err != nil {
		return ""
	}
	if u.Host != "" {
		return u.Host
	}
	return u.Scheme
}
