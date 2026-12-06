// Package update keeps uniq.exe current. GitHub Actions builds every push to
// main into a release named build-<n> with the binaries and checksums.txt;
// the tray app checks the latest release, downloads uniq.exe, checks its
// SHA-256 and swaps it in.
package update

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Repo is where releases come from. Only this repo, only over HTTPS.
const Repo = "petrusbering3-ship-it/uniq"

type Release struct {
	Tag     string `json:"tag"`
	Build   int    `json:"build"`
	Notes   string `json:"notes"`
	Asset   string `json:"asset"`   // download URL of the binary
	SumsURL string `json:"sumsUrl"` // checksums.txt
}

type Checker struct {
	API    string // https://api.github.com (tests replace it)
	Client *http.Client
	Asset  string // uniq.exe
	// From: downloads must start with this (the repo's release downloads).
	From string
}

func New(asset string) *Checker {
	return &Checker{API: "https://api.github.com", Client: &http.Client{Timeout: 5 * time.Minute}, Asset: asset,
		From: "https://github.com/" + Repo + "/releases/download/"}
}

// Build turns a build string ("123", "dev", "") into a number; dev builds are 0,
// so any release counts as newer.
func Build(s string) int {
	n, err := strconv.Atoi(strings.TrimPrefix(s, "build-"))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// Latest asks GitHub for the newest release.
func (c *Checker) Latest(ctx context.Context) (*Release, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", c.API+"/repos/"+Repo+"/releases/latest", nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "uniq-updater")
	r, err := c.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	if r.StatusCode == http.StatusNotFound {
		return nil, errors.New("no releases yet")
	}
	if r.StatusCode != 200 {
		return nil, fmt.Errorf("github: %s", r.Status)
	}
	var gh struct {
		Tag    string `json:"tag_name"`
		Body   string `json:"body"`
		Assets []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&gh); err != nil {
		return nil, err
	}
	rel := &Release{Tag: gh.Tag, Build: Build(gh.Tag), Notes: gh.Body}
	for _, a := range gh.Assets {
		switch a.Name {
		case c.Asset:
			rel.Asset = a.URL
		case "checksums.txt":
			rel.SumsURL = a.URL
		}
	}
	if rel.Build == 0 || rel.Asset == "" || rel.SumsURL == "" {
		return nil, fmt.Errorf("release %s has no %s or checksums.txt", gh.Tag, c.Asset)
	}
	for _, u := range []string{rel.Asset, rel.SumsURL} {
		if !strings.HasPrefix(u, c.From) {
			return nil, fmt.Errorf("unexpected download address %s", u)
		}
	}
	return rel, nil
}

// Download fetches the binary into dir and checks it against checksums.txt.
// Returns the path of the verified file.
func (c *Checker) Download(ctx context.Context, rel *Release, dir string) (string, error) {
	sums, err := c.get(ctx, rel.SumsURL, 1<<20)
	if err != nil {
		return "", fmt.Errorf("checksums: %w", err)
	}
	want := ""
	sc := bufio.NewScanner(strings.NewReader(string(sums)))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == c.Asset {
			want = strings.ToLower(f[0])
		}
	}
	if len(want) != 64 {
		return "", fmt.Errorf("checksums.txt has no line for %s", c.Asset)
	}
	body, err := c.get(ctx, rel.Asset, 200<<20)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(body)
	if hex.EncodeToString(sum[:]) != want {
		return "", errors.New("downloaded file does not match its checksum; not installing it")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, c.Asset+".new")
	return path, os.WriteFile(path, body, 0o755)
}

func (c *Checker) get(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	req.Header.Set("User-Agent", "uniq-updater")
	r, err := c.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return nil, fmt.Errorf("%s: %s", url, r.Status)
	}
	return io.ReadAll(io.LimitReader(r.Body, limit))
}
