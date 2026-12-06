package cluster

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// Choice is one model you can pick, with how fast it has been here.
type Choice struct {
	Profile string  `json:"profile"`
	Name    string  `json:"name"`
	SizeGB  float64 `json:"sizeGB,omitempty"`
	// Auto: "big" or "small" when Automatic uses it, "" for extras.
	Auto string `json:"auto,omitempty"`
	// TPS: tokens per second in real answers here (0 = not measured yet).
	TPS      float64   `json:"tps,omitempty"`
	Measured time.Time `json:"measured,omitempty"`
	Answers  int       `json:"answers,omitempty"`
}

type speed struct {
	TPS     float64   `json:"tps"`
	At      time.Time `json:"at"`
	Answers int       `json:"answers"`
}

// SpeedFile keeps measured speeds across restarts ("" = memory only).
func (c *Controller) LoadSpeeds(path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.speedFile = path
	if b, err := os.ReadFile(path); err == nil {
		json.Unmarshal(b, &c.speeds)
	}
	if c.speeds == nil {
		c.speeds = map[string]speed{}
	}
}

// RecordSpeed adds one answer's speed for profile. Recent answers count most,
// so the number follows changes (a new GPU, a cable instead of Wi-Fi).
func (c *Controller) RecordSpeed(profile string, tps float64) {
	if profile == "" || tps <= 0 || c.cfg.Model(profile) == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.speeds == nil {
		c.speeds = map[string]speed{}
	}
	s := c.speeds[profile]
	if s.Answers == 0 {
		s.TPS = tps
	} else {
		s.TPS = 0.7*s.TPS + 0.3*tps
	}
	s.Answers++
	s.At = c.Now()
	c.speeds[profile] = s
	if c.speedFile != "" {
		b, _ := json.MarshalIndent(c.speeds, "", "  ")
		os.MkdirAll(filepath.Dir(c.speedFile), 0o755)
		os.WriteFile(c.speedFile, b, 0o644)
	}
}

// choicesLocked lists every model with its speed. Needs c.mu.
func (c *Controller) choicesLocked() []Choice {
	var out []Choice
	for _, m := range c.cfg.Models() {
		ch := Choice{Profile: m.Profile, Name: m.Name, SizeGB: m.SizeGB}
		switch m.Profile {
		case c.cfg.Big.Profile:
			ch.Auto = "big"
		case c.cfg.Small.Profile:
			ch.Auto = "small"
		}
		if s, ok := c.speeds[m.Profile]; ok {
			ch.TPS, ch.Measured, ch.Answers = s.TPS, s.At, s.Answers
		}
		out = append(out, ch)
	}
	return out
}
