package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"slc/internal/proto"
)

// Updates are pushed by the server the moment a release is published. The
// new binary is downloaded next to the current one, verified against the
// SHA-256 the server announced, swapped in and started; no user action.

func exePath() string {
	p, err := os.Executable()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

func downloadUpdate(u *proto.Update) error {
	exe := exePath()
	if exe == "" {
		return fmt.Errorf("unknown executable path")
	}
	hc := &http.Client{Timeout: 5 * time.Minute}
	resp, err := hc.Get(u.URL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	tmp := exe + ".new"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, 200<<20))
	f.Close()
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != u.SHA256 {
		os.Remove(tmp)
		return fmt.Errorf("checksum mismatch: %s", got)
	}
	return nil
}

// applyUpdate swaps the verified binary in. A running .exe cannot be
// overwritten on Windows but can be renamed, so the old one moves aside.
func applyUpdate(u *proto.Update) error {
	exe := exePath()
	tmp := exe + ".new"
	if runtime.GOOS == "windows" {
		old := exe + ".old"
		os.Remove(old)
		if err := os.Rename(exe, old); err != nil {
			return err
		}
		if err := os.Rename(tmp, exe); err != nil {
			os.Rename(old, exe)
			return err
		}
		return nil
	}
	return os.Rename(tmp, exe)
}

// CleanupOld removes the binary left behind by a Windows update.
func CleanupOld() {
	if exe := exePath(); exe != "" {
		os.Remove(exe + ".old")
		os.Remove(exe + ".new")
	}
}
