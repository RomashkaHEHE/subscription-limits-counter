package server

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"time"
)

type user struct {
	ID      int64
	Name    string
	GroupID int64 // 0 for admin
	IsAdmin bool
}

type ctxKey struct{}

func userFrom(r *http.Request) *user { return r.Context().Value(ctxKey{}).(*user) }

const sessionCookie = "slc_s"
const sessionTTL = 180 * 24 * time.Hour

func (s *Server) userByKey(key string) *user {
	var u user
	var gid sql.NullInt64
	err := s.db.QueryRow(`SELECT id, name, group_id, is_admin FROM users WHERE key_hash=?`, hashKey(strings.TrimSpace(key))).
		Scan(&u.ID, &u.Name, &gid, &u.IsAdmin)
	if err != nil {
		return nil
	}
	u.GroupID = gid.Int64
	return &u
}

func (s *Server) userBySession(r *http.Request) *user {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return s.userByKey(strings.TrimPrefix(h, "Bearer "))
	}
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil
	}
	var u user
	var gid sql.NullInt64
	err = s.db.QueryRow(`SELECT u.id, u.name, u.group_id, u.is_admin FROM sessions s JOIN users u ON u.id=s.user_id WHERE s.token_hash=? AND s.expires>?`,
		hashKey(c.Value), now()).Scan(&u.ID, &u.Name, &gid, &u.IsAdmin)
	if err != nil {
		return nil
	}
	u.GroupID = gid.Int64
	return &u
}

func (s *Server) auth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := s.userBySession(r)
		if u == nil {
			writeErr(w, 401, "unauthorized")
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, u)))
	}
}

func (s *Server) admin(h http.HandlerFunc) http.HandlerFunc {
	return s.auth(func(w http.ResponseWriter, r *http.Request) {
		if !userFrom(r).IsAdmin {
			writeErr(w, 403, "forbidden")
			return
		}
		h(w, r)
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	u := s.userByKey(key)
	if u == nil {
		time.Sleep(400 * time.Millisecond)
		writeErr(w, 401, "bad key")
		return
	}
	tok := randHex(24)
	exp := time.Now().Add(sessionTTL)
	s.db.Exec(`INSERT INTO sessions(token_hash, user_id, expires) VALUES(?,?,?)`, hashKey(tok), u.ID, exp.UnixMilli())
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: tok, Path: "/", Expires: exp,
		HttpOnly: true, Secure: strings.HasPrefix(s.cfg.PublicURL, "https://"), SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, 201, map[string]bool{"ok": true})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.db.Exec(`DELETE FROM sessions WHERE token_hash=?`, hashKey(c.Value))
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1})
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// groupAccess resolves the group a request may look at: users see their own
// group, the admin any group (?group=ID).
func (s *Server) groupAccess(r *http.Request) (int64, bool) {
	u := userFrom(r)
	if !u.IsAdmin {
		return u.GroupID, u.GroupID != 0
	}
	var gid int64
	if g := r.URL.Query().Get("group"); g != "" {
		s.db.QueryRow(`SELECT id FROM groups WHERE id=?`, g).Scan(&gid)
	} else {
		s.db.QueryRow(`SELECT id FROM groups ORDER BY id LIMIT 1`).Scan(&gid)
	}
	return gid, gid != 0
}
