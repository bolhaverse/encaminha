package main

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"sync"
	"time"

	"gitlab.gutocarvalho.net/open/bolha/encaminha/internal/relnotes"
)

const (
	sessionCookie = "__Host-encaminha"
	stateCookie   = "__Host-encaminha-state"
	sessionTTL    = time.Hour
	stateTTL      = 10 * time.Minute
	maxFormBody   = 16 << 10
	// Turning the forward on or off: at most actionLimit times per account
	// in actionWindow, so a session can't churn the mail server.
	actionLimit  = 10
	actionWindow = 10 * time.Minute
	// Each view of the account page costs an admin API call: at most viewLimit
	// per account in viewWindow, so reloading in a loop can't use up the
	// service token's rate limit.
	viewLimit  = 30
	viewWindow = time.Minute
)

type server struct {
	cfg  config
	tmpl *template.Template
	svc  *service
	now  func() time.Time

	mu      sync.Mutex
	actions map[string][]time.Time
}

func newServer(cfg config, tmpl *template.Template, svc *service) *server {
	return &server{cfg: cfg, tmpl: tmpl, svc: svc, now: time.Now, actions: map[string][]time.Time{}}
}

// session is the signed-in account, kept sealed in the browser.
type session struct {
	AccountID string `json:"a"`
	Acct      string `json:"u"`
	CSRF      string `json:"c"`
	Expires   int64  `json:"e"`
}

// pendingLogin is the round trip to the instance, sealed in a cookie.
type pendingLogin struct {
	State    string `json:"s"`
	Verifier string `json:"v"`
	Expires  int64  `json:"e"`
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprint(w, "User-agent: *\nAllow: /$\nDisallow: /\n")
	})
	assets, err := fs.Sub(assetFS, "assets")
	if err != nil {
		panic(err)
	}
	mux.Handle("GET /assets/", http.StripPrefix("/assets/", http.FileServerFS(assets)))
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /login", s.handleLogin)
	mux.HandleFunc("GET /callback", s.handleCallback)
	mux.HandleFunc("POST /on", s.handleOn)
	mux.HandleFunc("POST /off", s.handleOff)
	mux.HandleFunc("POST /logout", s.handleLogout)
	mux.HandleFunc("GET /release-notes", s.handleNotes)
	mux.Handle("GET /release-notes.json", relnotes.JSONHandler("encaminha", version, releases))
	return securityHeaders(mux)
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.svc.db.pool.Ping(ctx); err != nil {
		http.Error(w, "database", http.StatusServiceUnavailable)
		return
	}
	fmt.Fprintln(w, "ok")
}

const csp = "default-src 'none'; script-src 'self'; connect-src 'self'; style-src 'self'; font-src 'self'; img-src 'self'; " +
	"base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// securityHeaders: same-origin scripts are allowed for the bar the edge
// injects on bolha sites. Nothing inline runs.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", csp)
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=(), interest-cohort=()")
		next.ServeHTTP(w, r)
	})
}

func (s *server) setCookie(w http.ResponseWriter, name, value string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/", MaxAge: int(ttl.Seconds()),
		HttpOnly: true, Secure: true,
		// Lax: the cookies must survive the top-level redirect back from the instance.
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *server) clearCookie(w http.ResponseWriter, name string) {
	s.setCookie(w, name, "", -time.Second)
}

func (s *server) currentSession(r *http.Request) (session, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return session{}, false
	}
	var sess session
	if s.svc.seal.open(sessionCookie, c.Value, &sess) != nil || sess.AccountID == "" || s.now().Unix() > sess.Expires {
		return session{}, false
	}
	return sess, true
}

// --- sign-in ----------------------------------------------------------------

func (s *server) handleLogin(w http.ResponseWriter, r *http.Request) {
	p := pendingLogin{State: randomToken(), Verifier: randomToken(), Expires: s.now().Add(stateTTL).Unix()}
	v, err := s.svc.seal.seal(stateCookie, p)
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, "unavailable")
		return
	}
	s.setCookie(w, stateCookie, v, stateTTL)
	http.Redirect(w, r, s.svc.api.authorizeURL(p.State, p.Verifier), http.StatusFound)
}

func (s *server) handleCallback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	c, err := r.Cookie(stateCookie)
	if err != nil {
		s.renderError(w, r, http.StatusBadRequest, "expired")
		return
	}
	s.clearCookie(w, stateCookie)
	var p pendingLogin
	q := r.URL.Query()
	if s.svc.seal.open(stateCookie, c.Value, &p) != nil || s.now().Unix() > p.Expires || !equal(q.Get("state"), p.State) {
		s.renderError(w, r, http.StatusBadRequest, "expired")
		return
	}
	if q.Get("code") == "" {
		s.renderError(w, r, http.StatusForbidden, "denied")
		return
	}
	token, err := s.svc.api.exchangeCode(ctx, q.Get("code"), p.Verifier)
	if err != nil {
		log.Printf("token exchange: %v", err)
		s.renderError(w, r, http.StatusBadGateway, "instance")
		return
	}
	accountID, err := s.svc.api.whoami(ctx, token)
	// Only the identity was needed: drop the person's token right away.
	if rerr := s.svc.api.revoke(token); rerr != nil {
		log.Printf("revoke: %v", rerr)
	}
	if err != nil {
		log.Printf("verify_credentials: %v", err)
		s.renderError(w, r, http.StatusBadGateway, "instance")
		return
	}
	sess := session{AccountID: accountID, CSRF: randomToken(), Expires: s.now().Add(sessionTTL).Unix()}
	v, err := s.svc.seal.seal(sessionCookie, sess)
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, "unavailable")
		return
	}
	s.setCookie(w, sessionCookie, v, sessionTTL)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// --- pages ------------------------------------------------------------------

type item struct {
	OK     bool
	Label  string
	Detail string
}

type viewData struct {
	T            map[string]string
	Lang         string
	Version      string
	Domain       string
	InstanceHost string
	Instance     string
	Nav          string
	Msg          string
	MsgErr       bool
	Message      string // error page
	Releases     template.HTML
	Rules        []string
	// Signed in.
	Acct       string
	CSRF       string
	St         *status
	Items      []item
	Problem    string
	ActiveLine string
	Legacy     []string
	Confirm    string
}

func (s *server) view(r *http.Request) viewData {
	lang := language(r, s.cfg.lang)
	return viewData{T: strs(lang), Lang: lang, Version: version, Domain: s.cfg.domain,
		InstanceHost: s.cfg.instanceHost, Instance: s.cfg.instance}
}

func (s *server) render(w http.ResponseWriter, name string, status int, v viewData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := s.tmpl.ExecuteTemplate(w, name, v); err != nil {
		log.Printf("render %s: %v", name, err)
	}
}

func (s *server) renderError(w http.ResponseWriter, r *http.Request, status int, key string) {
	v := s.view(r)
	v.Message = v.T["error_"+key]
	s.render(w, "error.html", status, v)
}

// rules are the criteria as the home page lists them, from the configuration.
func (s *server) rules(t map[string]string) []string {
	c := s.cfg.criteria
	var out []string
	if c.MinAgeDays > 0 {
		out = append(out, tr(t, "lbl_age", c.MinAgeDays))
	}
	if c.Avatar {
		out = append(out, tr(t, "lbl_avatar"))
	}
	if c.Bio {
		out = append(out, tr(t, "lbl_bio"))
	}
	if c.MinFields == 1 {
		out = append(out, tr(t, "lbl_fields_one", c.MinFields))
	} else if c.MinFields > 1 {
		out = append(out, tr(t, "lbl_fields", c.MinFields))
	}
	if c.MinFollowers > 0 {
		out = append(out, tr(t, "lbl_followers", c.MinFollowers))
	}
	if c.MinPosts > 0 {
		out = append(out, tr(t, "lbl_posts", c.MinPosts))
	}
	return out
}

func (s *server) items(v viewData, checks []check) []item {
	t := v.T
	var out []item
	missing := func(n int) string {
		if n == 1 {
			return tr(t, "miss_one")
		}
		return tr(t, "miss_many", n)
	}
	for _, c := range checks {
		it := item{OK: c.OK}
		switch c.Key {
		case "age":
			it.Label = tr(t, "lbl_age", c.Need)
			if !c.OK {
				it.Detail = tr(t, "miss_age", c.Need, c.Until.In(s.cfg.location).Format(dateFormat(v.Lang)))
			}
		case "avatar":
			it.Label = tr(t, "lbl_avatar")
			if !c.OK {
				it.Detail = tr(t, "miss_avatar")
			}
		case "bio":
			it.Label = tr(t, "lbl_bio")
			if !c.OK {
				it.Detail = tr(t, "miss_bio")
			}
		case "fields":
			if c.Need == 1 {
				it.Label = tr(t, "lbl_fields_one", c.Need)
			} else {
				it.Label = tr(t, "lbl_fields", c.Need)
			}
		case "followers":
			it.Label = tr(t, "lbl_followers", c.Need)
		case "posts":
			it.Label = tr(t, "lbl_posts", c.Need)
		}
		if !c.OK && c.Missing > 0 {
			it.Detail = missing(c.Missing)
		}
		out = append(out, it)
	}
	return out
}

func (s *server) flash(v *viewData, r *http.Request) {
	m := r.URL.Query().Get("msg")
	key := "msg_" + m
	if m == "" || v.T[key] == "" {
		return
	}
	if m == "instance" {
		v.Msg = tr(v.T, key, s.cfg.instanceHost)
	} else {
		v.Msg = v.T[key]
	}
	v.MsgErr = m != "on" && m != "off" && m != "logged_out"
}

func (s *server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if q := r.URL.Query().Get("lang"); q != "" {
		setLanguage(w, q)
	}
	v := s.view(r)
	s.flash(&v, r)
	v.Rules = s.rules(v.T)
	sess, ok := s.currentSession(r)
	if !ok {
		s.render(w, "index.html", http.StatusOK, v)
		return
	}
	if !s.allow("view", sess.AccountID, viewLimit, viewWindow) {
		s.renderError(w, r, http.StatusTooManyRequests, "unavailable")
		return
	}
	st, err := s.svc.status(r.Context(), sess.AccountID)
	if errors.Is(err, errNoAccount) {
		s.clearCookie(w, sessionCookie)
		s.render(w, "index.html", http.StatusOK, v)
		return
	}
	if err != nil {
		log.Printf("status %s: %v", sess.AccountID, err)
		key := "unavailable"
		var ae *apiError
		if errors.Is(err, errRateLimited) || errors.As(err, &ae) {
			key = "instance"
		}
		s.renderError(w, r, http.StatusBadGateway, key)
		return
	}
	v.Acct, v.CSRF, v.St = st.Account.Username, sess.CSRF, &st
	v.Items = s.items(v, st.Checks)
	t := v.T
	switch {
	case st.Blocked != "":
		v.Problem = tr(t, "blocked_"+st.Blocked)
	case st.Active != nil:
		v.ActiveLine = tr(t, "active_line", st.Active.Address, st.Active.Target)
	case st.AddressProblem == "invalid":
		v.Problem = tr(t, "addr_invalid")
	case st.AddressProblem != "":
		v.Problem = tr(t, "addr_"+st.AddressProblem, st.Address, s.cfg.domain)
	case st.TargetProblem != "":
		v.Problem = tr(t, "bad_target", s.cfg.domain)
	}
	for _, l := range st.Legacy {
		until := ""
		if l.ExpiresAt != nil {
			until = l.ExpiresAt.In(s.cfg.location).Format(dateFormat(v.Lang))
		}
		v.Legacy = append(v.Legacy, tr(t, "legacy", l.Address, until))
	}
	if st.CanActivate() {
		v.Confirm = tr(t, "confirm_line", st.Address, st.Account.Email)
	}
	s.render(w, "account.html", http.StatusOK, v)
}

func (s *server) handleNotes(w http.ResponseWriter, r *http.Request) {
	if q := r.URL.Query().Get("lang"); q != "" {
		setLanguage(w, q)
	}
	v := s.view(r)
	v.Nav = "notes"
	v.Releases = relnotes.HTML(releases)
	s.render(w, "notes.html", http.StatusOK, v)
}

// --- actions ----------------------------------------------------------------

// postSession checks a form: same origin, a live session and its CSRF token.
func (s *server) postSession(w http.ResponseWriter, r *http.Request) (session, bool) {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		http.Error(w, "cross-site request", http.StatusForbidden)
		return session{}, false
	}
	if o := r.Header.Get("Origin"); o != "" && o != s.cfg.baseURL {
		http.Error(w, "cross-site request", http.StatusForbidden)
		return session{}, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBody)
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest, "bad_request")
		return session{}, false
	}
	sess, ok := s.currentSession(r)
	if !ok {
		http.Redirect(w, r, "/?msg=expired", http.StatusSeeOther)
		return session{}, false
	}
	if !equal(r.PostForm.Get("csrf"), sess.CSRF) {
		http.Redirect(w, r, "/?msg=expired", http.StatusSeeOther)
		return session{}, false
	}
	return sess, true
}

// allow applies a per-account limit (a sliding window, per replica). kind
// separates the limits ("act", "view").
func (s *server) allow(kind, accountID string, limit int, window time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	key := kind + ":" + accountID
	recent := s.actions[key][:0]
	for _, t := range s.actions[key] {
		if now.Sub(t) < window {
			recent = append(recent, t)
		}
	}
	if len(recent) >= limit {
		s.actions[key] = recent
		return false
	}
	s.actions[key] = append(recent, now)
	// Forget idle accounts now and then.
	if len(s.actions) > 10000 {
		for k, ts := range s.actions {
			if len(ts) == 0 || now.Sub(ts[len(ts)-1]) >= actionWindow {
				delete(s.actions, k)
			}
		}
	}
	return true
}

func (s *server) handleOn(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.postSession(w, r)
	if !ok {
		return
	}
	if !s.allow("act", sess.AccountID, actionLimit, actionWindow) {
		http.Redirect(w, r, "/?msg=unavailable", http.StatusSeeOther)
		return
	}
	err := s.svc.activate(r.Context(), sess.AccountID, r.PostForm.Get("tag"))
	s.afterAction(w, r, sess, "on", err)
}

func (s *server) handleOff(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.postSession(w, r)
	if !ok {
		return
	}
	if !s.allow("act", sess.AccountID, actionLimit, actionWindow) {
		http.Redirect(w, r, "/?msg=unavailable", http.StatusSeeOther)
		return
	}
	err := s.svc.deactivate(r.Context(), sess.AccountID)
	s.afterAction(w, r, sess, "off", err)
}

func (s *server) afterAction(w http.ResponseWriter, r *http.Request, sess session, done string, err error) {
	msg := done
	var ue userError
	var ae *apiError
	switch {
	case err == nil:
	case errors.As(err, &ue):
		msg = ue.Key
		switch ue.Key {
		case "suspended", "disabled", "silenced", "unapproved", "unconfirmed", "remote", "no_email":
			msg = "blocked"
		}
	case errors.Is(err, errRateLimited), errors.As(err, &ae):
		log.Printf("%s %s: %v", done, sess.AccountID, err)
		msg = "instance"
	default:
		log.Printf("%s %s: %v", done, sess.AccountID, err)
		msg = "unavailable"
	}
	http.Redirect(w, r, "/?msg="+msg, http.StatusSeeOther)
}

func (s *server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.postSession(w, r); !ok {
		return
	}
	s.clearCookie(w, sessionCookie)
	http.Redirect(w, r, "/?msg=logged_out", http.StatusSeeOther)
}
