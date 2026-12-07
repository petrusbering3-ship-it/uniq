// Package cli is uniq-core's command line. Both binaries use it: uniq-core
// (console) and Uniq.exe (tray app), so `uniq.exe mcp` works as well.
//
//	uniq-core serve   [-config uniq.json]   HTTP API + cluster controller + task queue (default)
//	uniq-core mcp                            shared memory as an MCP server on stdio
//	uniq-core mem ...                        read and write shared memory from a shell
//	uniq-core init    [-config uniq.json]   write an example config
//	uniq-core restore <backup.zip>          put a backup from the Pi back
//	uniq-core version
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"uniq/internal/api"
	"uniq/internal/backup"
	"uniq/internal/chats"
	"uniq/internal/cluster"
	"uniq/internal/config"
	"uniq/internal/llm"
	"uniq/internal/mcp"
	"uniq/internal/memory"
	"uniq/internal/phone"
	"uniq/internal/piinstall"
	"uniq/internal/push"
	"uniq/internal/relay"
	"uniq/internal/runner"
	"uniq/internal/safety"
	"uniq/internal/stats"
	"uniq/internal/tasks"
	"uniq/internal/webui"
)

var Version = "0.8.0"

// Build is the CI build number, set with -ldflags "-X uniq/internal/cli.Build=N".
// The updater compares it with the latest GitHub release.
var Build = "dev"

// Main runs a uniq-core command. args excludes the program name.
func Main(args []string) error {
	log.SetFlags(log.Ltime)
	cmd := "serve"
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
	case "relay":
		err = runRelay(args)
	case "pi":
		err = runPi(args)
	case "restore":
		err = restore(args)
	case "version", "-v", "--version":
		fmt.Println("uniq-core", Version, "build", Build)
	case "help", "-h", "--help":
		usage()
	default:
		usage()
		err = fmt.Errorf("unknown command %q", cmd)
	}
	return err
}

// IsCommand reports whether name is a uniq-core subcommand.
func IsCommand(name string) bool {
	switch name {
	case "serve", "mcp", "mem", "memory", "init", "relay", "pi", "restore", "version", "-v", "--version", "help", "-h", "--help":
		return true
	}
	return false
}

func usage() {
	fmt.Fprint(os.Stderr, `uniq-core `+Version+`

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
  relay install -to <laptop-ip>     on the Pi: phone access from anywhere via Tailscale
  relay -to <laptop-ip>             run the relay in the foreground
  pi install                        on the Pi: run Uniq there (open it from any device on the tailnet)
  restore <backup.zip>              put a backup from the Pi back (quit Uniq first)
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
	git := exec.Command("git", "-C", wd, "rev-parse", "--show-toplevel")
	runner.HideWindow(git)
	if out, err := git.Output(); err == nil {
		return filepath.Base(strings.TrimSpace(string(out)))
	}
	return filepath.Base(wd)
}

func exePath() string {
	p, err := os.Executable()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

// ---------------------------------------------------------------- serve

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	cfgPath := fs.String("config", "uniq.json", "config file")
	fs.Parse(args)
	c, err := Start(*cfgPath)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return c.Run(ctx)
}

// Core is a configured uniq-core, ready to Run. The tray app holds one in-process.
type Core struct {
	Cfg     *config.Config
	CfgPath string
	Mem     memory.Backend
	Server  *api.Server
	Cluster *cluster.Controller
	Tasks   *tasks.Queue
	// OnCluster is called (besides the event stream) whenever the cluster status changes.
	OnCluster func(cluster.Status)
}

// Start loads the config and opens the stores. Nothing listens until Run.
func Start(cfgPath string) (*Core, error) {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return nil, err
	}
	mem, err := memory.NewFileStore(filepath.Join(cfg.DataDir, "memory.json"))
	if err != nil {
		return nil, err
	}
	if n, err := memory.ApplySeed(mem, cfg.Project); err == nil && n > 0 {
		log.Printf("memory: seeded %d entries", n)
	}
	cs, err := chats.Open(filepath.Join(cfg.DataDir, "chats.json"))
	if err != nil {
		return nil, err
	}
	ex := runner.Shell{Key: cfg.SSHKey}
	lc := llm.New(cfg.LlamaBase())
	ctrl := cluster.New(cfg, lc, ex)
	ctrl.LoadSpeeds(filepath.Join(cfg.DataDir, "speeds.json"))
	srv := &api.Server{Cfg: cfg, Mem: mem, Chats: cs, Cluster: ctrl, LLM: lc, Exec: ex, Gates: safety.NewGates(), Version: Version, Build: Build, UI: webui.HTML, Files: webui.Files, Exe: exePath()}
	srv.Init()
	srv.Phone = phone.New(cfg.DataDir)
	srv.Phone.Handler = srv.PhoneHandler()
	if pm, err := push.Open(cfg.DataDir); err != nil {
		log.Printf("notifications off: %v", err)
	} else {
		srv.Push = pm
	}
	q, err := tasks.Open(filepath.Join(cfg.DataDir, "tasks.json"), srv.TaskWorker)
	if err != nil {
		return nil, err
	}
	srv.Tasks = q
	c := &Core{Cfg: cfg, CfgPath: cfgPath, Mem: mem, Server: srv, Cluster: ctrl, Tasks: q}
	q.OnChange = func(t tasks.Task) {
		srv.Publish("task", t)
		srv.NotifyTask(t)
	}
	ctrl.OnChange = func(s cluster.Status) {
		srv.Publish("cluster", s)
		log.Printf("cluster: model=%q desired=%q pcInWindows=%v %s", s.Model, s.Desired, s.PCInWin, s.Waiting)
		if c.OnCluster != nil {
			c.OnCluster(s)
		}
	}
	ctrl.OnNodeInfo = func(node string, info map[string]any) { recordNodeInfo(mem, cfg.Project, node, info) }
	ctrl.OnStats = func(m map[string]*stats.Node) { srv.Publish("stats", m) }
	return c, nil
}

// URL is where the app and API answer.
func (c *Core) URL() string {
	host, port, err := net.SplitHostPort(c.Cfg.Listen)
	if err != nil {
		return "http://" + c.Cfg.Listen
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

// Run serves until ctx ends.
func (c *Core) Run(ctx context.Context) error {
	ln, err := net.Listen("tcp", c.Cfg.Listen)
	if err != nil {
		return err
	}
	return c.Serve(ctx, ln)
}

// Serve runs the controller, task queue and HTTP API on ln until ctx ends.
func (c *Core) Serve(ctx context.Context, ln net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go c.Cluster.Run(ctx)
	go c.Tasks.Run(ctx)
	c.Server.Phone.Start(ctx)
	if c.Cfg.BackupDir != "" {
		go backup.LocalLoop(ctx, c.Cfg.DataDir, c.Cfg.BackupDir)
	}
	hs := &http.Server{Handler: c.Server.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cl := context.WithTimeout(context.Background(), 3*time.Second)
		defer cl()
		hs.Shutdown(sctx)
	}()
	log.Printf("uniq-core %s on %s  (data: %s, model server: %s)", Version, c.URL(), c.Cfg.DataDir, c.Cfg.LlamaBase())
	if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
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
	s := &mcp.Server{Mem: m, Project: projectName(), Version: Version}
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

// runRelay: on the Pi, forward Tailscale Serve to the laptop's phone listener.
func runRelay(args []string) error {
	install := len(args) > 0 && args[0] == "install"
	if install {
		args = args[1:]
	}
	fs := flag.NewFlagSet("relay", flag.ExitOnError)
	to := fs.String("to", "", "the laptop running Uniq, e.g. 192.168.1.20 (port 7778)")
	listen := fs.String("listen", relay.DefaultListen, "where the relay listens (Tailscale Serve points here)")
	httpsPort := fs.Int("https", relay.DefaultHTTPS, "https port Tailscale Serve uses")
	backupToken := fs.String("backup-token", os.Getenv("UNIQ_BACKUP_TOKEN"), "fetch a nightly backup of Uniq's data with this token")
	backupDir := fs.String("backup-dir", os.Getenv("STATE_DIRECTORY"), "where backups go (systemd sets STATE_DIRECTORY)")
	fs.Parse(args)
	target, err := relay.ParseTarget(*to)
	if err != nil {
		return err
	}
	if !install {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if *backupToken != "" {
			dir := *backupDir
			if dir == "" {
				dir = "uniq-backups"
			}
			log.Printf("backups of %s go to %s", target, dir)
			go backup.Loop(ctx, target, *backupToken, dir)
		}
		return relay.Run(ctx, *listen, target)
	}
	addr, err := relay.Install(exePath(), *listen, target, *httpsPort, *backupToken)
	if err != nil {
		return err
	}
	fmt.Println("Relay running, and Tailscale serves it at:")
	fmt.Println()
	fmt.Println("  " + addr)
	fmt.Println()
	fmt.Println("Paste that address into Uniq: Settings > Phone > Away from home.")
	if *backupToken != "" {
		fmt.Println("Nightly backups of Uniq's data go to /var/lib/private/uniq-relay (the last 14).")
	}
	return nil
}

// runPi: `uniq-core pi install` runs uniq-core itself on the always-on Pi.
func runPi(args []string) error {
	if len(args) == 0 || args[0] != "install" {
		return errors.New("usage: sudo uniq-core pi install [-https 8443]")
	}
	fs := flag.NewFlagSet("pi install", flag.ExitOnError)
	httpsPort := fs.Int("https", piinstall.DefaultHTTPS, "https port Tailscale Serve uses")
	fs.Parse(args[1:])
	addr, err := piinstall.Install(exePath(), *httpsPort, os.Stdout)
	if err != nil {
		return err
	}
	fmt.Println()
	fmt.Println("Uniq is running on this Pi. Open this on any device on your tailnet:")
	fmt.Println()
	fmt.Println("  " + addr)
	fmt.Println()
	fmt.Println("The part after # is your access token: keep the link private. Settings > Setup has the")
	fmt.Println("node commands and the \"Install it for me\" form.")
	return nil
}

// restore puts a backup zip (copied from the Pi's /var/lib/private/uniq-relay)
// back into the data folder. Uniq must not be running, or it writes over it.
func restore(args []string) error {
	fs := flag.NewFlagSet("restore", flag.ExitOnError)
	cfgPath := fs.String("config", "uniq.json", "config file")
	fs.Parse(args)
	if fs.NArg() != 1 {
		return errors.New("usage: uniq-core restore <backup.zip>")
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	if c, err := net.DialTimeout("tcp", cfg.Listen, time.Second); err == nil {
		c.Close()
		return fmt.Errorf("Uniq is running (%s answers): quit it from the tray first", cfg.Listen)
	}
	done, err := backup.Restore(fs.Arg(0), cfg.DataDir)
	if err != nil {
		return err
	}
	fmt.Printf("restored %s into %s (the old files are kept as *.before-restore)\n", strings.Join(done, ", "), cfg.DataDir)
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
