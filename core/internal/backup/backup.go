// Package backup copies Uniq's data folder (memory, chats, tasks, settings) to
// the always-on Pi every night. The laptop serves a zip on its phone port; the
// relay on the Pi fetches it with its own token and keeps the last 14.
package backup

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	Header = "X-Uniq-Backup" // carries the backup token
	Path   = "/api/backup"
	Keep   = 14
	// Every is how often the Pi looks; it fetches when the newest copy is older than Age
	// (so a laptop that sleeps at night is backed up the next time it is on).
	Every = time.Hour
	Age   = 20 * time.Hour
)

// files: everything Uniq keeps is JSON in the data folder.
var fileRe = regexp.MustCompile(`^[a-z0-9_-]+\.json$`)

// Zip packs the data folder's JSON files.
func Zip(dataDir string, w io.Writer) (int, error) {
	ents, err := os.ReadDir(dataDir)
	if err != nil {
		return 0, err
	}
	zw := zip.NewWriter(w)
	n := 0
	for _, e := range ents {
		if !e.Type().IsRegular() || !fileRe.MatchString(e.Name()) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dataDir, e.Name()))
		if err != nil {
			return n, err
		}
		info, _ := e.Info()
		h, _ := zip.FileInfoHeader(info)
		h.Name, h.Method = e.Name(), zip.Deflate
		f, err := zw.CreateHeader(h)
		if err != nil {
			return n, err
		}
		f.Write(b)
		n++
	}
	return n, zw.Close()
}

// Restore puts a backup's files into dataDir. Files it replaces are kept
// next to them as <name>.before-restore. Run it with Uniq stopped.
func Restore(zipPath, dataDir string) ([]string, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	var done []string
	for _, f := range zr.File {
		if !fileRe.MatchString(f.Name) { // never a path: no ../ tricks
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return done, err
		}
		b, err := io.ReadAll(io.LimitReader(rc, 512<<20))
		rc.Close()
		if err != nil {
			return done, err
		}
		dst := filepath.Join(dataDir, f.Name)
		if _, err := os.Stat(dst); err == nil {
			os.Rename(dst, dst+".before-restore")
		}
		if err := os.WriteFile(dst, b, 0o600); err != nil {
			return done, err
		}
		done = append(done, f.Name)
	}
	if len(done) == 0 {
		return nil, errors.New("no Uniq files in that zip")
	}
	return done, nil
}

// Newest is the time of the newest backup in dir (zero if none).
func Newest(dir string) time.Time {
	var t time.Time
	for _, p := range list(dir) {
		if fi, err := os.Stat(p); err == nil && fi.ModTime().After(t) {
			t = fi.ModTime()
		}
	}
	return t
}

func list(dir string) []string {
	m, _ := filepath.Glob(filepath.Join(dir, "uniq-*.zip"))
	sort.Strings(m) // names hold the date, so this is oldest first
	return m
}

// Fetch gets one backup from the laptop into dir and drops all but the newest Keep.
func Fetch(ctx context.Context, client *http.Client, laptop *url.URL, token, dir string, now time.Time) (string, error) {
	u := *laptop
	u.Path = Path
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set(Header, token)
	r, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		msg, _ := io.ReadAll(io.LimitReader(r.Body, 300))
		return "", fmt.Errorf("laptop answered %s: %s", r.Status, strings.TrimSpace(string(msg)))
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, 1<<30))
	if err != nil {
		return "", err
	}
	if _, err := zip.NewReader(bytes.NewReader(b), int64(len(b))); err != nil {
		return "", fmt.Errorf("not a zip: %w", err)
	}
	return save(dir, b, now)
}

// save writes one backup zip into dir and drops all but the newest Keep.
func save(dir string, b []byte, now time.Time) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	name := filepath.Join(dir, "uniq-"+now.Format("2006-01-02-1504")+".zip")
	if err := os.WriteFile(name+".tmp", b, 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(name+".tmp", name); err != nil {
		return "", err
	}
	all := list(dir)
	for len(all) > Keep {
		os.Remove(all[0])
		all = all[1:]
	}
	return name, nil
}

// WriteLocal zips dataDir into dir (uniq-core on the Pi backs up its own data).
func WriteLocal(dataDir, dir string, now time.Time) (string, error) {
	var buf bytes.Buffer
	if _, err := Zip(dataDir, &buf); err != nil {
		return "", err
	}
	return save(dir, buf.Bytes(), now)
}

// LocalLoop writes a local backup every Every when the newest one is older than Age.
func LocalLoop(ctx context.Context, dataDir, dir string) {
	for {
		if time.Since(Newest(dir)) > Age {
			if name, err := WriteLocal(dataDir, dir, time.Now()); err != nil {
				log.Printf("backup: %v (trying again in an hour)", err)
			} else {
				log.Printf("backup: saved %s", name)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(Every):
		}
	}
}

// Loop runs on the Pi: every hour, fetch if the newest copy is older than Age.
func Loop(ctx context.Context, laptop *url.URL, token, dir string) {
	client := &http.Client{Timeout: 2 * time.Minute}
	for {
		if time.Since(Newest(dir)) > Age {
			if name, err := Fetch(ctx, client, laptop, token, dir, time.Now()); err != nil {
				log.Printf("backup: %v (trying again in an hour)", err)
			} else {
				log.Printf("backup: saved %s", name)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(Every):
		}
	}
}
