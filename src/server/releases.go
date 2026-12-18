package server

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"slc/internal/proto"
)

// Agent releases live in <data>/releases/<version>/ with a current.json that
// names the active one. They come from GitHub releases of the public repo
// (built by CI from the open source) or are copied in by hand.

type relFile struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

type relManifest struct {
	Version string             `json:"version"`
	Files   map[string]relFile `json:"files"` // "windows_amd64" -> file
}

type releases struct {
	s       *Server
	dir     string
	mu      sync.RWMutex
	cur     relManifest
	mtime   time.Time
	trigger chan struct{}
}

func newReleases(s *Server) *releases {
	r := &releases{s: s, dir: filepath.Join(s.cfg.DataDir, "releases"), trigger: make(chan struct{}, 1)}
	os.MkdirAll(r.dir, 0o755)
	r.reload()
	return r
}

func (r *releases) currentVersion() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.cur.Version
}

func (r *releases) reload() bool {
	p := filepath.Join(r.dir, "current.json")
	st, err := os.Stat(p)
	if err != nil || st.ModTime().Equal(r.mtime) {
		return false
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return false
	}
	var m relManifest
	if json.Unmarshal(b, &m) != nil {
		return false
	}
	r.mu.Lock()
	changed := m.Version != r.cur.Version
	r.cur, r.mtime = m, st.ModTime()
	r.mu.Unlock()
	if changed {
		log.Printf("agent release %s active", m.Version)
	}
	return changed
}

func (r *releases) updateFor(osArch string) *proto.Update {
	r.mu.RLock()
	defer r.mu.RUnlock()
	f, ok := r.cur.Files[osArch]
	if !ok {
		return nil
	}
	return &proto.Update{Version: r.cur.Version, URL: fmt.Sprintf("%s/dl/%s/%s", r.s.cfg.PublicURL, r.cur.Version, f.Name), SHA256: f.SHA256}
}

func (r *releases) loop(ctx context.Context) {
	local := time.NewTicker(10 * time.Second)
	defer local.Stop()
	remote := time.NewTicker(3 * time.Minute)
	defer remote.Stop()
	check := func() {
		if r.s.cfg.GitHubRepo == "" {
			return
		}
		if err := r.fetchGitHub(ctx); err != nil {
			log.Println("github release check:", err)
		}
	}
	check()
	for {
		select {
		case <-ctx.Done():
			return
		case <-local.C:
		case <-remote.C:
			check()
		case <-r.trigger:
			check()
		}
		if r.reload() {
			r.s.agents.offerUpdates()
		}
	}
}

var safeName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func (r *releases) fetchGitHub(ctx context.Context) error {
	hc := &http.Client{Timeout: 2 * time.Minute}
	get := func(url string) (*http.Response, error) {
		req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "slc-server")
		resp, err := hc.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != 200 {
			resp.Body.Close()
			return nil, fmt.Errorf("GET %s: HTTP %d", url, resp.StatusCode)
		}
		return resp, nil
	}
	resp, err := get("https://api.github.com/repos/" + r.s.cfg.GitHubRepo + "/releases/latest")
	if err != nil {
		return err
	}
	var rel struct {
		Tag    string `json:"tag_name"`
		Assets []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	err = json.NewDecoder(resp.Body).Decode(&rel)
	resp.Body.Close()
	if err != nil {
		return err
	}
	if rel.Tag == "" || !safeName.MatchString(rel.Tag) || rel.Tag == r.currentVersion() {
		return nil
	}
	urls := map[string]string{}
	for _, a := range rel.Assets {
		urls[a.Name] = a.URL
	}
	if urls["checksums.txt"] == "" {
		return fmt.Errorf("release %s has no checksums.txt", rel.Tag)
	}
	resp, err = get(urls["checksums.txt"])
	if err != nil {
		return err
	}
	sums := map[string]string{}
	sc := bufio.NewScanner(io.LimitReader(resp.Body, 1<<20))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 {
			sums[strings.TrimPrefix(f[1], "*")] = strings.ToLower(f[0])
		}
	}
	resp.Body.Close()

	dir := filepath.Join(r.dir, rel.Tag)
	os.MkdirAll(dir, 0o755)
	m := relManifest{Version: rel.Tag, Files: map[string]relFile{}}
	re := regexp.MustCompile(`^slc-agent_([a-z]+)_([a-z0-9]+)(\.exe)?$`)
	for name, sum := range sums {
		mm := re.FindStringSubmatch(name)
		if mm == nil || urls[name] == "" {
			continue
		}
		path := filepath.Join(dir, name)
		if have, _ := fileSHA(path); have != sum {
			resp, err := get(urls[name])
			if err != nil {
				return err
			}
			tmp := path + ".part"
			f, _ := os.Create(tmp)
			h := sha256.New()
			_, err = io.Copy(io.MultiWriter(f, h), resp.Body)
			resp.Body.Close()
			f.Close()
			if err != nil {
				return err
			}
			if hex.EncodeToString(h.Sum(nil)) != sum {
				os.Remove(tmp)
				return fmt.Errorf("%s: checksum mismatch", name)
			}
			os.Rename(tmp, path)
		}
		m.Files[mm[1]+"_"+mm[2]] = relFile{Name: name, SHA256: sum}
	}
	if len(m.Files) == 0 {
		return fmt.Errorf("release %s has no agent binaries", rel.Tag)
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	tmp := filepath.Join(r.dir, "current.json.tmp")
	os.WriteFile(tmp, b, 0o644)
	return os.Rename(tmp, filepath.Join(r.dir, "current.json"))
}

func fileSHA(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (r *releases) handleLatest(w http.ResponseWriter, req *http.Request) {
	u := r.updateFor(req.PathValue("os") + "_" + req.PathValue("arch"))
	if u == nil {
		http.Error(w, "no build for this platform", 404)
		return
	}
	http.Redirect(w, req, u.URL, http.StatusFound)
}

func (r *releases) handleFile(w http.ResponseWriter, req *http.Request) {
	v, f := req.PathValue("version"), req.PathValue("file")
	if !safeName.MatchString(v) || !safeName.MatchString(f) {
		http.NotFound(w, req)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeFile(w, req, filepath.Join(r.dir, v, f))
}

func (r *releases) handleHook(w http.ResponseWriter, req *http.Request) {
	tok := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	if r.s.cfg.ReleaseToken == "" || subtle.ConstantTimeCompare([]byte(tok), []byte(r.s.cfg.ReleaseToken)) != 1 {
		writeErr(w, 403, "forbidden")
		return
	}
	// GitHub's "latest release" API lags a little behind the release itself:
	// keep asking for a couple of minutes until the version changes.
	go func(before string) {
		for i := 0; i < 12 && r.currentVersion() == before; i++ {
			select {
			case r.trigger <- struct{}{}:
			default:
			}
			time.Sleep(10 * time.Second)
		}
	}(r.currentVersion())
	writeJSON(w, 202, map[string]bool{"ok": true})
}

func (r *releases) handleVersion(w http.ResponseWriter, req *http.Request) {
	writeJSON(w, 200, map[string]string{"version": r.currentVersion()})
}
