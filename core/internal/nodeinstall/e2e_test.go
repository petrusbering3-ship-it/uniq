package nodeinstall

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
)

// fakeSSHD accepts password "pw" and answers every exec with what it read on stdin.
func fakeSSHD(t *testing.T) (addr string, execs *[]string) {
	t.Helper()
	_, sk, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(sk)
	cfg := &ssh.ServerConfig{PasswordCallback: func(c ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		if c.User() == "petrus" && string(p) == "pw" {
			return nil, nil
		}
		return nil, io.ErrUnexpectedEOF
	}}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var mu sync.Mutex
	got := &[]string{}
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				_, chans, reqs, err := ssh.NewServerConn(nc, cfg)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for nch := range chans {
					ch, creqs, _ := nch.Accept()
					go func() {
						for rq := range creqs {
							if rq.Type != "exec" {
								rq.Reply(rq.Type == "pty-req", nil)
								continue
							}
							rq.Reply(true, nil)
							in, _ := io.ReadAll(ch)
							mu.Lock()
							*got = append(*got, string(rq.Payload)+"|"+string(in))
							mu.Unlock()
							io.WriteString(ch, "line one\nthe password is pw\n")
							ch.SendRequest("exit-status", false, []byte{0, 0, 0, 3})
							ch.Close()
						}
					}()
				}
			}()
		}
	}()
	return ln.Addr().String(), got
}

func TestRunOverRealSSH(t *testing.T) {
	addr, execs := fakeSSHD(t)
	host, port, _ := net.SplitHostPort(addr)
	var p int
	for _, c := range port {
		p = p*10 + int(c-'0')
	}
	var lines []string
	code, err := Run(context.Background(), Request{Host: host, Port: p, User: "petrus", Password: "pw", Command: "echo setup"}, nil, func(l string) { lines = append(lines, l) })
	if err != nil || code != 3 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if len(*execs) != 1 || !strings.Contains((*execs)[0], "sudo -S") || !strings.Contains((*execs)[0], "|pw\nset -e\necho setup") {
		t.Errorf("remote saw %q", *execs)
	}
	if strings.Join(lines, ",") != "line one,the password is ••••" {
		t.Errorf("lines %q (password must be masked)", lines)
	}
	// wrong password
	if _, err := Run(context.Background(), Request{Host: host, Port: p, User: "petrus", Password: "nope", Command: "x"}, nil, func(string) {}); err == nil {
		t.Error("wrong password accepted")
	}
}
