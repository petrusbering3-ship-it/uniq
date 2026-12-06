package llm

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStreamThinkAndError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<think>hm</think>Hej\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"error\":{\"message\":\"context size exceeded\"}}\n\n")
	}))
	defer srv.Close()
	var think, tok strings.Builder
	_, err := New(srv.URL).Stream(context.Background(), Request{}, func(c Chunk) {
		if c.Type == "think" {
			think.WriteString(c.Text)
		} else {
			tok.WriteString(c.Text)
		}
	})
	if think.String() != "hm" || tok.String() != "Hej" {
		t.Fatalf("think %q token %q", think.String(), tok.String())
	}
	if err == nil || !strings.Contains(err.Error(), "context size exceeded") {
		t.Fatalf("err %v", err)
	}
}
