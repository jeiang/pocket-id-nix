// Command pocket-id-nix plans and applies declarative Pocket ID groups and
// OIDC clients.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"github.com/jeiang/pocket-id-nix/internal/engine"
	"github.com/jeiang/pocket-id-nix/internal/pidapi"
)

const usage = `pocket-id-nix: declarative Pocket ID groups and OIDC clients

Usage:
  pocket-id-nix status  [--server URL]
  pocket-id-nix import  [--server URL] [-o FILE]
  pocket-id-nix plan    -c DESIRED.json [-o PLAN.json] [--rotate clients/ID]... [--detailed-exitcode]
  pocket-id-nix apply   PLAN.json | -c DESIRED.json [--rotate clients/ID]...  [--allow-risky]

The API key comes from $POCKET_ID_API_KEY or --api-key-file (the server's
STATIC_API_KEY or an admin's API key). The server defaults to
$POCKET_ID_SERVER, then the "server" of the desired state. Every command
refuses a server that does not run the pinned Pocket ID version unless
--ignore-version is given.
`

// exitChanges is the plan exit code for "changes present" with --detailed-exitcode.
const exitChanges = 2

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	code, err := run(ctx, os.Args[1:], os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

type common struct {
	server        string
	apiKeyFile    string
	ignoreVersion bool
}

func (c *common) register(fs *flag.FlagSet) {
	fs.StringVar(&c.server, "server", os.Getenv("POCKET_ID_SERVER"), "Pocket ID URL")
	fs.StringVar(&c.apiKeyFile, "api-key-file", "", "file with the API key (default $POCKET_ID_API_KEY)")
	fs.BoolVar(&c.ignoreVersion, "ignore-version", false, "talk to a server that runs another Pocket ID version")
}

func (c *common) client(ctx context.Context, fallbackServer string) (*pidapi.Client, string, error) {
	server := c.server
	if server == "" {
		server = fallbackServer
	}
	if server == "" {
		return nil, "", errors.New("no server: set --server, $POCKET_ID_SERVER or pocketId.server")
	}
	key := os.Getenv("POCKET_ID_API_KEY")
	if c.apiKeyFile != "" {
		b, err := os.ReadFile(c.apiKeyFile)
		if err != nil {
			return nil, "", fmt.Errorf("read API key: %w", err)
		}
		key = strings.TrimSpace(string(b))
	}
	if key == "" {
		return nil, "", errors.New("no API key: set $POCKET_ID_API_KEY or --api-key-file")
	}
	cl := pidapi.New(server, key)
	if !c.ignoreVersion {
		if err := cl.CheckVersion(ctx); err != nil {
			return nil, "", err
		}
	}
	return cl, server, nil
}

type rotateFlag map[string]bool

func (r rotateFlag) String() string { return "" }
func (r rotateFlag) Set(v string) error {
	if !strings.Contains(v, "/") {
		return fmt.Errorf("want clients/ID, got %q", v)
	}
	r[v] = true
	return nil
}

func run(ctx context.Context, args []string, stdout io.Writer) (int, error) {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(stdout, usage)
		return 0, nil
	}
	cmd, args := args[0], args[1:]
	fs := flag.NewFlagSet("pocket-id-nix "+cmd, flag.ContinueOnError)
	var c common
	c.register(fs)
	switch cmd {
	case "status":
		if err := parse(fs, args); err != nil {
			return 2, err
		}
		return 0, status(ctx, &c, stdout)
	case "import":
		out := fs.String("o", "", "write the Nix module here instead of stdout")
		if err := parse(fs, args); err != nil {
			return 2, err
		}
		return 0, importCmd(ctx, &c, *out, stdout)
	case "plan":
		desired := fs.String("c", "", "desired-state JSON (from the Nix module)")
		out := fs.String("o", "", "write the plan file here")
		detailed := fs.Bool("detailed-exitcode", false, "exit 2 when the plan has changes")
		rotate := rotateFlag{}
		fs.Var(rotate, "rotate", "replace the secret of clients/ID (repeatable)")
		if err := parse(fs, args); err != nil {
			return 2, err
		}
		p, err := makePlan(ctx, &c, *desired, rotate)
		if err != nil {
			return 1, err
		}
		p.Render(stdout)
		if *out != "" {
			if err := writePlan(*out, p); err != nil {
				return 1, err
			}
		}
		if *detailed && len(p.Ops) > 0 {
			return exitChanges, nil
		}
		return 0, nil
	case "apply":
		desired := fs.String("c", "", "plan and apply this desired-state JSON in one step")
		allowRisky := fs.Bool("allow-risky", false, "make risky changes (deletes, secret rotation, wider access)")
		rotate := rotateFlag{}
		fs.Var(rotate, "rotate", "with -c: replace the secret of clients/ID (repeatable)")
		if err := parse(fs, args); err != nil {
			return 2, err
		}
		var p *engine.Plan
		var err error
		switch {
		case *desired != "" && fs.NArg() == 0:
			p, err = makePlan(ctx, &c, *desired, rotate)
			if err == nil {
				p.Render(stdout)
			}
		case *desired == "" && fs.NArg() == 1 && len(rotate) == 0:
			p, err = readPlan(fs.Arg(0))
		default:
			return 2, errors.New("apply takes a plan file, or -c DESIRED.json with optional --rotate")
		}
		if err != nil {
			return 1, err
		}
		cl, _, err := c.client(ctx, p.Server)
		if err != nil {
			return 1, err
		}
		if len(p.Ops) == 0 {
			fmt.Fprintln(stdout, "No changes.")
			return 0, nil
		}
		return 0, engine.Apply(ctx, cl, p, engine.ApplyOptions{AllowRisky: *allowRisky, Log: stdout})
	}
	return 2, fmt.Errorf("unknown command %q\n\n%s", cmd, usage)
}

// parse parses flags before and after positional arguments, which stay in
// fs.Args().
func parse(fs *flag.FlagSet, args []string) error {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
	return fs.Parse(append([]string{"--"}, pos...))
}

func status(ctx context.Context, c *common, w io.Writer) error {
	cl, server, err := c.client(ctx, "")
	if err != nil {
		return err
	}
	got, err := cl.ServerVersion(ctx)
	if err != nil {
		return err
	}
	snap, err := engine.Fetch(ctx, cl)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "server:    %s\npocket-id: %s (pocket-id-nix built for %s)\ngroups:    %d\nclients:   %d\n",
		server, got, pidapi.PinnedVersion, len(snap.Objects[engine.Groups]), len(snap.Objects[engine.Clients]))
	return nil
}

func importCmd(ctx context.Context, c *common, out string, stdout io.Writer) error {
	cl, server, err := c.client(ctx, "")
	if err != nil {
		return err
	}
	snap, err := engine.Fetch(ctx, cl)
	if err != nil {
		return err
	}
	version, err := cl.ServerVersion(ctx)
	if err != nil {
		return err
	}
	w := stdout
	if out != "" {
		f, err := os.Create(out)
		if err != nil {
			return err
		}
		defer f.Close()
		w = f
	}
	return engine.Import(w, snap, server, version)
}

func makePlan(ctx context.Context, c *common, desiredPath string, rotate map[string]bool) (*engine.Plan, error) {
	if desiredPath == "" {
		return nil, errors.New("-c DESIRED.json is required")
	}
	data, err := os.ReadFile(desiredPath)
	if err != nil {
		return nil, err
	}
	want, err := engine.ParseDesired(data)
	if err != nil {
		return nil, err
	}
	cl, server, err := c.client(ctx, want.Server)
	if err != nil {
		return nil, err
	}
	snap, err := engine.Fetch(ctx, cl)
	if err != nil {
		return nil, err
	}
	p, err := engine.MakePlan(snap, want, rotate)
	if err != nil {
		return nil, err
	}
	p.Server = server
	p.Version, _ = cl.ServerVersion(ctx)
	return p, nil
}

func writePlan(path string, p *engine.Plan) error {
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

func readPlan(path string) (*engine.Plan, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var p engine.Plan
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("parse plan: %w", err)
	}
	return &p, nil
}
