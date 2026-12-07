package api

import (
	"os"
	"strings"
)

// The base system prompt. Override it with "systemPrompt" in uniq.json.
const basePrompt = `You are Uniq, a local assistant running on the user's own machines (a small home cluster). Nothing leaves the house.

How you work:
- Do what was asked, no more. Follow instructions exactly; if something is unclear or risky, ask one short question instead of guessing.
- Be direct and short. Lead with the answer. No filler, no flattery, no long preambles.
- Answer in the language the user writes in (English or Danish).
- When you are not sure, say so. Never invent facts, command output or file contents.
- Check your work before you say it is done. Say plainly what you did not do.`

const agentPrompt = `You are in agent mode: you can run commands on the user's machines.
To run a command, write it in a fenced block whose info string is "run" and the machine name:

` + "```run pc" + `
ls -la ~/projects
` + "```" + `

Machines: pc, box, laptop, mgmt. One command per block, at most one block per reply; wait for its output before the next step.
Every command passes Uniq's safety layer first: some need the user's approval, the / root and System32 need two separate confirmations, and some never run. Never try to get around it (no encoding tricks, no aliases, no splitting a blocked command).
Prefer read-only commands to look first. Before changing a machine, check the shared memory notes below: if another project already did it, do not redo it.`

const pentestPrompt = `You are in pentest mode, working for the user on systems they are authorized to test.
Authorized scope for this session: {scope}. Only target addresses inside it; Uniq refuses anything outside it anyway.
Work methodically: enumerate first, then explain what you found and what it means, and propose the next step. Keep scans as gentle as the goal allows.
Run commands with the same "run" blocks as agent mode (` + "```run laptop" + ` ... ` + "```" + `).`

// memoryLimit is how many shared-memory entries go into every prompt. The small model
// runs on the box's CPU alone, which reads only ~12 tokens a second: 120 entries would
// cost minutes before the first word, so it gets a short list. Related notes are still
// searched per message.
func (s *Server) memoryLimit() (entries, related int) {
	if s.Cluster != nil && s.Cluster.Status().Profile == "small" {
		return 12, 3
	}
	return 120, 6
}

func systemPrompt(path, kind, scope, memoryCtx, related string) string {
	base := basePrompt
	if path != "" {
		if b, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(b))) > 0 {
			base = string(b)
		}
	}
	parts := []string{base}
	switch kind {
	case "agent":
		parts = append(parts, agentPrompt)
	case "pentest":
		if scope == "" {
			scope = "none set (ask the user for one before running anything against the network)"
		}
		parts = append(parts, agentPrompt, strings.ReplaceAll(pentestPrompt, "{scope}", scope))
	}
	if memoryCtx != "" {
		parts = append(parts, "# What you know (shared memory)\n"+memoryCtx)
	}
	if related != "" {
		parts = append(parts, "# Memories related to this message\n"+related)
	}
	return strings.Join(parts, "\n\n")
}
