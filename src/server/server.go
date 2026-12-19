// Package server is the monitoring backend: it polls the provider, ingests
// per-device usage from agents and serves the dashboard.
package server

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

//go:embed web
var webFS embed.FS

type Config struct {
	Addr          string        // listen address, e.g. 127.0.0.1:8130
	DataDir       string        // sqlite + releases
	PublicURL     string        // https://limits.example.com
	ProviderURL   string        // https://ai.fffq.uk
	ProviderHosts []string      // hosts agents should count, default: host of ProviderURL
	PollEvery     time.Duration // provider poll interval
	GitHubRepo    string        // owner/name, source of agent releases
	ReleaseToken  string        // shared secret for the CI release hook
	SourceURL     string        // link in the dashboard footer
}

type Server struct {
	cfg      Config
	db       *sql.DB
	hub      *hub
	tracker  *tracker
	releases *releases
	agents   *agentRegistry
	sessKey  []byte
}

func New(cfg Config) (*Server, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, err
	}
	db, err := openDB(filepath.Join(cfg.DataDir, "slc.db"))
	if err != nil {
		return nil, err
	}
	s := &Server{cfg: cfg, db: db, hub: newHub(), sessKey: sessionKey(db)}
	s.tracker = newTracker(s)
	s.agents = newAgentRegistry(s)
	s.releases = newReleases(s)
	if err := s.bootstrapAdmin(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Server) Run(ctx context.Context) error {
	s.tracker.sync()
	go s.releases.loop(ctx)
	go s.janitor(ctx)
	srv := &http.Server{Addr: s.cfg.Addr, Handler: s.routes(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sh, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(sh)
	}()
	log.Printf("listening on %s (%s)", s.cfg.Addr, s.cfg.PublicURL)
	err := srv.ListenAndServe()
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

func (s *Server) janitor(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Hour):
		}
		t := now()
		s.db.Exec(`DELETE FROM sessions WHERE expires < ?`, t)
		s.db.Exec(`DELETE FROM enroll WHERE expires < ?`, t-24*3600_000)
	}
}

func (s *Server) bootstrapAdmin() error {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM users WHERE is_admin=1`).Scan(&n)
	if n > 0 {
		return nil
	}
	key := "slc-" + randHex(20)
	if _, err := s.db.Exec(`INSERT INTO users(group_id, name, key_hash, is_admin, created) VALUES(NULL, 'admin', ?, 1, ?)`, hashKey(key), now()); err != nil {
		return err
	}
	path := filepath.Join(s.cfg.DataDir, "admin_key.txt")
	os.WriteFile(path, []byte(key+"\n"), 0o600)
	log.Printf("created admin user; key written to %s", path)
	return nil
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()

	// web
	sub, _ := fs.Sub(webFS, "web")
	static := http.FileServer(http.FS(sub))
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || !strings.Contains(r.URL.Path[1:], ".") {
			w.Header().Set("Cache-Control", "no-cache")
			b, _ := webFS.ReadFile("web/index.html")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write(b)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		static.ServeHTTP(w, r)
	})

	// auth
	mux.HandleFunc("POST /api/session", s.handleLogin)
	mux.HandleFunc("DELETE /api/session", s.handleLogout)
	mux.HandleFunc("GET /api/me", s.auth(s.handleMe))

	// dashboard
	mux.HandleFunc("GET /api/overview", s.auth(s.handleOverview))
	mux.HandleFunc("GET /api/usage", s.auth(s.handleUsage))
	mux.HandleFunc("GET /api/stream", s.auth(s.handleStream))
	mux.HandleFunc("POST /api/enroll-code", s.auth(s.handleEnrollCode))
	mux.HandleFunc("PATCH /api/devices/{id}", s.auth(s.handleDevicePatch))
	mux.HandleFunc("DELETE /api/devices/{id}", s.auth(s.handleDeviceDelete))

	// admin
	mux.HandleFunc("GET /api/admin/groups", s.admin(s.handleAdminGroups))
	mux.HandleFunc("POST /api/admin/groups", s.admin(s.handleAdminGroupCreate))
	mux.HandleFunc("PATCH /api/admin/groups/{id}", s.admin(s.handleAdminGroupPatch))
	mux.HandleFunc("DELETE /api/admin/groups/{id}", s.admin(s.handleAdminGroupDelete))
	mux.HandleFunc("POST /api/admin/users", s.admin(s.handleAdminUserCreate))
	mux.HandleFunc("PATCH /api/admin/users/{id}", s.admin(s.handleAdminUserPatch))
	mux.HandleFunc("POST /api/admin/users/{id}/key", s.admin(s.handleAdminUserKey))
	mux.HandleFunc("DELETE /api/admin/users/{id}", s.admin(s.handleAdminUserDelete))

	// agents
	mux.HandleFunc("POST /api/agent/enroll", s.handleEnroll)
	mux.HandleFunc("GET /api/agent/ws", s.agents.handleWS)
	mux.HandleFunc("GET /i/{code}", s.handleInstallSh)
	mux.HandleFunc("GET /i/{code}/ps", s.handleInstallPs)
	mux.HandleFunc("GET /dl/latest/{os}/{arch}", s.releases.handleLatest)
	mux.HandleFunc("GET /dl/{version}/{file}", s.releases.handleFile)
	mux.HandleFunc("POST /api/release/hook", s.releases.handleHook)
	mux.HandleFunc("GET /api/version", s.releases.handleVersion)

	return securityHeaders(mux)
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "DENY")
		h.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// ---- hub: change notifications for dashboards (SSE) ----

type hub struct {
	mu   sync.Mutex
	subs map[chan int64]struct{}
}

func newHub() *hub { return &hub{subs: map[chan int64]struct{}{}} }

func (h *hub) subscribe() chan int64 {
	ch := make(chan int64, 16)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch
}

func (h *hub) unsubscribe(ch chan int64) {
	h.mu.Lock()
	delete(h.subs, ch)
	h.mu.Unlock()
}

// notify tells every dashboard that a group's data changed.
func (h *hub) notify(gid int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- gid:
		default:
		}
	}
}
