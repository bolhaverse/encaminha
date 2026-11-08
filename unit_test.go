package main

import (
	"encoding/json"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"gitlab.gutocarvalho.net/open/bolha/encaminha/internal/relnotes"
)

func account(t *testing.T, mutate func(a map[string]any)) adminAccount {
	t.Helper()
	m := eligible("1", "ana")
	if mutate != nil {
		mutate(m)
	}
	raw, _ := json.Marshal(m)
	var a adminAccount
	if err := json.Unmarshal(raw, &a); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestCriteria(t *testing.T) {
	c := criteria{MinAgeDays: 90, Avatar: true, Bio: true, MinFields: 1, MinFollowers: 10, MinPosts: 37}
	now := time.Now()
	if cs := c.evaluate(account(t, nil), now); !allOK(cs) || len(cs) != 6 {
		t.Fatalf("eligible account: %+v", cs)
	}
	type tc struct {
		name   string
		mutate func(a map[string]any)
		key    string
	}
	profile := func(k string, v any) func(a map[string]any) {
		return func(a map[string]any) { a["account"].(map[string]any)[k] = v }
	}
	for _, x := range []tc{
		{"89 days", func(a map[string]any) { a["created_at"] = now.Add(-89 * day).UTC().Format(time.RFC3339) }, "age"},
		{"default avatar", profile("avatar", "https://cdn.example/avatars/original/missing.png"), "avatar"},
		{"default avatar with query", profile("avatar", "https://cdn.example/avatars/original/missing.png?1"), "avatar"},
		{"no avatar", profile("avatar", ""), "avatar"},
		{"empty bio", profile("note", "<p> </p>"), "bio"},
		{"entity-only bio", profile("note", "<p>&nbsp;</p>"), "bio"},
		{"no fields", profile("fields", []any{}), "fields"},
		{"field without value", profile("fields", []any{map[string]any{"name": "x", "value": "<a href=\"#\"></a>"}}), "fields"},
		{"9 followers", profile("followers_count", 9), "followers"},
		{"36 posts", profile("statuses_count", 36), "posts"},
	} {
		cs := c.evaluate(account(t, x.mutate), now)
		for _, ch := range cs {
			if ch.OK == (ch.Key == x.key) {
				t.Errorf("%s: %s OK=%v", x.name, ch.Key, ch.OK)
			}
		}
	}
	// Boundaries are inclusive.
	a := account(t, func(a map[string]any) {
		a["created_at"] = now.Add(-90 * day).UTC().Format(time.RFC3339)
		a["account"].(map[string]any)["followers_count"] = 10
		a["account"].(map[string]any)["statuses_count"] = 37
	})
	if cs := c.evaluate(a, now); !allOK(cs) {
		t.Fatalf("boundaries: %+v", cs)
	}
	// Missing counts and the date the age is reached.
	a = account(t, func(a map[string]any) { a["account"].(map[string]any)["statuses_count"] = 30 })
	for _, ch := range c.evaluate(a, now) {
		if ch.Key == "posts" && ch.Missing != 7 {
			t.Fatalf("posts missing = %d", ch.Missing)
		}
	}
	// Turned off criteria are not listed.
	if cs := (criteria{MinPosts: 1}).evaluate(account(t, nil), now); len(cs) != 1 {
		t.Fatalf("only posts: %+v", cs)
	}
}

func TestBlocked(t *testing.T) {
	remote := "other.example"
	for want, mutate := range map[string]func(a map[string]any){
		"":            nil,
		"remote":      func(a map[string]any) { a["domain"] = remote },
		"suspended":   func(a map[string]any) { a["suspended"] = true },
		"disabled":    func(a map[string]any) { a["disabled"] = true },
		"silenced":    func(a map[string]any) { a["silenced"] = true },
		"unapproved":  func(a map[string]any) { a["approved"] = false },
		"unconfirmed": func(a map[string]any) { a["confirmed"] = false },
		"no_email":    func(a map[string]any) { a["email"] = "" },
	} {
		if got := blocked(account(t, mutate)); got != want {
			t.Errorf("blocked = %q, want %q", got, want)
		}
	}
}

func TestAddress(t *testing.T) {
	c := testConfig("https://example.social")
	for in, want := range map[string]string{
		"ana": "ana@example.social", "Ana_Silva": "ana_silva@example.social", "a1": "a1@example.social", "_x_": "_x_@example.social",
	} {
		if got, ok := c.address(in); !ok || got != want {
			t.Errorf("address(%q) = %q %v", in, got, ok)
		}
	}
	for _, bad := range []string{"", "a b", "ana@x", "a/b", "ação", ".a", "a.", "a..b", strings.Repeat("a", 65), "a\nb"} {
		if got, ok := c.address(bad); ok {
			t.Errorf("address(%q) = %q", bad, got)
		}
	}
	if !c.isReserved("admin@example.social") || c.isReserved("ana@example.social") {
		t.Fatal("isReserved")
	}
	for _, tgt := range []string{"", "a", "a@b", "a@example.social", "a@EXAMPLE.social", "a@blocked.example", "a b@x.example",
		"a@x.example\r\nBcc: z@x.example", "<a@x.example>", "a@@x.example", "a@.x.example", "a@x..example"} {
		if c.targetProblem(tgt) == "" {
			t.Errorf("target %q accepted", tgt)
		}
	}
	if p := c.targetProblem("Ana.Silva+tag@mail.example"); p != "" {
		t.Errorf("good target refused: %s", p)
	}
}

func TestSealer(t *testing.T) {
	s, err := newSealer(testConfig("https://x").sessionKey)
	if err != nil {
		t.Fatal(err)
	}
	v, _ := s.seal(sessionCookie, session{AccountID: "1", CSRF: "c", Expires: 9})
	var got session
	if err := s.open(sessionCookie, v, &got); err != nil || got.AccountID != "1" {
		t.Fatalf("open = %+v %v", got, err)
	}
	if s.open(stateCookie, v, &got) == nil {
		t.Fatal("a session opened as the state cookie")
	}
	raw := []byte(v)
	raw[len(raw)-3] ^= 1
	if s.open(sessionCookie, string(raw), &got) == nil {
		t.Fatal("tampered value opened")
	}
	other, _ := newSealer([]byte(strings.Repeat("k", 32)))
	if other.open(sessionCookie, v, &got) == nil {
		t.Fatal("opened with another key")
	}
	if s.emailTag("1", "a@x") == s.emailTag("1", "b@x") || s.emailTag("1", "a@x") == s.emailTag("2", "a@x") {
		t.Fatal("email tags collide")
	}
}

func TestTranslationsMatch(t *testing.T) {
	var en, pt []string
	for k := range translations["en"] {
		en = append(en, k)
	}
	for k := range translations["pt-BR"] {
		pt = append(pt, k)
	}
	slices.Sort(en)
	slices.Sort(pt)
	if !slices.Equal(en, pt) {
		t.Fatalf("keys differ:\nen %v\npt %v", en, pt)
	}
	for _, lang := range []string{"en", "pt-BR"} {
		for k, v := range translations[lang] {
			if strings.Count(v, "%") != strings.Count(translations["en"][k], "%") {
				t.Errorf("%s %s: placeholders differ", lang, k)
			}
		}
	}
}

func TestChangelog(t *testing.T) {
	if err := relnotes.Check(changelog, versionFile); err != nil {
		t.Fatal(err)
	}
}

func TestConfig(t *testing.T) {
	base := map[string]string{
		"ENCAMINHA_URL": "https://encaminha.example.social", "ENCAMINHA_INSTANCE": "https://example.social",
		"ENCAMINHA_MASTODON_CLIENT_ID": "id", "ENCAMINHA_MASTODON_CLIENT_SECRET": "secret",
		"ENCAMINHA_MASTODON_ADMIN_TOKEN": "token", "ENCAMINHA_SESSION_KEY": b64([]byte(strings.Repeat("k", 32))),
		"ENCAMINHA_BACKEND": "memory", "ENCAMINHA_DB_HOST": "db", "ENCAMINHA_DB_PASSWORD": "pw",
	}
	set := func(m map[string]string) {
		for k := range base {
			os.Unsetenv(k)
		}
		for k, v := range m {
			t.Setenv(k, v)
		}
	}
	set(base)
	c, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if c.domain != "example.social" || c.criteria.MinPosts != 37 || c.criteria.MinFollowers != 10 || c.criteria.MinAgeDays != 90 ||
		!c.criteria.Avatar || !c.criteria.Bio || c.criteria.MinFields != 1 || c.reconcileEvery != 6*time.Hour || c.renameGrace != 30*day {
		t.Fatalf("defaults: %+v", c.criteria)
	}
	if !c.reserved["postmaster"] {
		t.Fatal("default reserved list")
	}
	for k, v := range map[string]string{
		"ENCAMINHA_URL": "http://encaminha.example.social", "ENCAMINHA_INSTANCE": "https://example.social/path",
		"ENCAMINHA_SESSION_KEY": b64([]byte("short")), "ENCAMINHA_BACKEND": "", "ENCAMINHA_MIN_POSTS": "-1",
		"ENCAMINHA_RECONCILE_EVERY": "1m", "ENCAMINHA_MASTODON_ADMIN_TOKEN": "",
	} {
		m := map[string]string{}
		for bk, bv := range base {
			m[bk] = bv
		}
		m[k] = v
		set(m)
		if _, err := loadConfig(); err == nil {
			t.Errorf("%s=%q accepted", k, v)
		}
	}
}

// TestNoInlineScriptOrStyle: the CSP allows only same-origin scripts and
// styles, so nothing inline may appear in a template (it would be blocked).
func TestNoInlineScriptOrStyle(t *testing.T) {
	inline := regexp.MustCompile(`(?i)<style|\sstyle=|\son[a-z]+=|javascript:`)
	script := regexp.MustCompile(`(?i)<script[^>]*>`)
	files, err := fs.Glob(templateFS, "templates/*.html")
	if err != nil || len(files) == 0 {
		t.Fatalf("templates: %v %v", files, err)
	}
	for _, f := range files {
		b, err := templateFS.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if m := inline.Find(b); m != nil {
			t.Errorf("%s: inline script or style %q", f, m)
		}
		for _, tag := range script.FindAll(b, -1) {
			if !strings.Contains(strings.ToLower(string(tag)), "src=") {
				t.Errorf("%s: inline script %q", f, tag)
			}
		}
	}
	if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") {
		t.Errorf("CSP allows inline code: %s", csp)
	}
}

// TestEveryCriterionHasLabels: each enabled criterion is listed on the home
// page (server.rules) and gets a label on the account page (server.items), in
// both languages. A new criterion missing from either fails here.
func TestEveryCriterionHasLabels(t *testing.T) {
	cfg := testConfig("https://example.social")
	cfg.location = time.UTC
	s := &server{cfg: cfg}
	// An account that fails every criterion, so the details show too.
	a := account(t, func(a map[string]any) {
		a["created_at"] = time.Now().Add(-day).UTC().Format(time.RFC3339)
		p := a["account"].(map[string]any)
		p["avatar"], p["note"], p["fields"], p["followers_count"], p["statuses_count"] = "", "", []any{}, 0, 0
	})
	checks := cfg.criteria.evaluate(a, time.Now())
	for _, lang := range []string{"en", "pt-BR"} {
		v := viewData{T: strs(lang), Lang: lang}
		rules := s.rules(v.T)
		if len(rules) != len(checks) {
			t.Errorf("%s: home page lists %d criteria, evaluate has %d", lang, len(rules), len(checks))
		}
		for i, r := range rules {
			if strings.TrimSpace(r) == "" {
				t.Errorf("%s: home page criterion %d has no text", lang, i)
			}
		}
		for i, it := range s.items(v, checks) {
			if strings.TrimSpace(it.Label) == "" || it.OK {
				t.Errorf("%s: %s: label %q, OK=%v", lang, checks[i].Key, it.Label, it.OK)
			}
		}
	}
}

func TestHealthURL(t *testing.T) {
	for listen, want := range map[string]string{
		":8080":          "http://127.0.0.1:8080/healthz",
		"0.0.0.0:8080":   "http://127.0.0.1:8080/healthz",
		"[::]:8080":      "http://127.0.0.1:8080/healthz",
		"127.0.0.1:9000": "http://127.0.0.1:9000/healthz",
		"[::1]:8080":     "http://[::1]:8080/healthz",
		"10.0.0.5:8080":  "http://10.0.0.5:8080/healthz",
		"8080":           "http://127.0.0.1:8080/healthz",
	} {
		if got := healthURL(listen); got != want {
			t.Errorf("healthURL(%q) = %q, want %q", listen, got, want)
		}
	}
}
