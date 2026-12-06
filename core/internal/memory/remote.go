package memory

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Remote is a Backend that talks to a uniq-core over HTTP, so an MCP server on
// any machine can share one memory with every other project and machine.
type Remote struct {
	Base   string // e.g. http://192.168.1.20:7777
	Token  string
	Client *http.Client
}

func NewRemote(base, token string) *Remote {
	return &Remote{Base: strings.TrimRight(base, "/"), Token: token, Client: &http.Client{Timeout: 10 * time.Second}}
}

func (r *Remote) do(method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, r.Base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("X-Uniq", "1")
	req.Header.Set("Content-Type", "application/json")
	if r.Token != "" {
		req.Header.Set("Authorization", "Bearer "+r.Token)
	}
	resp, err := r.Client.Do(req)
	if err != nil {
		return fmt.Errorf("can't reach uniq-core at %s: %w", r.Base, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		var e struct{ Error string }
		json.Unmarshal(b, &e)
		if e.Error == "" {
			e.Error = strings.TrimSpace(string(b))
		}
		return fmt.Errorf("uniq-core: %s", e.Error)
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

func (r *Remote) Check(subject, key string) (CheckResult, error) {
	var res CheckResult
	err := r.do("GET", "/api/memory/check?subject="+url.QueryEscape(subject)+"&key="+url.QueryEscape(key), nil, &res)
	return res, err
}

func (r *Remote) Save(req SaveRequest) (SaveResult, error) {
	var res SaveResult
	err := r.do("POST", "/api/memory", req, &res)
	return res, err
}

func (r *Remote) Search(query, subject, kind string, limit int) ([]Entry, error) {
	var res []Entry
	q := url.Values{"q": {query}, "subject": {subject}, "kind": {kind}, "limit": {strconv.Itoa(limit)}}
	err := r.do("GET", "/api/memory?"+q.Encode(), nil, &res)
	return res, err
}

func (r *Remote) Forget(id string) error {
	return r.do("POST", "/api/memory/forget", map[string]string{"id": id}, nil)
}

func (r *Remote) All() ([]Entry, error) {
	var res []Entry
	err := r.do("GET", "/api/memory/all", nil, &res)
	return res, err
}
