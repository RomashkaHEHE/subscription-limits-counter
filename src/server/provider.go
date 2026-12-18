package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"sync"
	"time"
)

// ---- provider API (ai.fffq.uk /api/me) ----

type provWindow struct {
	Available       bool     `json:"available"`
	LimitPercent    float64  `json:"limit_percent"`
	UsedPercent     float64  `json:"used_percent"`
	UsedOfLimit     float64  `json:"used_of_limit_percent"`
	ResetAt         *string  `json:"reset_at"`
	Generation      int      `json:"confirmed_reset_generation"`
	RemainingPct    float64  `json:"remaining_percent"`
}

type provView struct {
	Name          string         `json:"name"`
	KeyPrefix     string         `json:"key_prefix"`
	Status        string         `json:"status"`
	LastUsedAt    string         `json:"last_used_at"`
	BillingUntil  string         `json:"billing_expires_at"`
	DaysRemaining int            `json:"subscription_days_remaining"`
	FiveHour      provWindow     `json:"five_hour"`
	SevenDay      provWindow     `json:"seven_day"`
	Stats         map[string]any `json:"stats"`
	SharedFive    *float64       `json:"shared_five_hour_remaining"`
	SharedSeven   *float64       `json:"shared_seven_day_remaining"`
	ActiveKeys    *int           `json:"active_keys"`
	UpdatedAt     string         `json:"updated_at"`
}

type provMe struct {
	Account struct {
		KeyPrefix string `json:"key_prefix"`
		Name      string `json:"name"`
	} `json:"account"`
	Plans    map[string]string `json:"plans"`
	Services map[string]struct {
		Linked bool     `json:"linked"`
		View   provView `json:"view"`
	} `json:"services"`
}

type provClient struct {
	base string
	key  string
	hc   *http.Client
}

func newProvClient(base, key string) *provClient {
	jar, _ := cookiejar.New(nil)
	return &provClient{base: strings.TrimRight(base, "/"), key: key, hc: &http.Client{Jar: jar, Timeout: 20 * time.Second}}
}

func (c *provClient) login(ctx context.Context) error {
	req, _ := http.NewRequestWithContext(ctx, "POST", c.base+"/api/session", nil)
	req.Header.Set("Authorization", "Bearer "+c.key)
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("provider login: HTTP %d", resp.StatusCode)
	}
	return nil
}

var errUnauthorized = errors.New("unauthorized")

func (c *provClient) me(ctx context.Context) (*provMe, []byte, error) {
	get := func() (*provMe, []byte, error) {
		req, _ := http.NewRequestWithContext(ctx, "GET", c.base+"/api/me", nil)
		resp, err := c.hc.Do(req)
		if err != nil {
			return nil, nil, err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			return nil, nil, errUnauthorized
		}
		if resp.StatusCode != 200 {
			return nil, nil, fmt.Errorf("provider /api/me: HTTP %d", resp.StatusCode)
		}
		var m provMe
		if err := json.Unmarshal(body, &m); err != nil {
			return nil, nil, err
		}
		return &m, body, nil
	}
	m, raw, err := get()
	if errors.Is(err, errUnauthorized) {
		if err := c.login(ctx); err != nil {
			return nil, nil, err
		}
		m, raw, err = get()
	}
	return m, raw, err
}

// ---- windows & attribution ----
//
// The provider only reports one number per window: how much of the key's
// share is used. Every time it grows, the growth is split between the
// requests that reached us before we asked the provider (so requests of
// devices working at the same time are split by their estimated cost, and a
// request that arrives late is credited to the next growth instead).
// Once the share is exhausted the percent stops growing while requests still
// go through; those are converted with the window's observed %/$ rate and
// shown as "over the limit".

var kinds = []struct {
	id  string
	dur time.Duration
	get func(*provView) provWindow
}{
	{"5h", 5 * time.Hour, func(v *provView) provWindow { return v.FiveHour }},
	{"7d", 7 * 24 * time.Hour, func(v *provView) provWindow { return v.SevenDay }},
}

var services = []string{"claude", "codex"}

type window struct {
	ID      int64
	ResetAt int64
	Gen     int
	Start   int64
	Used    float64
	AttPct  float64 // percent attributed to devices
	AttCost float64 // estimated cost those devices spent for it
}

// qEntry is spending of one request waiting to be matched with a growth.
type qEntry struct {
	arrived int64
	dev     int64
	model   string
	session string
	cost    float64
}

type groupState struct {
	id      int64
	key     string
	client  *provClient
	me      *provMe
	meAt    int64
	lastErr string
	keys    map[string]bool       // key prefixes of this provider account
	cur     map[string]*window    // service/kind -> open window
	queue   map[string][]*qEntry  // service/kind -> pending spending
	rate    map[string]float64    // service/kind -> %/$ of the previous window
	cancel  context.CancelFunc
}

const queueTTL = 15 * time.Minute

type tracker struct {
	s      *Server
	mu     sync.Mutex
	groups map[int64]*groupState
}

func newTracker(s *Server) *tracker {
	return &tracker{s: s, groups: map[int64]*groupState{}}
}

// sync starts/stops pollers to match the groups table.
func (t *tracker) sync() {
	rows, err := t.s.db.Query(`SELECT id, provider_key FROM groups`)
	if err != nil {
		log.Println("tracker sync:", err)
		return
	}
	want := map[int64]string{}
	for rows.Next() {
		var id int64
		var key string
		rows.Scan(&id, &key)
		want[id] = key
	}
	rows.Close()

	t.mu.Lock()
	defer t.mu.Unlock()
	for id, g := range t.groups {
		if k, ok := want[id]; !ok || k != g.key {
			g.cancel()
			delete(t.groups, id)
		}
	}
	for id, key := range want {
		if _, ok := t.groups[id]; ok || key == "" {
			continue
		}
		ctx, cancel := context.WithCancel(context.Background())
		g := &groupState{
			id: id, key: key, client: newProvClient(t.s.cfg.ProviderURL, key),
			keys: map[string]bool{}, cur: map[string]*window{},
			queue: map[string][]*qEntry{}, rate: map[string]float64{}, cancel: cancel,
		}
		if len(key) > 11 {
			g.keys[key[:11]] = true
		}
		t.loadWindows(g)
		t.groups[id] = g
		go t.pollLoop(ctx, g)
	}
}

func (t *tracker) loadWindows(g *groupState) {
	rows, err := t.s.db.Query(`SELECT id, service, kind, reset_at, generation, start, used, att_pct, att_cost FROM windows WHERE group_id=? AND end_ts IS NULL`, g.id)
	if err == nil {
		for rows.Next() {
			var w window
			var svc, kind string
			rows.Scan(&w.ID, &svc, &kind, &w.ResetAt, &w.Gen, &w.Start, &w.Used, &w.AttPct, &w.AttCost)
			g.cur[svc+"/"+kind] = &w
		}
		rows.Close()
	}
	// rate of the last closed window, for "over the limit" before this one has its own
	rows, err = t.s.db.Query(`SELECT service, kind, att_pct/att_cost FROM windows w WHERE group_id=? AND end_ts IS NOT NULL AND att_cost>0
		AND id=(SELECT MAX(id) FROM windows x WHERE x.group_id=w.group_id AND x.service=w.service AND x.kind=w.kind AND x.end_ts IS NOT NULL AND x.att_cost>0)`, g.id)
	if err == nil {
		for rows.Next() {
			var svc, kind string
			var r float64
			rows.Scan(&svc, &kind, &r)
			g.rate[svc+"/"+kind] = r
		}
		rows.Close()
	}
}

func (t *tracker) pollLoop(ctx context.Context, g *groupState) {
	if raw := t.loadSnapshot(g.id); raw != nil {
		var m provMe
		if json.Unmarshal(raw, &m) == nil {
			t.mu.Lock()
			g.me = &m
			t.mu.Unlock()
		}
	}
	for {
		t.pollOnce(ctx, g)
		select {
		case <-ctx.Done():
			return
		case <-time.After(t.s.cfg.PollEvery):
		}
	}
}

func (t *tracker) loadSnapshot(gid int64) []byte {
	var s string
	if t.s.db.QueryRow(`SELECT json FROM snapshots WHERE group_id=?`, gid).Scan(&s) != nil {
		return nil
	}
	return []byte(s)
}

func parseTime(s *string) int64 {
	if s == nil || *s == "" {
		return 0
	}
	tm, err := time.Parse(time.RFC3339Nano, *s)
	if err != nil {
		return 0
	}
	return tm.UnixMilli()
}

func (t *tracker) pollOnce(ctx context.Context, g *groupState) {
	// Everything that reached us before this moment is already counted by the provider.
	cutoff := now()
	m, raw, err := g.client.me(ctx)
	if ctx.Err() != nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if err != nil {
		if g.lastErr != err.Error() {
			log.Printf("group %d: provider poll: %v", g.id, err)
		}
		g.lastErr = err.Error()
		return
	}
	g.lastErr = ""
	g.me, g.meAt = m, now()
	t.s.db.Exec(`INSERT INTO snapshots(group_id, ts, json) VALUES(?,?,?) ON CONFLICT(group_id) DO UPDATE SET ts=excluded.ts, json=excluded.json`, g.id, g.meAt, string(raw))

	// Agents may be configured with the account key or a per-service key.
	if m.Account.KeyPrefix != "" {
		g.keys[m.Account.KeyPrefix] = true
	}
	changed := false
	for _, svc := range services {
		s, ok := m.Services[svc]
		if !ok || !s.Linked {
			continue
		}
		if s.View.KeyPrefix != "" {
			g.keys[s.View.KeyPrefix] = true
		}
		for _, k := range kinds {
			pw := k.get(&s.View)
			if !pw.Available {
				continue
			}
			if t.updateWindow(g, svc, k.id, k.dur, pw, g.meAt, cutoff) {
				changed = true
			}
		}
	}
	// Spending the provider never reflected within queueTTL is dropped.
	for key, q := range g.queue {
		keep := q[:0]
		for _, e := range q {
			if g.meAt-e.arrived < queueTTL.Milliseconds() {
				keep = append(keep, e)
			}
		}
		g.queue[key] = keep
	}
	if changed {
		t.s.hub.notify(g.id)
	}
}

// updateWindow tracks one service/kind window. Returns true if something changed.
func (t *tracker) updateWindow(g *groupState, svc, kind string, dur time.Duration, pw provWindow, ts, cutoff int64) bool {
	key := svc + "/" + kind
	used := pw.UsedOfLimit
	resetAt := parseTime(pw.ResetAt)
	cur := g.cur[key]
	db := t.s.db

	open := func(start int64, firstUsed float64, reason string) *window {
		res, err := db.Exec(`INSERT INTO windows(group_id, service, kind, reset_at, generation, start, used, first_used, reason) VALUES(?,?,?,?,?,?,?,?,?)`,
			g.id, svc, kind, resetAt, pw.Generation, start, used, firstUsed, reason)
		if err != nil {
			log.Println("open window:", err)
			return nil
		}
		id, _ := res.LastInsertId()
		w := &window{ID: id, ResetAt: resetAt, Gen: pw.Generation, Start: start, Used: used}
		g.cur[key] = w
		return w
	}

	if cur == nil {
		start := ts
		if resetAt > 0 && resetAt-dur.Milliseconds() < ts {
			start = resetAt - dur.Milliseconds()
		}
		w := open(start, used, "first")
		if w != nil && used > 0 {
			// Spent before monitoring started: nobody can be blamed.
			db.Exec(`INSERT INTO attrib(window_id, device_id, pct) VALUES(?,-1,?)`, w.ID, used)
		}
		t.history(g.id, svc, kind, ts, used)
		return true
	}

	// Reset detection.
	reason := ""
	switch {
	case pw.Generation != cur.Gen:
		reason = "generation"
	case cur.ResetAt > 0 && ts >= cur.ResetAt-60_000 && resetAt != cur.ResetAt:
		reason = "planned"
	case used < cur.Used-0.5:
		reason = "unplanned"
	case resetAt > 0 && cur.ResetAt > 0 && abs64(resetAt-cur.ResetAt) > 10*60_000:
		reason = "rescheduled"
	}
	prevUsed := cur.Used
	if reason != "" {
		start := ts
		if reason == "planned" && cur.ResetAt > 0 && cur.ResetAt <= ts {
			start = cur.ResetAt
		}
		if cur.AttCost > 0 {
			g.rate[key] = cur.AttPct / cur.AttCost
		}
		db.Exec(`UPDATE windows SET end_ts=?, reason=CASE WHEN reason='' THEN ? ELSE reason END WHERE id=?`, ts, reason, cur.ID)
		log.Printf("group %d %s: window reset (%s), used %.2f -> %.2f", g.id, key, reason, cur.Used, used)
		cur = open(start, 0, reason)
		if cur == nil {
			return false
		}
		prevUsed = 0
	} else if resetAt != cur.ResetAt && resetAt > 0 {
		cur.ResetAt = resetAt
		db.Exec(`UPDATE windows SET reset_at=? WHERE id=?`, resetAt, cur.ID)
	}

	delta := used - prevUsed
	switch {
	case delta > 1e-9:
		t.attribute(g, key, cur, delta, cutoff, false)
	case used >= 99.95:
		t.attribute(g, key, cur, 0, cutoff, true)
	}
	if used != cur.Used || reason != "" {
		cur.Used = used
		db.Exec(`UPDATE windows SET used=? WHERE id=?`, used, cur.ID)
		t.history(g.id, svc, kind, ts, used)
		return true
	}
	return false
}

func (t *tracker) history(gid int64, svc, kind string, ts int64, used float64) {
	t.s.db.Exec(`INSERT INTO used_history(group_id, service, kind, ts, used) VALUES(?,?,?,?,?)`, gid, svc, kind, ts, used)
}

// attribute matches a growth of the provider's percent (or, with over=true,
// spending past the exhausted share) with the requests that arrived before cutoff.
func (t *tracker) attribute(g *groupState, key string, w *window, delta float64, cutoff int64, over bool) {
	q := g.queue[key]
	var taken, rest []*qEntry
	var total float64
	for _, e := range q {
		if e.arrived <= cutoff {
			taken = append(taken, e)
			total += e.cost
		} else {
			rest = append(rest, e)
		}
	}
	g.queue[key] = rest
	db := t.s.db
	ts := now()
	if over {
		if total <= 0 {
			return
		}
		rate := g.rate[key]
		if w.AttCost > 0 {
			rate = w.AttPct / w.AttCost
		}
		delta = total * rate // 0 if no rate is known yet: the cost is still logged
	} else if total <= 0 {
		db.Exec(`INSERT INTO attrib(window_id, device_id, pct) VALUES(?,0,?) ON CONFLICT(window_id, device_id) DO UPDATE SET pct=pct+excluded.pct`, w.ID, delta)
		db.Exec(`INSERT INTO attrib_log(window_id, ts, device_id, model, session, pct, cost, over) VALUES(?,?,0,'','',?,0,0)`, w.ID, ts, delta)
		return
	}
	// one row per device/model/session
	type k3 struct {
		dev            int64
		model, session string
	}
	agg := map[k3]float64{}
	perDev := map[int64]float64{}
	for _, e := range taken {
		agg[k3{e.dev, e.model, e.session}] += e.cost
		perDev[e.dev] += e.cost
	}
	tx, err := db.Begin()
	if err != nil {
		return
	}
	for k, c := range agg {
		tx.Exec(`INSERT INTO attrib_log(window_id, ts, device_id, model, session, pct, cost, over) VALUES(?,?,?,?,?,?,?,?)`,
			w.ID, ts, k.dev, k.model, k.session, delta*c/total, c, b2i(over))
	}
	if !over {
		for dev, c := range perDev {
			tx.Exec(`INSERT INTO attrib(window_id, device_id, pct) VALUES(?,?,?) ON CONFLICT(window_id, device_id) DO UPDATE SET pct=pct+excluded.pct`, w.ID, dev, delta*c/total)
		}
		w.AttPct += delta
		w.AttCost += total
		tx.Exec(`UPDATE windows SET att_pct=?, att_cost=? WHERE id=?`, w.AttPct, w.AttCost, w.ID)
	}
	tx.Commit()
}

// addCost queues live spending of a device for attribution.
func (t *tracker) addCost(gid, dev int64, svc, kp, model, session string, cost float64) {
	if cost <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	g := t.groups[gid]
	if g == nil {
		return
	}
	// A key of another provider account must not eat this group's share.
	if kp != "" && len(g.keys) > 0 && !g.keys[kp] {
		return
	}
	ts := now()
	for _, k := range kinds {
		key := svc + "/" + k.id
		g.queue[key] = append(g.queue[key], &qEntry{arrived: ts, dev: dev, model: model, session: session, cost: cost})
	}
}

func (t *tracker) snapshot(gid int64) (*provMe, int64, string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	g := t.groups[gid]
	if g == nil {
		return nil, 0, ""
	}
	return g.me, g.meAt, g.lastErr
}

func abs64(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}
