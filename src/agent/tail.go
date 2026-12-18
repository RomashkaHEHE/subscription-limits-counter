package agent

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// The tailer polls instead of using OS file watchers: a few dozen stat()
// calls every two seconds cost nothing, work the same on every OS, and need
// no file descriptor per watched file (kqueue on macOS would).

const (
	tickEvery    = 2 * time.Second
	fullRescan   = 60 * time.Second
	hotWindow    = 8 * 24 * time.Hour
	historyDepth = 7 * 24 * time.Hour
	maxReadTick  = 16 << 20 // bytes per file per round
	maxBatch     = 500      // events per batch
)

type fileState struct {
	Kind  string  `json:"k"` // claude | codex
	Off   int64   `json:"o"` // next byte to read
	Size  int64   `json:"z"` // size when last seen
	MTime int64   `json:"t"` // unix ms
	Lazy  bool    `json:"l,omitempty"`
	Ctx   fileCtx `json:"x"`
}

type persisted struct {
	Files map[string]*fileState `json:"files"`
}

type dirState struct {
	mtime   time.Time
	listed  bool
	subdirs []string
	files   []string
}

type tailer struct {
	cfg   *Config
	mu    sync.Mutex
	files map[string]*fileState // committed state
	dirs  map[string]*dirState
	last  time.Time // last full rescan
	dirty bool
}

func newTailer(cfg *Config) *tailer {
	t := &tailer{cfg: cfg, files: map[string]*fileState{}, dirs: map[string]*dirState{}}
	if b, err := os.ReadFile(statePath()); err == nil {
		var p persisted
		if json.Unmarshal(b, &p) == nil && p.Files != nil {
			t.files = p.Files
		}
	}
	return t
}

func (t *tailer) hosts() []string {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	return t.cfg.ProviderHosts
}

// classify decides what to do with an event at time ts: live, history or drop.
func (t *tailer) classify(ts int64) (backfill, keep bool) {
	if ts >= t.cfg.Since {
		return false, true
	}
	if t.cfg.Backfill && ts >= t.cfg.Since-historyDepth.Milliseconds() {
		return true, true
	}
	return false, false
}

func (t *tailer) roots() map[string]string {
	return map[string]string{
		filepath.Join(claudeDir(), "projects"): "claude",
		filepath.Join(codexHome(), "sessions"): "codex",
	}
}

// scan refreshes the directory tree and file sizes. Cheap: it stats hot
// directories every round and lists everything once a minute.
func (t *tailer) scan() {
	full := time.Since(t.last) > fullRescan
	if full {
		t.last = time.Now()
	}
	cutoff := time.Now().Add(-hotWindow)
	for root, kind := range t.roots() {
		t.scanDir(root, kind, full, cutoff, 0)
	}
	if full {
		// forget files that vanished
		for p := range t.files {
			if _, err := os.Stat(p); os.IsNotExist(err) {
				delete(t.files, p)
				t.dirty = true
			}
		}
	}
}

func (t *tailer) scanDir(dir, kind string, full bool, cutoff time.Time, depth int) {
	if depth > 5 {
		return
	}
	st, err := os.Stat(dir)
	if err != nil {
		delete(t.dirs, dir)
		return
	}
	d := t.dirs[dir]
	if d == nil {
		d = &dirState{}
		t.dirs[dir] = d
	}
	if d.listed && st.ModTime().Equal(d.mtime) && !full {
		// Unchanged directory: only hot subdirectories and hot files.
		for _, sub := range d.subdirs {
			if sd := t.dirs[sub]; sd != nil && sd.mtime.After(cutoff) {
				t.scanDir(sub, kind, false, cutoff, depth+1)
			}
		}
		for _, p := range d.files {
			if f := t.files[p]; f != nil && f.MTime >= cutoff.UnixMilli() {
				if info, err := os.Stat(p); err == nil {
					t.seeFile(p, kind, info.Size(), info.ModTime())
				}
			}
		}
		return
	}
	d.mtime, d.listed = st.ModTime(), true
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	d.subdirs, d.files = d.subdirs[:0], d.files[:0]
	for _, e := range ents {
		p := filepath.Join(dir, e.Name())
		if e.IsDir() {
			d.subdirs = append(d.subdirs, p)
			t.scanDir(p, kind, full, cutoff, depth+1)
			continue
		}
		if !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		d.files = append(d.files, p)
		t.seeFile(p, kind, info.Size(), info.ModTime())
	}
}

func (t *tailer) seeFile(p, kind string, size int64, mtime time.Time) {
	f := t.files[p]
	if f == nil {
		f = &fileState{Kind: kind, Size: size, MTime: mtime.UnixMilli()}
		// Old untouched files are not read until they change (a resumed session).
		f.Lazy = mtime.Before(time.Unix(0, t.cfg.Since*int64(time.Millisecond)).Add(-historyDepth)) || (!t.cfg.Backfill && mtime.UnixMilli() < t.cfg.Since)
		t.files[p] = f
		t.dirty = true
		return
	}
	if f.Size != size || f.MTime != mtime.UnixMilli() {
		f.Size, f.MTime = size, mtime.UnixMilli()
		f.Lazy = false
		t.dirty = true
	}
	if size < f.Off { // truncated or rewritten
		f.Off, f.Ctx = 0, fileCtx{}
	}
}

// pending lists files with unread bytes.
func (t *tailer) pending() []string {
	var out []string
	for p, f := range t.files {
		if !f.Lazy && f.Off < f.Size {
			out = append(out, p)
		}
	}
	return out
}

// readBatch parses unread lines. It returns the new states without
// committing them: offsets advance only after the server acknowledged.
func (t *tailer) readBatch() (parsed, map[string]*fileState, bool) {
	var out parsed
	next := map[string]*fileState{}
	more := false
	for _, p := range t.pending() {
		if len(out.events) >= maxBatch {
			more = true
			break
		}
		f := *t.files[p]
		if t.readFile(p, &f, &out) {
			more = true
		}
		next[p] = &f
	}
	return out, next, more
}

func (t *tailer) readFile(path string, f *fileState, out *parsed) (more bool) {
	fh, err := os.Open(path)
	if err != nil {
		return false
	}
	defer fh.Close()
	if _, err := fh.Seek(f.Off, io.SeekStart); err != nil {
		return false
	}
	r := bufio.NewReaderSize(fh, 256<<10)
	var read int64
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			buf = append(buf, chunk...)
			continue
		}
		if err != nil { // EOF: an incomplete last line waits for the next round
			return false
		}
		line := chunk
		if len(buf) > 0 {
			buf = append(buf, chunk...)
			line = buf
		}
		n := int64(len(line))
		if f.Kind == "claude" {
			t.parseClaude(line, &f.Ctx, out)
		} else {
			t.parseCodex(line, &f.Ctx, out)
		}
		buf = buf[:0]
		f.Off += n
		read += n
		if read >= maxReadTick || len(out.events) >= maxBatch {
			return true
		}
	}
}

func (t *tailer) commit(next map[string]*fileState) {
	for p, f := range next {
		if cur := t.files[p]; cur != nil {
			// size/mtime may have moved on meanwhile; keep the newest
			f.Size, f.MTime, f.Lazy = max(f.Size, cur.Size), max(f.MTime, cur.MTime), false
		}
		t.files[p] = f
	}
	t.dirty = true
}

func (t *tailer) save() {
	if !t.dirty {
		return
	}
	if writeFileAtomic(statePath(), persisted{Files: t.files}, 0o600) == nil {
		t.dirty = false
	}
}
