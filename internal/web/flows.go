package web

import (
	"errors"
	"net/http"
	"net/url"

	fmtracker "github.com/fmtracker/libgo"
)

// Device flow: the user types (or follows a link with) the code an app showed them.

func (s *Server) devicePage(w http.ResponseWriter, r *http.Request, code string) page {
	return page{
		Step: "login", Title: "Connect an app", Lead: "Enter the code the app showed you, then sign in to FmTracker.",
		Action: "/oauth/device", CSRF: s.csrf(w, r), AskCode: true, UserCode: code,
	}
}

func (s *Server) deviceGet(w http.ResponseWriter, r *http.Request) {
	code := normalizeCode(r.URL.Query().Get("user_code"))
	p := s.devicePage(w, r, code)
	session := hexCookie(r, sessionCookie)
	if session == "" || code == "" {
		s.render(w, http.StatusOK, p)
		return
	}
	ctx := s.ctx(r)
	me, err := s.API.WithToken(session).Me(ctx)
	if err != nil {
		if !signedOut(err) {
			p.Error = failureText(err)
		}
		s.render(w, http.StatusOK, p)
		return
	}
	approval, err := s.API.WithToken(session).DeviceRequest(ctx, code)
	if err != nil {
		if errors.Is(err, fmtracker.ErrNotFound) {
			p.Error = "That code is wrong or has expired. Check it, or get a new one from the app."
		} else {
			p.Error = failureText(err)
		}
		p.Username = me.Username
		s.render(w, http.StatusOK, p)
		return
	}
	s.render(w, http.StatusOK, page{
		Step: "review", Title: "Connect " + approval.Name + "?", Action: "/oauth/device", CSRF: p.CSRF,
		Username: me.Username, AppName: approval.Name, AppOwner: approval.Owner, Initial: initial(approval.Name),
		Scopes: describeScopes(approval.Scopes), Hidden: []field{{"user_code", code}},
	})
}

func (s *Server) devicePost(w http.ResponseWriter, r *http.Request) {
	if !s.parseForm(w, r) {
		return
	}
	code := normalizeCode(r.PostFormValue("user_code"))
	back := "/oauth/device?" + url.Values{"user_code": {code}}.Encode()
	switch r.PostFormValue("action") {
	case "login":
		if s.signIn(w, r, s.devicePage(w, r, code)) {
			http.Redirect(w, r, back, http.StatusSeeOther)
		}
	case "approve", "deny":
		session := hexCookie(r, sessionCookie)
		if session == "" {
			http.Redirect(w, r, back, http.StatusSeeOther)
			return
		}
		approve := r.PostFormValue("action") == "approve"
		err := s.API.WithToken(session).DecideDevice(s.ctx(r), code, approve)
		if signedOut(err) {
			http.Redirect(w, r, back, http.StatusSeeOther)
			return
		}
		s.endSession(w, r, session)
		switch {
		case errors.Is(err, fmtracker.ErrNotFound):
			s.render(w, http.StatusGone, done(false, "Code expired", "Get a new code from the app and try again."))
		case err != nil:
			s.render(w, http.StatusBadGateway, done(false, "Something went wrong", failureText(err)))
		case approve:
			s.render(w, http.StatusOK, done(true, "Connected", "You can close this tab. The app finishes signing in within a few seconds."))
		default:
			s.render(w, http.StatusOK, done(false, "Request denied", "Nothing was shared. You can close this tab."))
		}
	default:
		http.Redirect(w, r, back, http.StatusSeeOther)
	}
}

// Authorization code flow: femme's /oauth/authorize checked the request and sent the browser here.

func authParams(v url.Values) fmtracker.AuthorizationRequest {
	return fmtracker.AuthorizationRequest{
		ClientID: v.Get("client_id"), RedirectURI: v.Get("redirect_uri"), Scopes: parseScopes(v.Get("scope")),
		State: v.Get("state"), CodeChallenge: v.Get("code_challenge"),
	}
}

func authHidden(d fmtracker.AuthorizationRequest) []field {
	return []field{
		{"client_id", d.ClientID}, {"redirect_uri", d.RedirectURI}, {"scope", d.Scopes.String()},
		{"state", d.State}, {"code_challenge", d.CodeChallenge},
	}
}

func authQuery(d fmtracker.AuthorizationRequest) string {
	v := url.Values{}
	for _, f := range authHidden(d) {
		if f.Value != "" {
			v.Set(f.Name, f.Value)
		}
	}
	return "/oauth/authorize?" + v.Encode()
}

func (s *Server) authorizeGet(w http.ResponseWriter, r *http.Request) {
	d := authParams(r.URL.Query())
	if d.ClientID == "" || d.RedirectURI == "" || d.CodeChallenge == "" {
		s.render(w, http.StatusBadRequest, done(false, "Invalid sign-in link", "Start signing in from the app again."))
		return
	}
	ctx := s.ctx(r)
	app, err := s.API.App(ctx, d.ClientID)
	if err != nil {
		if errors.Is(err, fmtracker.ErrNotFound) {
			s.render(w, http.StatusNotFound, done(false, "Unknown app", "This app is not registered with FmTracker."))
		} else {
			s.render(w, http.StatusBadGateway, done(false, "Something went wrong", failureText(err)))
		}
		return
	}
	p := page{
		Step: "login", Title: "Sign in to continue to " + app.Name, Lead: "Sign in to FmTracker to review what " + app.Name + " is asking for.",
		Action: "/oauth/authorize", CSRF: s.csrf(w, r), Hidden: authHidden(d),
	}
	session := hexCookie(r, sessionCookie)
	if session == "" {
		s.render(w, http.StatusOK, p)
		return
	}
	me, err := s.API.WithToken(session).Me(ctx)
	if err != nil {
		if !signedOut(err) {
			p.Error = failureText(err)
		}
		s.render(w, http.StatusOK, p)
		return
	}
	s.render(w, http.StatusOK, page{
		Step: "review", Title: "Allow " + app.Name + "?", Action: "/oauth/authorize", CSRF: p.CSRF,
		Username: me.Username, AppName: app.Name, AppOwner: app.Owner, Initial: initial(app.Name),
		Scopes: describeScopes(d.Scopes), ReturnTo: returnTo(d.RedirectURI), Hidden: authHidden(d),
	})
}

func (s *Server) authorizePost(w http.ResponseWriter, r *http.Request) {
	if !s.parseForm(w, r) {
		return
	}
	d := authParams(r.PostForm)
	back := authQuery(d)
	switch r.PostFormValue("action") {
	case "login":
		p := page{
			Step: "login", Title: "Sign in", Lead: "Sign in to FmTracker to continue.",
			Action: "/oauth/authorize", CSRF: s.csrf(w, r), Hidden: authHidden(d),
		}
		if s.signIn(w, r, p) {
			http.Redirect(w, r, back, http.StatusSeeOther)
		}
	case "approve", "deny":
		session := hexCookie(r, sessionCookie)
		if session == "" {
			http.Redirect(w, r, back, http.StatusSeeOther)
			return
		}
		redirectTo, err := s.API.WithToken(session).DecideAuthorization(s.ctx(r), d, r.PostFormValue("action") == "approve")
		if signedOut(err) {
			http.Redirect(w, r, back, http.StatusSeeOther)
			return
		}
		s.endSession(w, r, session)
		if err != nil {
			s.render(w, http.StatusBadRequest, done(false, "Could not continue", failureText(err)))
			return
		}
		// femme builds this from the app's registered redirect URI.
		http.Redirect(w, r, redirectTo, http.StatusSeeOther)
	default:
		http.Redirect(w, r, back, http.StatusSeeOther)
	}
}

func parseScopes(text string) fmtracker.Scopes {
	var s fmtracker.Scopes
	_ = s.UnmarshalText([]byte(text)) // never fails
	return s
}
