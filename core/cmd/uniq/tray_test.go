package main

import (
	"testing"
	"time"

	"uniq/internal/cluster"
)

func TestStatusLine(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		s    cluster.Status
		want string
	}{
		{cluster.Status{}, "Checking the cluster…"},
		{cluster.Status{Checked: now, LlamaOK: true, Model: "Qwen 27B"}, "Model: Qwen 27B"},
		{cluster.Status{Checked: now, LlamaOK: true, Model: "small model", PCInWin: true}, "Model: small model · pc in Windows"},
		{cluster.Status{Checked: now}, "Model server not answering"},
		{cluster.Status{Checked: now, Switching: true}, "Switching model…"},
	} {
		if got := StatusLine(c.s); got != c.want {
			t.Errorf("got %q want %q", got, c.want)
		}
	}
}
