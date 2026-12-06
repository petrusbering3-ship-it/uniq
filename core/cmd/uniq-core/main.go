// uniq-core: the brain behind the Uniq app.
//
//	uniq-core serve   [-config uniq.json]   HTTP API + cluster controller + task queue (default)
//	uniq-core mcp                            shared memory as an MCP server on stdio
//	uniq-core mem ...                        read and write shared memory from a shell
//	uniq-core init    [-config uniq.json]   write an example config
//	uniq-core version
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"uniq/internal/api"
	"uniq/internal/chats"
	"uniq/internal/cluster"
	"uniq/internal/config"
	"uniq/internal/llm"
	"uniq/internal/mcp"
	"uniq/internal/memory"
	"uniq/internal/runner"
	"uniq/internal/safety"
	"uniq/internal/tasks"
)

var version = "0.6.0"

func main() {
	log.SetFlags(log.Ltime)
	cmd := "serve"
	args := os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve(args)
	case "mcp":
		err = runMCP(args)
	case "mem", "memory":
		err = mem(args)
	case "init":
		err = initConfig(args)
	case "version", "-v", "--version":
		fmt.Println("uniq-core", version)
	case "help", "-h", "--help":
		usage()
	default:
		usage()
		err = fmt.Errorf("unknown command %q", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "uniq-core:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `uniq-core `+version+`

  serve  [-config uniq.json]        run the API, cluster controller and task queue
  mcp                               shared memory as an MCP server (stdio)
  mem context                       everything memory knows
  mem check <subject> <key>         has anyone done/decided this?
  mem save <kind> <subject> <key> <value> [-why ..] [-project ..] [-force]
  mem note <text>                   save a free-text note
  mem search <words>
  mem forget <id>
  mem seed                          load what Uniq knows from planning the cluster
  init   [-config uniq.json]        write an example config
  version

Memory lives in UNIQ_DATA (default %APPDATA%\uniq or ~/.local/share/uniq).
Set UNIQ_CORE_URL (and UNIQ_TOKEN) to use the memory of a uniq-core on another machine.
`)
}

// memBackend: a remote uniq-core when UNIQ_CORE_URL is set, else the local file.
func memBackend(dataDir string) (memory.Backend, error) {
	if u := os.Getenv("UNIQ_CORE_URL"); u != "" {
		return memory.NewRemote(u, os.Getenv("UNIQ_TOKEN")), nil
	}
	if dataDir == "" {
		dataDir = config.DefaultDataDir()
	}
	return memory.NewFileStore(filepath.Join(dataDir, "memory.json"))
}

// projectName: UNIQ_PROJECT, else the git repo folder name, else the folder name.
func projectName() string {
	if p := os.Getenv("UNIQ_PROJECT"); p != "" {
		return p
	}
	wd, _ := os.Getwd()
	if out, err := exec.Command("git", "-C", wd, "rev-parse", "--show-toplevel").Output(); err == nil {
		return filepath.Base(strings.TrimSpace(string(out)))
	}
	return filepath.Base(wd)
}

// ---------------------------------------------------------------- serve

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	cfgPath := fs.String("config", "uniq.json", "config file")
	fs.Parse(args)
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	mem, err := memory.NewFileStore(filepath.Join(cfg.DataDir, "memory.json"))
	if err != nil {
		return err
	}
	if n, err := memory.ApplySeed(mem, cfg.Project); err == nil && n > 0 {
		log.Printf("memory: seeded %d entries", n)
	}
	cs, err := chats.Open(filepath.Join(cfg.DataDir, "chats.json"))
	if err != nil {
		return err
	}
	ex := runner.Shell{}
	lc := llm.New(cfg.LlamaBase())
	ctrl := cluster.New(cfg, lc, ex)
	srv := &api.Server{Cfg: cfg, Mem: mem, Chats: cs, Cluster: ctrl, LLM: lc, Exec: ex, Gates: safety.NewGates(), Version: version}
	srv.Init()
	q, err := tasks.Open(filepath.Join(cfg.DataDir, "tasks.json"), srv.TaskWorker)
	if err != nil {
		return err
	}
	srv.Tasks = q
	q.OnChange = func(t tasks.Task) { srv.Publish("task", t) }
	ctrl.OnChange = func(s cluster.Status) {
		srv.Publish("cluster", s)
		log.Printf("cluster: model=%q desired=%q pcInWindows=%v %s", s.Model, s.Desired, s.PCInWin, s.Waiting)
	}
	ctrl.OnNodeInfo = func(node string, info map[string]any) { recordNodeInfo(mem, cfg.Project, node, info) }

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	go ctrl.Run(ctx)
	go q.Run(ctx)

	hs := &http.Server{Addr: cfg.Listen, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, c := context.WithTimeout(context.Background(), 3*time.Second)
		defer c()
		hs.Shutdown(sctx)
	}()
	log.Printf("uniq-core %s listening on http://%s  (data: %s, model server: %s)", version, cfg.Listen, cfg.DataDir, cfg.LlamaBase())
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// recordNodeInfo turns /etc/uniq/node.json (written by setup-node.sh) into memory,
// so hardware specs and setup changes are known without anyone typing them in.
func recordNodeInfo(mem memory.Backend, project, node string, info map[string]any) {
	str := func(k string) string {
		if v, ok := info[k]; ok && v != nil {
			s := fmt.Sprint(v)
			if s != "" && s != "<nil>" {
				return s
			}
		}
		return ""
	}
	save := func(kind, key, val, why string) {
		if val == "" {
			return
		}
		res, err := mem.Save(memory.SaveRequest{Kind: kind, Subject: node, Key: key, Value: val, Why: why, Project: project})
		if err == nil && res.Status == memory.Conflict {
			log.Printf("memory: %s", res.Message)
		}
	}
	save(memory.Fact, "cpu", str("cpu"), "")
	if v := str("ramGB"); v != "" {
		save(memory.Fact, "ram", v+" GB", "")
	}
	save(memory.Fact, "gpu", str("gpu"), "")
	save(memory.Fact, "os-installed", str("os"), "")
	if v := str("swapGB"); v != "" {
		save(memory.Change, "swap", v+" GB swap file", "last-resort spillover for the model")
	}
	if v := str("wol"); v != "" {
		save(memory.Change, "wake-on-lan", v, "so the management laptop can wake the node")
	}
	if v := str("rpcPorts"); v != "" {
		save(memory.Change, "rpc-server", "llama.cpp rpc-server on ports "+v, "")
	}
	if v := str("mac"); v != "" {
		save(memory.Fact, "mac", v, "")
	}
	// specs are now known: clear the todo
	if str("cpu") != "" && str("ramGB") != "" {
		save(memory.Todo, "specs", "known (read from the node)", "")
	}
}

// ---------------------------------------------------------------- mcp

func runMCP(args []string) error {
	m, err := memBackend("")
	if err != nil {
		return err
	}
	s := &mcp.Server{Mem: m, Project: projectName(), Version: version}
	return s.Serve(os.Stdin, os.Stdout)
}

// ---------------------------------------------------------------- mem

func mem(args []string) error {
	if len(args) == 0 {
		usage()
		return errors.New("mem needs a subcommand")
	}
	m, err := memBackend("")
	if err != nil {
		return err
	}
	sub, rest := args[0], args[1:]
	// pull -why/-project/-force out of rest
	var why, project string
	force := false
	var pos []string
	for i := 0; i < len(rest); i++ {
		switch rest[i] {
		case "-why", "--why":
			if i+1 < len(rest) {
				why = rest[i+1]
				i++
			}
		case "-project", "--project":
			if i+1 < len(rest) {
				project = rest[i+1]
				i++
			}
		case "-force", "--force":
			force = true
		default:
			pos = append(pos, rest[i])
		}
	}
	if project == "" {
		project = projectName()
	}
	switch sub {
	case "context":
		c, err := memory.Context(m, 0)
		if err != nil {
			return err
		}
		fmt.Println(c)
	case "check":
		if len(pos) < 2 {
			return errors.New("usage: mem check <subject> <key>")
		}
		r, err := m.Check(pos[0], pos[1])
		if err != nil {
			return err
		}
		fmt.Println(r.Message)
		for _, e := range r.Similar {
			fmt.Printf("  %s %s/%s: %s\n", e.ID, e.Subject, e.Key, e.Value)
		}
		if !r.Found {
			os.Exit(3) // scripts: "not done yet"
		}
	case "save":
		if len(pos) < 4 {
			return errors.New("usage: mem save <kind> <subject> <key> <value>")
		}
		r, err := m.Save(memory.SaveRequest{Kind: pos[0], Subject: pos[1], Key: pos[2], Value: strings.Join(pos[3:], " "), Why: why, Project: project, Force: force})
		if err != nil {
			return err
		}
		fmt.Println(r.Message)
		if r.Status == memory.Conflict {
			os.Exit(4)
		}
	case "note":
		r, err := m.Save(memory.SaveRequest{Kind: memory.Note, Subject: "note", Value: strings.Join(pos, " "), Project: project})
		if err != nil {
			return err
		}
		fmt.Println(r.Message)
	case "search":
		hits, err := m.Search(strings.Join(pos, " "), "", "", 20)
		if err != nil {
			return err
		}
		for _, e := range hits {
			fmt.Printf("%s  %-10s %s/%s: %s\n", e.ID, e.Kind, e.Subject, e.Key, e.Value)
		}
	case "forget":
		if len(pos) < 1 {
			return errors.New("usage: mem forget <id>")
		}
		return m.Forget(pos[0])
	case "seed":
		n, err := memory.ApplySeed(m, "uniq")
		if err != nil {
			return err
		}
		fmt.Printf("seeded %d new entries\n", n)
	case "export":
		all, err := m.All()
		if err != nil {
			return err
		}
		b, _ := json.MarshalIndent(all, "", "  ")
		fmt.Println(string(b))
	default:
		return fmt.Errorf("unknown mem command %q", sub)
	}
	return nil
}

func initConfig(args []string) error {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	p := fs.String("config", "uniq.json", "where to write")
	fs.Parse(args)
	if _, err := os.Stat(*p); err == nil {
		return fmt.Errorf("%s already exists", *p)
	}
	if err := os.WriteFile(*p, config.Example(), 0o644); err != nil {
		return err
	}
	fmt.Println("wrote", *p, "- fill in the IPs, MAC addresses and ssh users")
	return nil
}
