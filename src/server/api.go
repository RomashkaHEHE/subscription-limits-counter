package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"slc/internal/proto"
)

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	out := map[string]any{
		"user":       map[string]any{"id": u.ID, "name": u.Name, "is_admin": u.IsAdmin},
		"source_url": s.cfg.SourceURL,
		"version":    s.releases.currentVersion(),
	}
	var groups []map[string]any
	q := `SELECT id, name FROM groups WHERE id=?`
	args := []any{u.GroupID}
	if u.IsAdmin {
		q, args = `SELECT id, name FROM groups ORDER BY id`, nil
	}
	rows, _ := s.db.Query(q, args...)
	for rows.Next() {
		var id int64
		var name string
		rows.Scan(&id, &name)
		groups = append(groups, map[string]any{"id": id, "name": name})
	}
	rows.Close()
	out["groups"] = groups
	writeJSON(w, 200, out)
}

// ---- overview: the first screen ----

type devInfo struct {
	ID       int64           `json:"id"`
	UserID   int64           `json:"user_id"`
	Name     string          `json:"name"`
	OS       string          `json:"os"`
	Arch     string          `json:"arch"`
	Version  string          `json:"version"`
	Online   bool            `json:"online"`
	LastSeen int64           `json:"last_seen"`
	Tray     bool            `json:"tray"`
	Paused   bool            `json:"paused"`
	Revoked  bool            `json:"revoked"`
	Instance string          `json:"instance,omitempty"`
	Detect   json.RawMessage `json:"detect,omitempty"`
}

type userInfo struct {
	ID      int64     `json:"id"`
	Name    string    `json:"name"`
	Devices []devInfo `json:"devices"`
}

func (s *Server) groupMembers(gid int64) ([]*userInfo, map[int64]*devInfo) {
	var users []*userInfo
	byID := map[int64]*userInfo{}
	rows, _ := s.db.Query(`SELECT id, name FROM users WHERE group_id=? ORDER BY id`, gid)
	for rows.Next() {
		u := &userInfo{Devices: []devInfo{}}
		rows.Scan(&u.ID, &u.Name)
		users = append(users, u)
		byID[u.ID] = u
	}
	rows.Close()
	devs := map[int64]*devInfo{}
	rows, _ = s.db.Query(`SELECT d.id, d.user_id, d.name, d.os, d.arch, d.version, d.last_seen, d.tray, d.paused, d.revoked, d.instance, d.detect
		FROM devices d JOIN users u ON u.id=d.user_id WHERE u.group_id=? ORDER BY d.id`, gid)
	for rows.Next() {
		var d devInfo
		var det string
		rows.Scan(&d.ID, &d.UserID, &d.Name, &d.OS, &d.Arch, &d.Version, &d.LastSeen, &d.Tray, &d.Paused, &d.Revoked, &d.Instance, &det)
		if det != "" {
			d.Detect = json.RawMessage(det)
		}
		d.Online = s.agents.online(d.ID)
		if u := byID[d.UserID]; u != nil {
			u.Devices = append(u.Devices, d)
			devs[d.ID] = &u.Devices[len(u.Devices)-1]
		}
	}
	rows.Close()
	// pointers into slices may move on append; rebuild the map
	for _, u := range users {
		for i := range u.Devices {
			devs[u.Devices[i].ID] = &u.Devices[i]
		}
	}
	return users, devs
}

type part struct {
	DeviceID int64   `json:"device_id"`
	UserID   int64   `json:"user_id"`
	Pct      float64 `json:"pct"`
	Cost     float64 `json:"cost"`
	Tokens   int64   `json:"tokens"`
	Requests int64   `json:"requests"`
	Over     float64 `json:"over"`
}

type windowOut struct {
	Kind            string       `json:"kind"`
	Used            float64      `json:"used"`
	Remaining       float64      `json:"remaining"`
	ResetAt         int64        `json:"reset_at"`
	Start           int64        `json:"start"`
	Parts           []part       `json:"parts"`
	Untracked       float64      `json:"untracked"` // grew while no device spent tokens
	Before          float64      `json:"before"`    // spent before monitoring started
	Over            float64      `json:"over"`      // estimated spending past the exhausted share
	LimitPct        float64      `json:"limit_pct"` // the key's share of the whole subscription
	SharedRemaining *float64     `json:"shared_remaining,omitempty"`
	History         [][2]float64 `json:"history"`
	UntrackedAt     [][2]float64 `json:"untracked_at,omitempty"` // [ts, pct] of each growth nobody explained
	Resets          []resetInfo  `json:"resets,omitempty"`
}

type resetInfo struct {
	TS     int64  `json:"ts"`
	Reason string `json:"reason"`
}

type serviceOut struct {
	ID           string         `json:"id"`
	Plan         string         `json:"plan"`
	KeyPrefix    string         `json:"key_prefix"`
	Status       string         `json:"status"`
	BillingUntil string         `json:"billing_until"`
	Windows      []windowOut    `json:"windows"`
	Stats        map[string]any `json:"stats"`
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	gid, ok := s.groupAccess(r)
	if !ok {
		writeJSON(w, 200, map[string]any{"empty": true})
		return
	}
	var gname string
	s.db.QueryRow(`SELECT name FROM groups WHERE id=?`, gid).Scan(&gname)
	users, devs := s.groupMembers(gid)
	me, meAt, perr := s.tracker.snapshot(gid)

	out := map[string]any{
		"group":          map[string]any{"id": gid, "name": gname},
		"users":          users,
		"provider_at":    meAt,
		"provider_error": perr,
	}
	var svcs []serviceOut
	if me != nil {
		for _, svc := range services {
			sv, ok := me.Services[svc]
			if !ok || !sv.Linked {
				continue
			}
			so := serviceOut{ID: svc, Plan: me.Plans[svc], KeyPrefix: sv.View.KeyPrefix, Status: sv.View.Status,
				BillingUntil: sv.View.BillingUntil, Stats: sv.View.Stats, Windows: []windowOut{}}
			for _, k := range kinds {
				pw := k.get(&sv.View)
				if !pw.Available {
					continue
				}
				wo := windowOut{Kind: k.id, Used: pw.UsedOfLimit, Remaining: 100 - pw.UsedOfLimit,
					ResetAt: parseTime(pw.ResetAt), LimitPct: pw.LimitPercent, Parts: []part{}}
				if k.id == "5h" {
					wo.SharedRemaining = sv.View.SharedFive
				} else {
					wo.SharedRemaining = sv.View.SharedSeven
				}
				s.fillWindow(gid, svc, k.id, &wo, devs)
				so.Windows = append(so.Windows, wo)
			}
			svcs = append(svcs, so)
		}
	}
	out["services"] = svcs
	writeJSON(w, 200, out)
}

func (s *Server) fillWindow(gid int64, svc, kind string, wo *windowOut, devs map[int64]*devInfo) {
	var wid int64
	err := s.db.QueryRow(`SELECT id, start FROM windows WHERE group_id=? AND service=? AND kind=? AND end_ts IS NULL ORDER BY id DESC LIMIT 1`,
		gid, svc, kind).Scan(&wid, &wo.Start)
	if err != nil {
		wo.Start = now()
		return
	}
	parts := map[int64]*part{}
	rows, _ := s.db.Query(`SELECT device_id, pct FROM attrib WHERE window_id=?`, wid)
	for rows.Next() {
		var dev int64
		var pct float64
		rows.Scan(&dev, &pct)
		switch dev {
		case 0:
			wo.Untracked += pct
		case -1:
			wo.Before += pct
		default:
			parts[dev] = &part{DeviceID: dev, Pct: pct}
		}
	}
	rows.Close()
	rows, _ = s.db.Query(`SELECT device_id, SUM(pct) FROM attrib_log WHERE window_id=? AND over=1 GROUP BY device_id`, wid)
	for rows.Next() {
		var dev int64
		var pct float64
		rows.Scan(&dev, &pct)
		wo.Over += pct
		if parts[dev] == nil {
			parts[dev] = &part{DeviceID: dev}
		}
		parts[dev].Over = pct
	}
	rows.Close()
	ids := deviceIDs(devs)
	if len(ids) > 0 {
		rows, _ = s.db.Query(`SELECT device_id, SUM(cost), SUM(input+output+cr+cw+cw1h), COUNT(*) FROM events
			WHERE tool=? AND ts>=? AND device_id IN (`+ids+`) GROUP BY device_id`, svc, wo.Start)
		for rows.Next() {
			var p part
			rows.Scan(&p.DeviceID, &p.Cost, &p.Tokens, &p.Requests)
			if e := parts[p.DeviceID]; e != nil {
				e.Cost, e.Tokens, e.Requests = p.Cost, p.Tokens, p.Requests
			} else {
				pp := p
				parts[p.DeviceID] = &pp
			}
		}
		rows.Close()
	}
	for id, p := range parts {
		if d := devs[id]; d != nil {
			p.UserID = d.UserID
			wo.Parts = append(wo.Parts, *p)
		}
	}
	sort.Slice(wo.Parts, func(i, j int) bool { return wo.Parts[i].Pct > wo.Parts[j].Pct })

	// Used-percent history for the burn chart (window start .. now).
	rows, _ = s.db.Query(`SELECT ts, used FROM used_history WHERE group_id=? AND service=? AND kind=? AND ts>=? ORDER BY ts`, gid, svc, kind, wo.Start-1)
	for rows.Next() {
		var ts int64
		var u float64
		rows.Scan(&ts, &u)
		wo.History = append(wo.History, [2]float64{float64(ts), u})
	}
	rows.Close()
	// When the untracked growth happened.
	rows, _ = s.db.Query(`SELECT ts, pct FROM attrib_log WHERE window_id=? AND device_id=0 AND pct>0 ORDER BY ts`, wid)
	for rows.Next() {
		var ts int64
		var pct float64
		rows.Scan(&ts, &pct)
		wo.UntrackedAt = append(wo.UntrackedAt, [2]float64{float64(ts), pct})
	}
	rows.Close()
	// Recent resets (planned and unplanned), last 30 days.
	rows, _ = s.db.Query(`SELECT end_ts, reason FROM windows WHERE group_id=? AND service=? AND kind=? AND end_ts IS NOT NULL AND end_ts>? ORDER BY end_ts DESC LIMIT 10`,
		gid, svc, kind, now()-30*86400_000)
	for rows.Next() {
		var ri resetInfo
		rows.Scan(&ri.TS, &ri.Reason)
		wo.Resets = append(wo.Resets, ri)
	}
	rows.Close()
}

func deviceIDs(devs map[int64]*devInfo) string {
	var b strings.Builder
	for id := range devs {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatInt(id, 10))
	}
	return b.String()
}

// ---- usage analytics ----

type agg struct {
	Key       string  `json:"key"`
	Key2      string  `json:"key2,omitempty"`
	Input     int64   `json:"in"`
	Output    int64   `json:"out"`
	CacheRead int64   `json:"cr"`
	CacheW    int64   `json:"cw"`
	CacheW1h  int64   `json:"cw1h"`
	Reasoning int64   `json:"rs"`
	WebSearch int64   `json:"ws"`
	Cost      float64 `json:"cost"`
	Requests  int64   `json:"n"`
	SubCost   float64 `json:"sub_cost"`
	First     int64   `json:"first,omitempty"`
	Last      int64   `json:"last,omitempty"`
}

const aggCols = `SUM(input), SUM(output), SUM(cr), SUM(cw), SUM(cw1h), SUM(rs), SUM(ws), SUM(cost), COUNT(*), SUM(CASE WHEN sub=1 THEN cost ELSE 0 END), MIN(ts), MAX(ts)`

func scanAgg(rows *sql.Rows, keys int) []agg {
	var out []agg
	for rows.Next() {
		var a agg
		var k1, k2 sql.NullString
		dst := []any{&k1}
		if keys == 2 {
			dst = append(dst, &k2)
		}
		dst = append(dst, &a.Input, &a.Output, &a.CacheRead, &a.CacheW, &a.CacheW1h, &a.Reasoning, &a.WebSearch, &a.Cost, &a.Requests, &a.SubCost, &a.First, &a.Last)
		if err := rows.Scan(dst...); err != nil {
			continue
		}
		a.Key, a.Key2 = k1.String, k2.String
		out = append(out, a)
	}
	rows.Close()
	if out == nil {
		out = []agg{}
	}
	return out
}

func (s *Server) handleUsage(w http.ResponseWriter, r *http.Request) {
	gid, ok := s.groupAccess(r)
	if !ok {
		writeErr(w, 404, "no group")
		return
	}
	q := r.URL.Query()
	to, _ := strconv.ParseInt(q.Get("to"), 10, 64)
	from, _ := strconv.ParseInt(q.Get("from"), 10, 64)
	if to <= 0 {
		to = now()
	}
	if from <= 0 {
		from = to - 7*86400_000
	}
	tz, _ := strconv.ParseInt(q.Get("tz"), 10, 64) // minutes east of UTC
	svc := q.Get("service")
	if svc != "codex" {
		svc = "claude"
	}
	// Percents of different windows don't add up: use the weekly one if the
	// service has it, else the 5-hour one.
	kind := "7d"
	if me, _, _ := s.tracker.snapshot(gid); me != nil {
		if sv, ok := me.Services[svc]; ok && !sv.View.SevenDay.Available && sv.View.FiveHour.Available {
			kind = "5h"
		}
	}

	_, devs := s.groupMembers(gid)
	sel := map[int64]*devInfo{}
	uf, _ := strconv.ParseInt(q.Get("user"), 10, 64)
	df, _ := strconv.ParseInt(q.Get("device"), 10, 64)
	for id, d := range devs {
		if (uf == 0 || d.UserID == uf) && (df == 0 || id == df) {
			sel[id] = d
		}
	}
	ids := deviceIDs(sel)
	if ids == "" {
		ids = "-2"
	}
	if uf == 0 && df == 0 {
		ids += ",0" // the untracked part belongs to the whole group
	}
	model := q.Get("model")

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	// ---- percents ----
	pw := `l.device_id IN (` + ids + `) AND l.ts>=? AND l.ts<? AND w.group_id=? AND w.service=? AND w.kind=?`
	pargs := []any{from, to, gid, svc, kind}
	if model != "" {
		pw += ` AND l.model=?`
		pargs = append(pargs, model)
	}
	type pctRow struct {
		Key    string  `json:"key"`
		Key2   string  `json:"key2,omitempty"`
		Pct    float64 `json:"pct"`
		Over   float64 `json:"over"`
		Cost   float64 `json:"cost"`
		First  int64   `json:"first,omitempty"`
		Last   int64   `json:"last,omitempty"`
		Device int64   `json:"device_id,omitempty"`
		Model  string  `json:"model,omitempty"`
	}
	pq := func(groupBy string, keys int, tail string) []pctRow {
		cols := `SUM(CASE WHEN l.over=0 THEN l.pct ELSE 0 END) AS p_, SUM(CASE WHEN l.over=1 THEN l.pct ELSE 0 END) AS o_, SUM(l.cost), MIN(l.ts), MAX(l.ts), MAX(l.device_id), MAX(l.model)`
		rows, err := s.db.QueryContext(ctx, `SELECT `+groupBy+`, `+cols+` FROM attrib_log l JOIN windows w ON w.id=l.window_id WHERE `+pw+` GROUP BY `+groupBy+` `+tail, pargs...)
		out := []pctRow{}
		if err != nil {
			return out
		}
		defer rows.Close()
		for rows.Next() {
			var p pctRow
			var k1, k2 sql.NullString
			dst := []any{&k1}
			if keys == 2 {
				dst = append(dst, &k2)
			}
			dst = append(dst, &p.Pct, &p.Over, &p.Cost, &p.First, &p.Last, &p.Device, &p.Model)
			if rows.Scan(dst...) == nil {
				p.Key, p.Key2 = k1.String, k2.String
				out = append(out, p)
			}
		}
		return out
	}

	// Hourly up to a week, so it is visible at what time spending (and
	// untracked growth) happened.
	span := to - from
	bucket := int64(3600_000)
	if span > 8*86400_000 {
		bucket = 86400_000
	}
	if span <= 6*3600_000 {
		bucket = 10 * 60_000
	}
	off := tz * 60_000
	bexpr := fmt.Sprintf(`(((l.ts+%d)/%d)*%d-%d)`, off, bucket, bucket, off)

	out := map[string]any{
		"from": from, "to": to, "bucket": bucket, "service": svc, "kind": kind,
		"totals":    pq(`'all'`, 1, ``),
		"by_device": pq(`l.device_id`, 1, `ORDER BY p_+o_ DESC`),
		"by_model":  pq(`l.model`, 1, `ORDER BY p_+o_ DESC`),
		"sessions":  pq(`l.session`, 1, `HAVING l.session<>'' ORDER BY p_+o_ DESC LIMIT 20`),
		"series":    pq(bexpr+`, l.device_id`, 2, `ORDER BY 1`),
	}
	// Untracked growth belongs to the whole group; with a user or device
	// selected it is still shown in the chart as context (not in totals).
	if uf != 0 || df != 0 {
		var ua []any
		uw := `l.device_id=0 AND l.ts>=? AND l.ts<? AND w.group_id=? AND w.service=? AND w.kind=?`
		ua = append(ua, from, to, gid, svc, kind)
		urows, err := s.db.QueryContext(ctx, `SELECT `+bexpr+`, SUM(l.pct) FROM attrib_log l JOIN windows w ON w.id=l.window_id WHERE `+uw+` GROUP BY 1 ORDER BY 1`, ua...)
		var us [][2]float64
		if err == nil {
			for urows.Next() {
				var t int64
				var p float64
				urows.Scan(&t, &p)
				us = append(us, [2]float64{float64(t), p})
			}
			urows.Close()
		}
		out["untracked_context"] = us
	}

	// ---- tokens (secondary) ----
	eids := strings.TrimSuffix(ids, ",0")
	where := `device_id IN (` + eids + `) AND ts>=? AND ts<? AND tool=?`
	args := []any{from, to, svc}
	if model != "" {
		where += ` AND model=?`
		args = append(args, model)
	}
	query := func(groupBy string, tail string) []agg {
		rows, err := s.db.QueryContext(ctx, `SELECT `+groupBy+`, `+aggCols+` FROM events WHERE `+where+` GROUP BY `+groupBy+` `+tail, args...)
		if err != nil {
			return []agg{}
		}
		return scanAgg(rows, 1)
	}
	out["tokens"] = map[string]any{
		"totals":    query(`'all'`, ``),
		"by_model":  query(`model`, `ORDER BY 9 DESC`),
		"by_device": query(`device_id`, `ORDER BY 9 DESC`),
		"by_effort": query(`effort`, `ORDER BY 9 DESC`),
	}

	// tool calls
	type callAgg struct {
		Name  string `json:"name"`
		Count int64  `json:"n"`
	}
	calls := []callAgg{}
	rows, err := s.db.QueryContext(ctx, `SELECT name, COUNT(*) FROM calls WHERE device_id IN (`+eids+`) AND ts>=? AND ts<? AND tool=? GROUP BY name ORDER BY 2 DESC`, from, to, svc)
	if err == nil {
		for rows.Next() {
			var c callAgg
			rows.Scan(&c.Name, &c.Count)
			calls = append(calls, c)
		}
		rows.Close()
	}
	out["calls"] = calls
	writeJSON(w, 200, out)
}

// ---- live updates ----

func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	gid, ok := s.groupAccess(r)
	if !ok {
		writeErr(w, 404, "no group")
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, 500, "no streaming")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	fmt.Fprint(w, "retry: 3000\n\n")
	fl.Flush()
	ch := s.hub.subscribe()
	defer s.hub.unsubscribe(ch)
	tick := time.NewTicker(25 * time.Second)
	defer tick.Stop()
	var pending bool
	throttle := time.NewTimer(time.Hour)
	throttle.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case g := <-ch:
			if g == gid && !pending {
				pending = true
				throttle.Reset(700 * time.Millisecond)
			}
		case <-throttle.C:
			pending = false
			fmt.Fprint(w, "data: u\n\n")
			fl.Flush()
		case <-tick.C:
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		}
	}
}

// ---- devices ----

func (s *Server) handleEnrollCode(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	if u.IsAdmin || u.GroupID == 0 {
		writeErr(w, 400, "admin has no devices")
		return
	}
	code := randCode(10)
	exp := time.Now().Add(time.Hour).UnixMilli()
	s.db.Exec(`INSERT INTO enroll(code, user_id, expires) VALUES(?,?,?)`, code, u.ID, exp)
	base := s.cfg.PublicURL
	writeJSON(w, 200, map[string]any{
		"code": code, "expires": exp,
		"sh": fmt.Sprintf("curl -fsSL %s/i/%s | sh", base, code),
		"ps": fmt.Sprintf("irm %s/i/%s/ps | iex", base, code),
	})
}

func (s *Server) deviceAllowed(r *http.Request) (int64, bool) {
	u := userFrom(r)
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var owner int64
	if s.db.QueryRow(`SELECT user_id FROM devices WHERE id=?`, id).Scan(&owner) != nil {
		return 0, false
	}
	return id, u.IsAdmin || owner == u.ID
}

func (s *Server) handleDevicePatch(w http.ResponseWriter, r *http.Request) {
	id, ok := s.deviceAllowed(r)
	if !ok {
		writeErr(w, 403, "forbidden")
		return
	}
	var req struct {
		Name   *string `json:"name"`
		Tray   *bool   `json:"tray"`
		Paused *bool   `json:"paused"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil {
		writeErr(w, 400, "bad json")
		return
	}
	if req.Name != nil {
		n := strings.TrimSpace(*req.Name)
		if n == "" || len(n) > 64 {
			writeErr(w, 400, "bad name")
			return
		}
		s.db.Exec(`UPDATE devices SET name=? WHERE id=?`, n, id)
	}
	if req.Tray != nil {
		s.db.Exec(`UPDATE devices SET tray=? WHERE id=?`, b2i(*req.Tray), id)
	}
	if req.Paused != nil {
		s.db.Exec(`UPDATE devices SET paused=? WHERE id=?`, b2i(*req.Paused), id)
	}
	s.agents.pushConfig(id)
	s.notifyDevice(id)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleDeviceDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := s.deviceAllowed(r)
	if !ok {
		writeErr(w, 403, "forbidden")
		return
	}
	// Keep its history; only the credentials die.
	s.db.Exec(`UPDATE devices SET revoked=1, token_hash='revoked-'||id||'-'||? WHERE id=?`, randHex(8), id)
	s.agents.revoke(id)
	s.notifyDevice(id)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) notifyDevice(id int64) {
	var gid int64
	s.db.QueryRow(`SELECT u.group_id FROM devices d JOIN users u ON u.id=d.user_id WHERE d.id=?`, id).Scan(&gid)
	s.hub.notify(gid)
}

// ---- admin ----

func (s *Server) handleAdminGroups(w http.ResponseWriter, r *http.Request) {
	type uo struct {
		ID      int64  `json:"id"`
		Name    string `json:"name"`
		Devices int    `json:"devices"`
	}
	type gout struct {
		ID      int64  `json:"id"`
		Name    string `json:"name"`
		HasKey  bool   `json:"has_key"`
		KeyHint string `json:"key_hint"`
		Error   string `json:"error,omitempty"`
		Users   []uo   `json:"users"`
	}
	var out []gout
	rows, _ := s.db.Query(`SELECT id, name, provider_key FROM groups ORDER BY id`)
	for rows.Next() {
		var g gout
		var key string
		rows.Scan(&g.ID, &g.Name, &key)
		g.HasKey = key != ""
		if len(key) > 11 {
			g.KeyHint = key[:11] + "…"
		}
		g.Users = []uo{}
		out = append(out, g)
	}
	rows.Close()
	for i := range out {
		_, _, out[i].Error = s.tracker.snapshot(out[i].ID)
		rows, _ := s.db.Query(`SELECT u.id, u.name, (SELECT COUNT(*) FROM devices d WHERE d.user_id=u.id AND d.revoked=0) FROM users u WHERE group_id=? ORDER BY id`, out[i].ID)
		for rows.Next() {
			var u uo
			rows.Scan(&u.ID, &u.Name, &u.Devices)
			out[i].Users = append(out[i].Users, u)
		}
		rows.Close()
	}
	if out == nil {
		out = []gout{}
	}
	writeJSON(w, 200, out)
}

func (s *Server) checkProviderKey(ctx context.Context, key string) error {
	if key == "" {
		return nil
	}
	c := newProvClient(s.cfg.ProviderURL, key)
	if err := c.login(ctx); err != nil {
		return err
	}
	_, _, err := c.me(ctx)
	return err
}

func (s *Server) handleAdminGroupCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name        string `json:"name"`
		ProviderKey string `json:"provider_key"`
	}
	json.NewDecoder(r.Body).Decode(&req)
	req.Name, req.ProviderKey = strings.TrimSpace(req.Name), strings.TrimSpace(req.ProviderKey)
	if req.Name == "" {
		writeErr(w, 400, "name required")
		return
	}
	if err := s.checkProviderKey(r.Context(), req.ProviderKey); err != nil {
		writeErr(w, 400, "provider key: "+err.Error())
		return
	}
	res, err := s.db.Exec(`INSERT INTO groups(name, provider_key, created) VALUES(?,?,?)`, req.Name, req.ProviderKey, now())
	if err != nil {
		writeErr(w, 400, "group exists")
		return
	}
	id, _ := res.LastInsertId()
	s.tracker.sync()
	writeJSON(w, 201, map[string]any{"id": id})
}

func (s *Server) handleAdminGroupPatch(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Name        *string `json:"name"`
		ProviderKey *string `json:"provider_key"`
	}
	json.NewDecoder(r.Body).Decode(&req)
	if req.Name != nil && strings.TrimSpace(*req.Name) != "" {
		s.db.Exec(`UPDATE groups SET name=? WHERE id=?`, strings.TrimSpace(*req.Name), id)
	}
	if req.ProviderKey != nil {
		k := strings.TrimSpace(*req.ProviderKey)
		if err := s.checkProviderKey(r.Context(), k); err != nil {
			writeErr(w, 400, "provider key: "+err.Error())
			return
		}
		s.db.Exec(`UPDATE groups SET provider_key=? WHERE id=?`, k, id)
		s.tracker.sync()
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleAdminGroupDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rows, _ := s.db.Query(`SELECT d.id FROM devices d JOIN users u ON u.id=d.user_id WHERE u.group_id=?`, id)
	var devs []int64
	for rows.Next() {
		var d int64
		rows.Scan(&d)
		devs = append(devs, d)
	}
	rows.Close()
	s.db.Exec(`DELETE FROM groups WHERE id=?`, id)
	for _, d := range devs {
		s.agents.revoke(d)
	}
	s.tracker.sync()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleAdminUserCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		GroupID int64  `json:"group_id"`
		Name    string `json:"name"`
	}
	json.NewDecoder(r.Body).Decode(&req)
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || req.GroupID == 0 {
		writeErr(w, 400, "name and group required")
		return
	}
	key := "slc-" + randHex(20)
	res, err := s.db.Exec(`INSERT INTO users(group_id, name, key_hash, created) VALUES(?,?,?,?)`, req.GroupID, req.Name, hashKey(key), now())
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	id, _ := res.LastInsertId()
	s.hub.notify(req.GroupID)
	writeJSON(w, 201, map[string]any{"id": id, "key": key})
}

func (s *Server) handleAdminUserPatch(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Name    *string `json:"name"`
		GroupID *int64  `json:"group_id"`
	}
	json.NewDecoder(r.Body).Decode(&req)
	if req.Name != nil && strings.TrimSpace(*req.Name) != "" {
		s.db.Exec(`UPDATE users SET name=? WHERE id=? AND is_admin=0`, strings.TrimSpace(*req.Name), id)
	}
	if req.GroupID != nil {
		s.db.Exec(`UPDATE users SET group_id=? WHERE id=? AND is_admin=0`, *req.GroupID, id)
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleAdminUserKey(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	key := "slc-" + randHex(20)
	res, _ := s.db.Exec(`UPDATE users SET key_hash=? WHERE id=?`, hashKey(key), id)
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, 404, "no user")
		return
	}
	s.db.Exec(`DELETE FROM sessions WHERE user_id=?`, id)
	writeJSON(w, 200, map[string]any{"key": key})
}

func (s *Server) handleAdminUserDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rows, _ := s.db.Query(`SELECT id FROM devices WHERE user_id=?`, id)
	var devs []int64
	for rows.Next() {
		var d int64
		rows.Scan(&d)
		devs = append(devs, d)
	}
	rows.Close()
	s.db.Exec(`DELETE FROM users WHERE id=? AND is_admin=0`, id)
	for _, d := range devs {
		s.agents.revoke(d)
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// statusLinesFor is what the tray window of one device shows: the limits of
// its group and how much of them this device spent.
func (s *Server) statusLinesFor(gid, dev int64) []proto.StatusLine {
	me, _, _ := s.tracker.snapshot(gid)
	if me == nil {
		return nil
	}
	var out []proto.StatusLine
	for _, svc := range services {
		sv, ok := me.Services[svc]
		if !ok || !sv.Linked {
			continue
		}
		for _, k := range kinds {
			pw := k.get(&sv.View)
			if !pw.Available {
				continue
			}
			l := proto.StatusLine{Service: svc, Kind: k.id, Left: 100 - pw.UsedOfLimit, ResetAt: parseTime(pw.ResetAt), Plan: me.Plans[svc]}
			var wid int64
			if s.db.QueryRow(`SELECT id FROM windows WHERE group_id=? AND service=? AND kind=? AND end_ts IS NULL ORDER BY id DESC LIMIT 1`, gid, svc, k.id).Scan(&wid) == nil {
				s.db.QueryRow(`SELECT COALESCE(SUM(pct),0) FROM attrib WHERE window_id=? AND device_id=?`, wid, dev).Scan(&l.Device)
				s.db.QueryRow(`SELECT COALESCE(SUM(pct),0) FROM attrib_log WHERE window_id=? AND device_id=? AND over=1`, wid, dev).Scan(&l.Over)
			}
			out = append(out, l)
		}
	}
	return out
}
