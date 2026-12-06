// fakellama pretends to be llama-server so the app and uniq-core can be tried
// without the cluster. It streams a canned answer word by word, with optional
// thinking, in the same SSE format llama-server's /v1/chat/completions uses.
//
//	go run ./cmd/fakellama -addr 127.0.0.1:8080
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "listen address")
	delay := flag.Duration("delay", 30*time.Millisecond, "time between tokens")
	flag.Parse()
	http.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"status":"ok"}`) })
	http.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Role, Content string }
			Kwargs   struct {
				EnableThinking bool `json:"enable_thinking"`
			} `json:"chat_template_kwargs"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		last, system := "", ""
		for _, m := range req.Messages {
			if m.Role == "user" {
				last = m.Content
			}
			if m.Role == "system" {
				system = m.Content
			}
		}
		answer := reply(last, system)
		w.Header().Set("Content-Type", "text/event-stream")
		f := w.(http.Flusher)
		send := func(field, text string) {
			b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{field: text}}}})
			fmt.Fprintf(w, "data: %s\n\n", b)
			f.Flush()
			time.Sleep(*delay)
		}
		if req.Kwargs.EnableThinking {
			for _, t := range strings.SplitAfter("The user asked: "+trim(last)+". Keep it short and check memory first.", " ") {
				send("reasoning_content", t)
			}
		}
		n := 0
		for _, t := range strings.SplitAfter(answer, " ") {
			send("content", t)
			n++
			if r.Context().Err() != nil {
				return
			}
		}
		b, _ := json.Marshal(map[string]any{"choices": []any{}, "usage": map[string]int{"prompt_tokens": len(system) / 4, "completion_tokens": n},
			"timings": map[string]float64{"predicted_per_second": 1 / delay.Seconds()}})
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", b)
		f.Flush()
	})
	log.Printf("fakellama on http://%s", *addr)
	log.Fatal(http.ListenAndServe(*addr, nil))
}

func trim(s string) string {
	if len(s) > 60 {
		return s[:60] + "…"
	}
	return s
}

func reply(last, system string) string {
	l := strings.ToLower(last)
	agent := strings.Contains(system, "agent mode")
	switch {
	case strings.HasPrefix(l, "[output of"):
		return "Done. The command finished; the output is above. Anything else?"
	case agent && (strings.Contains(l, "disk") || strings.Contains(l, "space")):
		return "I'll look at disk usage first.\n\n```run box\ndf -h\n```"
	case agent:
		return "First I'll check what's there.\n\n```run local\nls -la\n```"
	case strings.Contains(l, "gpu") || strings.Contains(l, "pc"):
		return "From memory: your PC has an i5-10400F, 16 GB DDR4 and an RTX 2060 with 6 GB VRAM. It dual boots Windows 11 and Debian; in Debian it is the strongest node in the cluster."
	}
	return "This is fakellama, a stand-in for llama-server. The real model answers here once the cluster runs. Your message was: " + trim(last)
}
