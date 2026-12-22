// encaminha gives the accounts of a Mastodon instance an e-mail address in the
// instance's domain (username@domain) that forwards to the e-mail of the
// account, once the account meets a few criteria. See README.md.
package main

import (
	"context"
	"embed"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gitlab.gutocarvalho.net/open/bolha/encaminha/backend"
	_ "gitlab.gutocarvalho.net/open/bolha/encaminha/backends/all"

	"gitlab.gutocarvalho.net/open/base/goweb/logkit"
	"gitlab.gutocarvalho.net/open/base/goweb/metrics"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed assets
var assetFS embed.FS

type config struct {
	listen               string
	baseURL              string // https://encaminha.example.social
	instance             string // https://example.social
	instanceHost         string
	domain               string // the mail domain, by default the instance host
	lang                 string
	location             *time.Location
	mastodonClientID     string
	mastodonClientSecret string
	adminToken           string
	sessionKey           []byte
	backend              string
	reserved             map[string]bool
	blockedTargets       []string // target domains refused besides the mail domain
	criteria             criteria
	reconcileEvery       time.Duration
	renameGrace          time.Duration
	dbHost               string
	dbPort               string
	dbUser               string
	dbPassword           string
	dbName               string
	dbSSLMode            string

	metrics metrics.Config // the /metrics listener; off when empty
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// secretEnv reads KEY, or the file named by KEY_FILE.
func secretEnv(key string) (string, error) {
	if v := os.Getenv(key); v != "" {
		return v, nil
	}
	if path := os.Getenv(key + "_FILE"); path != "" {
		b, err := os.ReadFile(path) // #nosec G304 G703 -- path set by the operator (env), not by requests
		if err != nil {
			return "", fmt.Errorf("%s_FILE: %w", key, err)
		}
		return strings.TrimSpace(string(b)), nil
	}
	return "", nil
}

func intEnv(key string, fallback, min, max int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < min || n > max {
		return 0, fmt.Errorf("%s must be a number between %d and %d", key, min, max)
	}
	return n, nil
}

func boolEnv(key string, fallback bool) (bool, error) {
	switch strings.ToLower(os.Getenv(key)) {
	case "":
		return fallback, nil
	case "true", "1", "yes":
		return true, nil
	case "false", "0", "no":
		return false, nil
	}
	return false, fmt.Errorf("%s must be true or false", key)
}

func durationEnv(key string, fallback, min, max time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < min || d > max {
		return 0, fmt.Errorf("%s must be a duration between %s and %s", key, min, max)
	}
	return d, nil
}

// defaultReserved are never given out, besides whatever exists on the mail
// server: role addresses (RFC 2142) and common service names.
var defaultReserved = []string{
	"abuse", "admin", "administrator", "alertas", "billing", "contact", "contato", "help", "hostmaster", "info",
	"mailer-daemon", "marketing", "moderacao", "moderation", "news", "noc", "no-reply", "noreply", "postmaster",
	"privacy", "root", "sales", "security", "suporte", "support", "sysadmin", "system", "usenet", "uucp",
	"webmaster", "www",
}

func loadConfig() (config, error) {
	c := config{
		listen:               env("ENCAMINHA_LISTEN", ":8080"),
		baseURL:              strings.TrimRight(os.Getenv("ENCAMINHA_URL"), "/"),
		instance:             strings.TrimRight(os.Getenv("ENCAMINHA_INSTANCE"), "/"),
		lang:                 env("ENCAMINHA_LANG", "pt-BR"),
		mastodonClientID:     os.Getenv("ENCAMINHA_MASTODON_CLIENT_ID"),
		mastodonClientSecret: os.Getenv("ENCAMINHA_MASTODON_CLIENT_SECRET"),
		backend:              os.Getenv("ENCAMINHA_BACKEND"),
		dbHost:               os.Getenv("ENCAMINHA_DB_HOST"),
		dbPort:               env("ENCAMINHA_DB_PORT", "5432"),
		dbUser:               env("ENCAMINHA_DB_USER", "encaminha"),
		dbName:               env("ENCAMINHA_DB_NAME", "encaminha"),
		dbSSLMode:            env("ENCAMINHA_DB_SSLMODE", "require"),
		reserved:             map[string]bool{},
	}
	c.metrics.Listen = os.Getenv("ENCAMINHA_METRICS_LISTEN")
	if c.metrics.Check() != nil {
		return c, fmt.Errorf("ENCAMINHA_METRICS_LISTEN must be host:port or :port, got %q", c.metrics.Listen)
	}
	var err error
	if c.mastodonClientSecret == "" {
		if c.mastodonClientSecret, err = secretEnv("ENCAMINHA_MASTODON_CLIENT_SECRET"); err != nil {
			return c, err
		}
	}
	if c.adminToken, err = secretEnv("ENCAMINHA_MASTODON_ADMIN_TOKEN"); err != nil {
		return c, err
	}
	if c.dbPassword, err = secretEnv("ENCAMINHA_DB_PASSWORD"); err != nil {
		return c, err
	}
	key, err := secretEnv("ENCAMINHA_SESSION_KEY")
	if err != nil {
		return c, err
	}
	if c.sessionKey, err = base64.StdEncoding.DecodeString(key); err != nil || len(c.sessionKey) < 32 {
		return c, errors.New("ENCAMINHA_SESSION_KEY must be at least 32 random bytes in base64 (openssl rand -base64 32)")
	}
	if u, err := url.Parse(c.instance); err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" {
		return c, errors.New("ENCAMINHA_INSTANCE must be a URL like https://example.social")
	} else {
		c.instanceHost = u.Host
	}
	if u, err := url.Parse(c.baseURL); err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" || u.RawQuery != "" {
		return c, errors.New("ENCAMINHA_URL must be an https URL with no path, like https://encaminha.example.social")
	}
	c.domain = strings.ToLower(env("ENCAMINHA_DOMAIN", c.instanceHost))
	if c.location, err = time.LoadLocation(env("ENCAMINHA_TIMEZONE", "America/Sao_Paulo")); err != nil {
		return c, fmt.Errorf("ENCAMINHA_TIMEZONE: %w", err)
	}
	for _, r := range defaultReserved {
		c.reserved[r] = true
	}
	for r := range strings.SplitSeq(os.Getenv("ENCAMINHA_RESERVED"), ",") {
		if r = strings.ToLower(strings.TrimSpace(r)); r != "" {
			c.reserved[r] = true
		}
	}
	for d := range strings.SplitSeq(os.Getenv("ENCAMINHA_BLOCKED_TARGET_DOMAINS"), ",") {
		if d = strings.ToLower(strings.TrimSpace(d)); d != "" {
			c.blockedTargets = append(c.blockedTargets, d)
		}
	}
	cr := &c.criteria
	if cr.MinAgeDays, err = intEnv("ENCAMINHA_MIN_AGE_DAYS", 90, 0, 3650); err != nil {
		return c, err
	}
	if cr.MinFollowers, err = intEnv("ENCAMINHA_MIN_FOLLOWERS", 10, 0, 1000000); err != nil {
		return c, err
	}
	if cr.MinPosts, err = intEnv("ENCAMINHA_MIN_POSTS", 37, 0, 1000000); err != nil {
		return c, err
	}
	if cr.MinFields, err = intEnv("ENCAMINHA_MIN_FIELDS", 1, 0, 4); err != nil {
		return c, err
	}
	if cr.Avatar, err = boolEnv("ENCAMINHA_REQUIRE_AVATAR", true); err != nil {
		return c, err
	}
	if cr.Bio, err = boolEnv("ENCAMINHA_REQUIRE_BIO", true); err != nil {
		return c, err
	}
	if c.reconcileEvery, err = durationEnv("ENCAMINHA_RECONCILE_EVERY", 6*time.Hour, 0, 7*24*time.Hour); err != nil {
		return c, err
	}
	if c.reconcileEvery > 0 && c.reconcileEvery < 10*time.Minute {
		return c, errors.New("ENCAMINHA_RECONCILE_EVERY must be 0 (off) or at least 10m")
	}
	if c.renameGrace, err = durationEnv("ENCAMINHA_RENAME_GRACE", 30*24*time.Hour, 0, 365*24*time.Hour); err != nil {
		return c, err
	}
	switch {
	case c.mastodonClientID == "" || c.mastodonClientSecret == "":
		return c, errors.New("ENCAMINHA_MASTODON_CLIENT_ID and ENCAMINHA_MASTODON_CLIENT_SECRET are required")
	case c.adminToken == "":
		return c, errors.New("ENCAMINHA_MASTODON_ADMIN_TOKEN is required")
	case c.backend == "":
		return c, fmt.Errorf("ENCAMINHA_BACKEND is required (one of: %s)", strings.Join(backend.Names(), ", "))
	case c.dbHost == "" || c.dbPassword == "":
		return c, errors.New("ENCAMINHA_DB_HOST and ENCAMINHA_DB_PASSWORD are required")
	}
	return c, nil
}

// backendEnv reads ENCAMINHA_<NAME>_<KEY> for a backend.
func backendEnv(name string) func(string) string {
	prefix := "ENCAMINHA_" + strings.ToUpper(name) + "_"
	return func(key string) string { return os.Getenv(prefix + key) }
}

// healthURL is the /healthz URL of a server listening on listen (":8080", "0.0.0.0:8080",
// "[::]:8080", "127.0.0.1:8080", "8080"): a wildcard or empty host is probed on loopback.
func healthURL(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		host, port = "", strings.TrimPrefix(listen, ":")
	}
	switch host {
	case "", "0.0.0.0", "::":
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz"
}

func main() {
	healthcheck := flag.Bool("healthcheck", false, "probe the local server and exit")
	reconcileOnce := flag.Bool("reconcile", false, "run the reconciliation once, print the report and exit")
	flag.Parse()
	if *healthcheck {
		resp, err := http.Get(healthURL(env("ENCAMINHA_LISTEN", ":8080")))
		if err != nil || resp.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		return
	}
	if !*reconcileOnce { // -reconcile is a command a person runs: plain text
		logkit.Init("encaminha", version) // one JSON object per line from here on
	}
	cfg, err := loadConfig()
	if err != nil {
		logkit.Fatal(err)
	}
	be, err := backend.New(cfg.backend, backend.Config{Domain: cfg.domain, Getenv: backendEnv(cfg.backend)})
	if err != nil {
		logkit.Fatal(err)
	}
	if cfg.backend == "memory" {
		log.Print("WARNING: memory backend: nothing is delivered and everything is lost on restart (development only)")
	}
	ctx := context.Background()
	db, err := openStore(ctx, cfg)
	if err != nil {
		logkit.Fatal(err)
	}
	if err := db.check(ctx); err != nil {
		logkit.Fatal(fmt.Errorf("database: %w (was schema.sql applied?)", err))
	}
	api := &mastodon{
		base: cfg.instance, clientID: cfg.mastodonClientID, clientSecret: cfg.mastodonClientSecret,
		redirect: cfg.baseURL + "/callback", adminToken: cfg.adminToken,
		client: &http.Client{Timeout: 15 * time.Second},
	}
	svc := newService(cfg, api, be, db)
	if *reconcileOnce {
		rep, err := svc.reconcile(ctx)
		fmt.Println(rep)
		if err != nil {
			logkit.Fatal(err)
		}
		return
	}
	tmpl, err := parseTemplates()
	if err != nil {
		logkit.Fatal(err)
	}
	s := newServer(cfg, tmpl, svc)
	log.Printf("encaminha %s listening on %s: %s, addresses @%s, backend %s", version, cfg.listen, cfg.baseURL, cfg.domain, cfg.backend)
	s.probes.Check("database", db.pool.Ping)
	m := s.newMetrics()
	m.Health(health(map[string]func(context.Context) error{"database": db.pool.Ping}))
	srv := &http.Server{
		Addr:              cfg.listen,
		Handler:           m.HTTP(s.routes()),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    32 << 10,
	}
	stop, cancel := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	if cfg.reconcileEvery > 0 {
		go svc.reconcileLoop(stop, cfg.reconcileEvery)
	}
	if err := m.Start(stop, cfg.metrics.Listen); err != nil {
		logkit.Fatal(err)
	}
	if err := s.probes.Serve(stop, srv); err != nil { // returns after the requests in flight end
		logkit.Fatal(err)
	}
}

func parseTemplates() (*template.Template, error) {
	return template.New("").Funcs(template.FuncMap{"tr": tr}).ParseFS(templateFS, "templates/*.html")
}
