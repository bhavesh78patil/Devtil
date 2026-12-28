// Devtil is a local developer-utilities workbench: JSON tools, encoders,
// an API client, Kubernetes log search, notepads and more, organised into
// autosaved workspaces. It ships as a single binary that serves an embedded
// UI on localhost and opens it in the browser (or inside the Electron shell
// in desktop/).
//
// The same binary also speaks the Model Context Protocol on stdio
// (`devtil mcp`), which hands the whole toolbox to an AI agent.
package main

import (
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/bhavesh78patil/devtil/internal/agents"
	"github.com/bhavesh78patil/devtil/internal/logging"
	"github.com/bhavesh78patil/devtil/internal/mcp"
	"github.com/bhavesh78patil/devtil/internal/server"
	"github.com/bhavesh78patil/devtil/internal/store"
)

//go:embed web
var webFS embed.FS

func main() {
	// Subcommands come before flag parsing so `devtil mcp --data …` reaches
	// the MCP flag set rather than the server's.
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "mcp":
			runMCP(os.Args[2:])
			return
		case "memory":
			if err := memoryCommand(os.Args[2:], os.Stdin, os.Stdout); err != nil {
				fmt.Fprintln(os.Stderr, "devtil memory:", err)
				os.Exit(1)
			}
			return
		case "help", "-h", "--help":
			usage()
			return
		}
	}

	port := flag.Int("port", server.DefaultPort, "port to listen on (0 picks a free port; default: the saved port)")
	dataDir := flag.String("data", "", "data directory (default: <user config dir>/devtil)")
	noBrowser := flag.Bool("no-browser", false, "do not open the browser on startup")
	flag.Usage = usage
	flag.Parse()

	dir := *dataDir
	if dir == "" {
		dir = defaultDataDir()
	}
	st, err := store.New(dir)
	if err != nil {
		log.Fatalf("devtil: %v", err)
	}
	if err := logging.Init(dir); err != nil {
		log.Printf("devtil: file logging disabled: %v", err)
	}

	web, err := fs.Sub(webFS, "web")
	if err != nil {
		log.Fatalf("devtil: %v", err)
	}

	explicit := false
	flag.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == "port" })
	ln, err := listen(dir, *port, explicit)
	if err != nil {
		log.Fatalf("devtil: %v", err)
	}
	bound := ln.Addr().(*net.TCPAddr).Port
	url := fmt.Sprintf("http://%s", ln.Addr().String())

	log.Printf("devtil running at %s (state: %s, log: %s)", url, st.Path(), logging.Path())
	if !*noBrowser {
		openBrowser(url)
	}
	srv := server.New(st, web, filepath.Join(dir, "knowledge"))
	srv.SetListening(dir, bound)
	go srv.Protect() // may wait for a keychain to be unlocked
	srv.Schedule()

	// Closing Devtil also stops the coding CLIs its workflows started.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-stop
		signal.Stop(stop) // a second Ctrl+C ends it at once
		srv.Close()
		os.Exit(0)
	}()
	log.Fatal(http.Serve(ln, srv.Handler()))
}

// listen binds the workbench to localhost only — never expose state or the
// request proxy to the network.
//
// An explicit -port is honoured exactly. Otherwise devtil uses the port saved
// in <data>/server.json (8347 by default), so the MCP URL that coding tools
// keep in their config stays the same from one launch to the next. If that
// port is taken it tries the next few, in order, so a second launch still
// lands somewhere predictable, and only then lets the OS pick.
func listen(dir string, port int, explicit bool) (net.Listener, error) {
	if explicit {
		return net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	}
	want := server.LoadConfig(dir).Port
	var first error
	for p := want; p <= want+20 && p < 65536; p++ {
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err == nil {
			if p != want {
				log.Printf("devtil: port %d is in use (%v); using %d instead — MCP clients configured for %d will not reach this instance", want, first, p, want)
			}
			return ln, nil
		}
		if first == nil {
			first = err
		}
	}
	log.Printf("devtil: ports %d-%d are all in use; picking a free one", want, want+20)
	return net.Listen("tcp", "127.0.0.1:0")
}

func usage() {
	fmt.Fprint(os.Stderr, `devtil — a local developer-utilities workbench.

Usage:
  devtil [flags]        start the workbench and open it in a browser
  devtil mcp [flags]    expose the tools to an AI agent over MCP on stdio
  devtil memory …       search, list and add to what the agents remember

Flags for the workbench:
  -port int      port to listen on, 0 picks a free one (default: the port
                 saved in Settings, 8347 unless changed)
  -data string   data directory (default: <user config dir>/devtil)
  -no-browser    do not open a browser on startup

Flags for MCP:
  -data string   data directory, used to resolve saved connections by name
  -okf string    Open Knowledge Format bundle directory
                 (default: <data dir>/knowledge)
  -agent id      serve one agent from the Agents space: its instructions,
                 its tools and its memory, instead of the whole toolbox

Point an agent at it with a stdio MCP server entry:
  {"command": "devtil", "args": ["mcp"]}
  {"command": "devtil", "args": ["mcp", "--agent", "reviewer"]}

While the workbench runs the same tools are at http://127.0.0.1:8347/mcp,
and each agent at http://127.0.0.1:8347/mcp/agents/<id>.
`)
}

// runMCP serves the Model Context Protocol on stdin/stdout. Nothing may be
// written to stdout except protocol messages, so the file logger is the only
// place diagnostics go — the usual startup banner would corrupt the stream.
func runMCP(argv []string) {
	fs := flag.NewFlagSet("devtil mcp", flag.ExitOnError)
	dataDir := fs.String("data", "", "data directory (default: <user config dir>/devtil)")
	okfDir := fs.String("okf", "", "Open Knowledge Format bundle directory (default: <data dir>/knowledge)")
	agent := fs.String("agent", "", "serve a single agent from the Agents space")
	fs.Usage = usage
	_ = fs.Parse(argv)

	dir := *dataDir
	if dir == "" {
		dir = defaultDataDir()
	}
	st, err := store.New(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "devtil mcp: %v\n", err)
		os.Exit(1)
	}
	if err := logging.Init(dir); err != nil {
		fmt.Fprintf(os.Stderr, "devtil mcp: file logging disabled: %v\n", err)
	}
	bundle := *okfDir
	if bundle == "" {
		bundle = filepath.Join(dir, "knowledge")
	}

	if *agent != "" && !agents.ValidSlug(*agent) {
		fmt.Fprintf(os.Stderr, "devtil mcp: %q is not a valid agent id\n", *agent)
		os.Exit(2)
	}

	logging.Logf("mcp: serving on stdio (state: %s, knowledge: %s, agent: %q)", st.Path(), bundle, *agent)
	srv := mcp.NewServer(os.Stdin, os.Stdout, mcpOptions(dir, st, bundle, *agent))
	if err := srv.Serve(); err != nil {
		fmt.Fprintf(os.Stderr, "devtil mcp: %v\n", err)
		os.Exit(1)
	}
}

func defaultDataDir() string {
	base, err := os.UserConfigDir()
	if err != nil {
		base, _ = os.UserHomeDir()
	}
	return filepath.Join(base, "devtil")
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		log.Printf("open %s manually (%v)", url, err)
	}
}
