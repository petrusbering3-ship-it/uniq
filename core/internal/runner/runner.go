// Package runner runs commands on this machine or on a node over SSH, streaming
// output line by line. It does not decide whether a command may run: the API
// asks the safety layer first.
package runner

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os/exec"
	"runtime"
	"strings"
	"sync"
)

type Line struct {
	Stream string `json:"stream"` // "out" or "err"
	Text   string `json:"text"`
}

type Executor interface {
	// Run runs command on target ("local" or an ssh target like uniq@192.168.1.11).
	Run(ctx context.Context, target, command string, onLine func(Line)) (exitCode int, err error)
}

// Shell runs commands with the system shell, and on nodes with the system ssh client.
type Shell struct {
	// Key is the private key for ssh (the installer makes ~/.ssh/uniq_ed25519). Empty = ssh's defaults.
	Key string
}

// argv builds the process to start. Windows' own OpenSSH client handles ssh.
func (s Shell) argv(target, command string) []string {
	if target == "" || target == "local" {
		if runtime.GOOS == "windows" {
			return []string{"powershell", "-NoProfile", "-NonInteractive", "-Command", command}
		}
		return []string{"sh", "-c", command}
	}
	a := []string{"ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5", "-o", "StrictHostKeyChecking=accept-new"}
	if s.Key != "" {
		a = append(a, "-i", s.Key, "-o", "IdentitiesOnly=yes")
	}
	return append(a, target, "--", command)
}

func (s Shell) Run(ctx context.Context, target, command string, onLine func(Line)) (int, error) {
	a := s.argv(target, command)
	cmd := exec.CommandContext(ctx, a[0], a[1:]...)
	HideWindow(cmd)
	stdout, _ := cmd.StdoutPipe()
	stderr, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		return -1, err
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	pump := func(r io.Reader, stream string) {
		defer wg.Done()
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			mu.Lock()
			onLine(Line{stream, strings.TrimRight(sc.Text(), "\r")})
			mu.Unlock()
		}
	}
	wg.Add(2)
	go pump(stdout, "out")
	go pump(stderr, "err")
	wg.Wait()
	err := cmd.Wait()
	if ctx.Err() != nil {
		return -1, ctx.Err()
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}

// Capture runs a command and returns its combined output (for internal use).
func Capture(ctx context.Context, ex Executor, target, command string) (string, int, error) {
	var sb strings.Builder
	code, err := ex.Run(ctx, target, command, func(l Line) { sb.WriteString(l.Text + "\n") })
	return sb.String(), code, err
}
