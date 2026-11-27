package runnel

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"go.yaml.in/yaml/v3"
	"golang.org/x/term"
)

var publicEndpoint = regexp.MustCompile("^https?://[A-Za-z0-9.:\\[\\]-]+/?$")

type flagSet struct {
	flags map[string][]string
	args  []string
}

func parseFlags(args []string) (flagSet, error) {
	f := flagSet{flags: map[string][]string{}}
	value := map[string]bool{"example": true, "set": true, "provider": true, "config": true, "key": true, "cursor": true, "limit": true}
	boolean := map[string]bool{"json": true, "no-color": true, "verbose": true, "non-interactive": true, "no-record": true, "reveal": true, "stdin": true, "project": true, "force": true, "with-deps": true, "switch-without-migration": true, "confirm": true, "help": true}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			f.args = append(f.args, args[i+1:]...)
			break
		}
		if a == "-h" {
			a = "--help"
		}
		if !strings.HasPrefix(a, "--") {
			f.args = append(f.args, a)
			continue
		}
		n, v, eq := strings.Cut(a[2:], "=")
		if !value[n] && !boolean[n] {
			return f, invalid("unknown flag --%s", n)
		}
		if value[n] && !eq {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "--") {
				return f, invalid("--%s requires a value", n)
			}
			i++
			v = args[i]
		} else if boolean[n] {
			if eq {
				return f, invalid("--%s takes no value", n)
			}
			v = "true"
		}
		f.flags[n] = append(f.flags[n], v)
		if n != "set" && len(f.flags[n]) != 1 {
			return f, invalid("duplicate flag --%s", n)
		}
	}
	return f, nil
}
func (f flagSet) has(k string) bool { return len(f.flags[k]) > 0 }
func (f flagSet) get(k string) string {
	if f.has(k) {
		return f.flags[k][0]
	}
	return ""
}
func (f flagSet) only(keys ...string) error {
	allowed := map[string]bool{"json": true, "no-color": true, "verbose": true, "non-interactive": true, "help": true}
	for _, k := range keys {
		allowed[k] = true
	}
	for k := range f.flags {
		if !allowed[k] {
			return invalid("--%s is not valid for this command", k)
		}
	}
	return nil
}

type commandResult struct {
	API    string   `json:"schema_version"`
	Status string   `json:"status"`
	Result any      `json:"result,omitempty"`
	Error  *problem `json:"error,omitempty"`
}
type cli struct {
	f        flagSet
	in       io.Reader
	out, err io.Writer
	root     string
	s        *session
}

func Execute(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer, root string) int {
	f, e := parseFlags(args)
	jsonMode := f.has("json")
	if e != nil && !jsonMode {
		for _, a := range args {
			if a == "--json" {
				jsonMode = true
			}
		}
	}
	c := cli{f: f, in: in, out: out, err: stderr, root: root}
	var v any
	cmd := append([]string{}, f.args...)
	if e == nil {
		if len(cmd) == 0 {
			cmd = []string{"help"}
		}
		if f.has("help") {
			cmd = []string{"help"}
		}
		v, e = c.dispatch(ctx, cmd)
	}
	r := commandResult{API: "runnel.cli/v1", Status: "succeeded", Result: v}
	code := 0
	if e != nil {
		r.Status = "failed"
		r.Error = issue(e)
		if c.s != nil {
			r.Error.Message = c.s.redact(r.Error.Message)
		}
		code = r.Error.Exit
		if ctx.Err() != nil {
			r.Error = issue(fail(130, "cancelled", "Check external state before retrying.", "command cancelled"))
			r.Status = "cancelled"
			code = 130
		}
	}
	var output any = r
	if run, ok := v.(runResult); ok {
		output = run
		if run.Error != nil {
			code = run.Error.Exit
			r.Error = run.Error
		}
	} else if len(cmd) > 0 && cmd[0] == "run" && r.Error != nil {
		output = runResult{API: "runnel.run/v1", Status: r.Status, Error: r.Error, Steps: []stepResult{}}
	}
	if jsonMode {
		if e = json.NewEncoder(out).Encode(output); e != nil {
			fmt.Fprintln(stderr, "could not encode result")
			return 1
		}
	} else {
		c.print(v)
	}
	if r.Error != nil {
		fmt.Fprintf(stderr, "Error [%s]: %s\nHint: %s\n", r.Error.Code, r.Error.Message, r.Error.Hint)
	}
	return code
}
func (c *cli) print(v any) {
	switch x := v.(type) {
	case nil:
		return
	case string:
		fmt.Fprintln(c.out, x)
	case runResult:
		for _, s := range x.Steps {
			fmt.Fprintf(c.out, "%-12s %-10s %d ms %s\n", s.ID, s.Status, s.Duration, s.Summary)
		}
		fmt.Fprintf(c.out, "Workflow %s (%d ms; %d step(s) visited).\n", x.Status, x.Duration, len(x.Steps))
		if x.Status != "succeeded" && len(x.Steps) > 0 {
			fmt.Fprintln(c.err, "Earlier actions may already have changed external state.")
		}
	case []indexEntry:
		for _, p := range x {
			fmt.Fprintf(c.out, "%s@%s  %s\n", p.Name, p.Version, p.Description)
		}
	default:
		b, e := json.MarshalIndent(x, "", "  ")
		if e == nil {
			fmt.Fprintln(c.out, string(b))
		}
	}
}
func (c *cli) isInteractive() bool {
	f, ok := c.in.(*os.File)
	return ok && !c.f.has("non-interactive") && !c.f.has("json") && os.Getenv("CI") == "" && term.IsTerminal(int(f.Fd()))
}
func (c *cli) confirm(question string) bool {
	if !c.isInteractive() {
		return false
	}
	fmt.Fprint(c.err, question+" [y/N] ")
	s, _ := bufio.NewReader(c.in).ReadString('\n')
	return strings.EqualFold(strings.TrimSpace(s), "y") || strings.EqualFold(strings.TrimSpace(s), "yes")
}
func (c *cli) dispatch(ctx context.Context, a []string) (any, error) {
	switch a[0] {
	case "help":
		if len(a) > 2 {
			return nil, invalid("usage: runnel help [workflow|lua|cli|vault|datastore|extensions|trust]")
		}
		topic := "cli"
		if len(a) == 2 {
			topic = a[1]
		}
		switch topic {
		case "cli", "workflow", "lua", "vault", "datastore", "extensions", "trust":
			b, e := assets.ReadFile("docs/" + topic + ".md")
			return string(b), e
		}
		return nil, invalid("unknown help topic %q", topic)
	case "version":
		if e := c.f.only(); e != nil {
			return nil, e
		}
		if len(a) != 1 {
			return nil, invalid("usage: runnel version")
		}
		return "runnel " + builtinVersion, nil
	case "init":
		if e := c.f.only("example"); e != nil {
			return nil, e
		}
		if len(a) != 1 || c.f.has("example") && c.f.get("example") != "http-check" {
			return nil, invalid("usage: runnel init [--example http-check]")
		}
		return c.initProject()
	case "check", "doctor", "run":
		return c.workflow(ctx, a)
	case "search":
		if e := c.f.only(); e != nil {
			return nil, e
		}
		if len(a) != 2 {
			return nil, invalid("usage: runnel search <query>")
		}
		p, e := openProject(c.root)
		if e != nil {
			return nil, e
		}
		return p.search(ctx, a[1])
	case "extension", "skill", "datastore", "data", "vault", "runs":
		if a[0] == "extension" && len(a) >= 2 && a[1] == "restore" {
			if e := c.f.only(); e != nil {
				return nil, e
			}
			if len(a) != 2 {
				return nil, invalid("usage: runnel extension restore")
			}
			if e := restorePackages(ctx, c.root); e != nil {
				return nil, e
			}
			return "Restored and verified locked extensions without changing runnel.lock.", nil
		}
		p, e := openProject(c.root)
		if e != nil {
			return nil, e
		}
		c.s = newSession(p, c.in, c.err, c.isInteractive())
		c.s.verbose = c.f.has("verbose")
		switch a[0] {
		case "extension":
			return c.extension(ctx, a[1:])
		case "skill":
			return c.skill(ctx, a[1:])
		case "vault":
			return c.vault(ctx, a[1:])
		case "datastore":
			return c.datastore(ctx, a[1:])
		case "data", "runs":
			return c.objects(ctx, a[0], a[1:])
		}
	default:
		return nil, invalid("unknown command %q", a[0])
	}
	return nil, invalid("unknown command")
}
func (c *cli) workflow(ctx context.Context, a []string) (any, error) {
	allowed := []string{"set"}
	if a[0] == "run" {
		allowed = append(allowed, "no-record")
	}
	if e := c.f.only(allowed...); e != nil {
		return nil, e
	}
	if len(a) > 2 || a[0] == "doctor" && len(a) != 1 {
		return nil, invalid("usage: runnel %s [workflow.yaml]", a[0])
	}
	file := "runnel.yaml"
	if len(a) == 2 {
		file = a[1]
	}
	file = projectPath(c.root, file)
	root := filepath.Dir(file)
	p, e := openProject(root)
	if e != nil {
		return nil, e
	}
	w, e := readWorkflow(file)
	if e != nil && a[0] == "doctor" {
		if _, x := os.Stat(file); os.IsNotExist(x) {
			w = workflow{}
			e = nil
		}
	}
	if e != nil {
		return nil, e
	}
	in, e := w.Inputs.inputs(c.f.flags["set"], root, a[0] != "run")
	if e != nil {
		return nil, e
	}
	record := !c.f.has("no-record")
	if e = p.check(w, in, record); e != nil {
		return nil, e
	}
	if a[0] == "doctor" {
		names := make([]string, 0, len(p.vaults))
		for n := range p.vaults {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			if _, _, e = p.checkProvider(p.vaults[n], "vault", false, true, nil); e != nil {
				return nil, fmt.Errorf("vault %s: %w", n, e)
			}
		}
	}
	if a[0] != "run" {
		return "Local validation succeeded; no workflow or providers executed.", nil
	}
	c.s = newSession(p, c.in, c.err, c.isInteractive())
	c.s.inputs = in
	c.s.verbose = c.f.has("verbose")
	return c.s.run(ctx, w, record), nil
}

const exampleWorkflow = `apiVersion: runnel/v1
inputs:
  url:
    type: string
    default: https://example.org
steps:
  - id: healthcheck
    uses: "@runnel/http.request"
    with:
      method: GET
      url: "${{ inputs.url }}"
      timeout: 10s
      expected_status: 200
`

func (c *cli) initProject() (any, error) {
	r, e := os.OpenRoot(c.root)
	if e != nil {
		return nil, e
	}
	defer r.Close()
	for _, path := range []string{"runnel.yaml", "runnel.lock"} {
		if _, e := r.Lstat(path); e == nil {
			return nil, invalid("%s already exists; init does not overwrite files", path)
		} else if !os.IsNotExist(e) {
			return nil, e
		}
	}
	l := lockFile{API: "runnel.lock/v1", Packages: map[string]lockEntry{}}
	for _, n := range []string{"@runnel/http", "@runnel/datastore-fs"} {
		p, e := builtin(n)
		if e != nil {
			return nil, e
		}
		l.Packages[n] = p.Entry
	}
	b, e := yaml.Marshal(l)
	if e != nil {
		return nil, e
	}
	if e = createExclusive(r, "runnel.yaml", []byte(exampleWorkflow)); e != nil {
		return nil, e
	}
	if e = createExclusive(r, "runnel.lock", b); e != nil {
		r.Remove("runnel.yaml")
		return nil, e
	}
	return "Created runnel.yaml and runnel.lock. Next: runnel check; runnel run", nil
}
func createExclusive(r *os.Root, path string, data []byte) error {
	f, e := r.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if e != nil {
		return e
	}
	_, e = f.Write(data)
	ce := f.Close()
	if e != nil {
		return e
	}
	return ce
}
func (c *cli) extension(ctx context.Context, a []string) (any, error) {
	if len(a) != 2 {
		return nil, invalid("usage: runnel extension info/add/init/test <name|name@version|path> or runnel extension restore")
	}
	p := c.s.p
	switch a[0] {
	case "info":
		if e := c.f.only(); e != nil {
			return nil, e
		}
		x, e := p.resolve(a[1], true)
		if e != nil {
			return nil, e
		}
		b, e := readFS(x.FS, "README.md", maxDocument)
		if e != nil && !os.IsNotExist(e) {
			return nil, e
		}
		return map[string]any{"manifest": x.M, "lock": x.Entry, "readme": string(b)}, nil
	case "add":
		if e := c.f.only("with-deps"); e != nil {
			return nil, e
		}
		var x *pkg
		var e error
		if strings.HasPrefix(a[1], "@") {
			i := strings.LastIndex(a[1], "@")
			if i <= 0 || !packageName.MatchString(a[1][:i]) || !versionOK(a[1][i+1:]) {
				return nil, invalid("pass a concrete @namespace/name@version")
			}
			x, e = p.getPackage(ctx, a[1][:i], a[1][i+1:])
		} else {
			path := projectPath(p.root, a[1])
			rel, re := filepath.Rel(p.root, path)
			if re == nil && filepath.IsLocal(rel) {
				path = rel
			}
			x, e = loadPackage(os.DirFS(projectPath(p.root, path)), lockEntry{Source: "local:" + path})
		}
		if e != nil {
			return nil, e
		}
		with := c.f.has("with-deps")
		if !with && c.isInteractive() {
			hasDeps := len(x.M.Requires.Extensions) > 0
			for _, a := range x.M.Actions {
				hasDeps = hasDeps || len(a.Requires.Extensions) > 0
			}
			if hasDeps {
				with = c.confirm("Allow installation of the dependencies declared in the manifest?")
			}
		}
		e = p.install(ctx, x, with, func(s string) { fmt.Fprintln(c.err, s) })
		if e != nil {
			return nil, e
		}
		return "Locked " + x.M.Name + "@" + x.M.Version + " without executing package code.", nil
	case "init":
		if e := c.f.only(); e != nil {
			return nil, e
		}
		return c.initExtension(a[1])
	case "test":
		if e := c.f.only(); e != nil {
			return nil, e
		}
		return c.testExtension(ctx, a[1])
	default:
		return nil, invalid("unknown extension operation %q", a[0])
	}
}
func (c *cli) initExtension(name string) (any, error) {
	if !packageName.MatchString(name) {
		return nil, invalid("extension name must be @namespace/name")
	}
	dir := filepath.Join("extensions", strings.TrimPrefix(name, "@"))
	r, e := os.OpenRoot(c.root)
	if e != nil {
		return nil, e
	}
	defer r.Close()
	if e = r.MkdirAll(filepath.Dir(dir), 0755); e != nil {
		return nil, e
	}
	if e = r.Mkdir(dir, 0755); e != nil {
		return nil, e
	}
	if e = r.Mkdir(filepath.Join(dir, "tests"), 0755); e != nil {
		return nil, e
	}
	manifest := fmt.Sprintf("apiVersion: runnel.extension/v1\nname: %q\nversion: 1.0.0\nkind: actions\nruntime: lua51\nentrypoint: main.lua\nactions:\n  hello:\n    inputs:\n      name: {type: string, default: world}\n    outputs:\n      greeting: {type: string, required: true}\n", name)
	files := map[string]string{"extension.yaml": manifest, "main.lua": "return {actions={hello=function(ctx,i) return {outputs={greeting='Hello '..i.name},summary='Greeted'} end}}\n", "README.md": "# " + name + "\n\nRun the hello action with an optional name.\n", "tests/cases.yaml": "cases:\n  - action: hello\n    inputs: {name: Runnel}\n    outputs: {greeting: Hello Runnel}\n"}
	for k, b := range files {
		if e = createExclusive(r, filepath.Join(dir, k), []byte(b)); e != nil {
			return nil, e
		}
	}
	return "Created " + dir + ". Next: runnel extension test " + dir + "; runnel extension add " + dir, nil
}

const fixtureOperation = "$test"

func (c *cli) testExtension(ctx context.Context, path string) (any, error) {
	x, e := loadPackage(os.DirFS(projectPath(c.root, path)), lockEntry{})
	if e != nil {
		return nil, e
	}
	if x.M.Kind == "skill" {
		return nil, invalid("static skills are tested with skill install in an isolated project")
	}
	c.s.p.loaded[x.M.Name] = x // Both suites exercise this snapshot, not any installed version.
	var summaries []string
	var errs []error
	if _, e = fs.Stat(x.FS, "tests/test.lua"); e == nil {
		if e = c.s.p.verify(x, "", true, nil); e == nil {
			_, e = c.s.invoke(ctx, x, "", fixtureOperation, nil, nil)
		}
		if e != nil {
			errs = append(errs, fmt.Errorf("tests/test.lua: %w", e))
		} else {
			summaries = append(summaries, "Lua fixture passed")
		}
	} else if !errors.Is(e, fs.ErrNotExist) {
		errs = append(errs, e)
	}
	if b, e := readFS(x.FS, "tests/cases.yaml", maxDocument); e == nil {
		n, e := c.testActionCases(ctx, x, b)
		if e != nil {
			errs = append(errs, fmt.Errorf("tests/cases.yaml: %w", e))
		} else {
			summaries = append(summaries, fmt.Sprintf("%d case(s) passed", n))
		}
	} else if !errors.Is(e, fs.ErrNotExist) {
		errs = append(errs, e)
	}
	if e = errors.Join(errs...); e != nil {
		return nil, e
	}
	if len(summaries) == 0 {
		if x.M.Kind != "actions" {
			return nil, invalid("Lua providers require tests/test.lua")
		}
		return nil, missing("provide tests/cases.yaml or tests/test.lua for %s", x.M.Name)
	}
	return x.M.Name + ": " + strings.Join(summaries, "; "), nil
}

func (c *cli) testActionCases(ctx context.Context, x *pkg, b []byte) (int, error) {
	if x.M.Kind != "actions" {
		return 0, invalid("YAML cases are only supported for action packages")
	}
	var suite struct {
		Cases []struct {
			Action  string         `yaml:"action"`
			Inputs  map[string]any `yaml:"inputs"`
			Outputs map[string]any `yaml:"outputs"`
			Error   string         `yaml:"error,omitempty"`
		} `yaml:"cases"`
	}
	if e := strictYAML(b, &suite); e != nil || len(suite.Cases) == 0 {
		return 0, invalid("invalid or empty extension test suite: %v", e)
	}
	for i, t := range suite.Cases {
		if !ident.MatchString(t.Action) {
			return 0, invalid("case %d: invalid action name", i+1)
		}
		got, _, e := c.s.action(ctx, x.M.Name+"."+t.Action, t.Inputs, nil)
		if t.Error != "" {
			if e != nil && strings.Contains(e.Error(), t.Error) {
				continue
			}
			return 0, fmt.Errorf("case %d: expected an error matching fixture", i+1)
		}
		if e != nil {
			return 0, fmt.Errorf("case %d: %w", i+1, e)
		}
		if e = compareFixtureOutputs(got, t.Outputs); e != nil {
			return 0, fmt.Errorf("case %d: %w", i+1, e)
		}
	}
	return len(suite.Cases), nil
}

func compareFixtureOutputs(got, want map[string]any) error {
	keys := make([]string, 0, len(got)+len(want))
	for k := range got {
		keys = append(keys, k)
	}
	for k := range want {
		if _, ok := got[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		g, gok := got[key]
		w, wok := want[key]
		gb, ge := json.Marshal(g)
		wb, we := json.Marshal(w)
		if ge != nil || we != nil {
			return fmt.Errorf("field %s: cannot compare non-JSON fixture output", key)
		}
		if !gok || !wok || string(gb) != string(wb) {
			return fmt.Errorf("field %s: outputs differ from fixture", key)
		}
	}
	if (got == nil) != (want == nil) {
		return fmt.Errorf("outputs differ from fixture; use outputs: {} for no outputs")
	}
	return nil
}

func (c *cli) skill(ctx context.Context, a []string) (any, error) {
	if len(a) != 2 || a[0] != "install" || !c.f.has("project") {
		return nil, invalid("usage: runnel skill install <package> --project [--force]")
	}
	if e := c.f.only("project", "force"); e != nil {
		return nil, e
	}
	p := c.s.p
	x, e := p.resolve(a[1], true)
	if e != nil {
		return nil, e
	}
	if x.M.Kind != "skill" {
		return nil, invalid("%s is not a skill package", a[1])
	}
	r, e := os.OpenRoot(p.root)
	if e != nil {
		return nil, e
	}
	defer r.Close()
	type pending struct {
		path string
		b    []byte
	}
	var changes []pending
	var conflicts []string
	e = fs.WalkDir(x.FS, "skills", func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.IsDir() {
			return nil
		}
		target := filepath.Join(".pi", path)
		b, e := readFS(x.FS, path, maxDocument)
		if e != nil {
			return e
		}
		if e = noSymlinks(r, target); e != nil {
			return e
		}
		old, e := rootRead(r, target, maxDocument)
		if e == nil {
			if string(old) == string(b) {
				return nil
			}
			conflicts = append(conflicts, target)
		} else if !os.IsNotExist(e) {
			return e
		}
		changes = append(changes, pending{target, b})
		return nil
	})
	if e != nil {
		return nil, e
	}
	if len(conflicts) > 0 && !c.f.has("force") && !c.confirm("Overwrite modified skills: "+strings.Join(conflicts, ", ")+"?") {
		return nil, invalid("modified skills: %s; review them or explicitly pass --force", strings.Join(conflicts, ", "))
	}
	if _, locked := p.lock.Packages[x.M.Name]; !locked {
		if e = p.install(ctx, x, false, func(string) {}); e != nil {
			return nil, e
		}
	}
	for _, f := range changes {
		if e = noSymlinks(r, f.path); e != nil {
			return nil, e
		}
		if e = r.MkdirAll(filepath.Dir(f.path), 0755); e != nil {
			return nil, e
		}
		if e = atomic(r, f.path, f.b, 0644); e != nil {
			return nil, e
		}
	}
	return "Project skills installed. In Pi, review project trust, use /reload if needed, then /skill:runnel or /skill:runnel-extension.", nil
}
func noSymlinks(r *os.Root, p string) error {
	part := ""
	for _, s := range strings.Split(p, "/") {
		part = filepath.Join(part, s)
		st, e := r.Lstat(part)
		if os.IsNotExist(e) {
			return nil
		}
		if e != nil {
			return e
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return invalid("refusing symlink %s", part)
		}
	}
	return nil
}
func rootRead(r *os.Root, p string, n int64) ([]byte, error) {
	f, e := r.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	s, e := f.Stat()
	if e != nil {
		return nil, e
	}
	if !s.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %s", p)
	}
	return readLimit(f, n)
}
func (c *cli) configured(ctx context.Context, kind string) (providerSpec, *pkg, error) {
	p := c.s.p
	name := c.f.get("provider")
	path := c.f.get("config")
	if name == "" || path == "" {
		return providerSpec{}, nil, missing("pass --provider @namespace/name and --config provider.yaml (a mapping of non-secret settings)")
	}
	var cfg map[string]any
	b, e := readFile(projectPath(p.root, path), maxDocument)
	if e != nil {
		return providerSpec{}, nil, e
	}
	if e = strictYAML(b, &cfg); e != nil {
		return providerSpec{}, nil, invalid("provider config: %v", e)
	}
	s := providerSpec{name, cfg}
	_, locked := p.lock.Packages[name]
	x, _, e := p.checkProvider(s, kind, !locked, false, nil)
	if e != nil {
		return s, nil, e
	}
	if !locked {
		if !c.f.has("confirm") && !c.confirm("Add built-in provider "+name+" to the project lock?") {
			return s, nil, missing("confirm adding %s with --confirm or install with extension add", name)
		}
		if e = p.install(ctx, x, false, func(string) {}); e != nil {
			return s, nil, e
		}
	}
	return s, x, nil
}
func writeConfig(root, path string, v any) error {
	r, e := os.OpenRoot(root)
	if e != nil {
		return e
	}
	defer r.Close()
	if e = r.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	b, e := yaml.Marshal(v)
	if e != nil {
		return e
	}
	return atomic(r, path, b, 0600)
}
func (c *cli) vault(ctx context.Context, a []string) (any, error) {
	if len(a) < 2 || len(a) > 3 || !ident.MatchString(a[1]) {
		return nil, invalid("usage: runnel vault add/test/get/put <vault> [key]")
	}
	p := c.s.p
	n := a[1]
	if a[0] == "add" {
		if e := c.f.only("provider", "config", "confirm", "force"); e != nil {
			return nil, e
		}
		if len(a) != 2 {
			return nil, invalid("vault add takes a vault name")
		}
		if _, ok := p.vaults[n]; ok && !c.f.has("force") && !c.confirm("Replace vault configuration (local override still takes precedence)?") {
			return nil, invalid("vault already exists; review its configuration and use --force")
		}
		spec, _, e := c.configured(ctx, "vault")
		if e != nil {
			return nil, e
		}
		v := vaultConfig{Vaults: map[string]providerSpec{}}
		path := ".runnel/vaults.yaml"
		if e = readOptional(filepath.Join(p.root, path), &v); e != nil {
			return nil, e
		}
		if v.Vaults == nil {
			v.Vaults = map[string]providerSpec{}
		}
		v.Vaults[n] = spec
		return "Configured vault " + n + ". Keep .runnel/vaults.local.yaml out of Git.", writeConfig(p.root, path, v)
	}
	spec, ok := p.vaults[n]
	if !ok {
		return nil, missing("vault %q not configured; run runnel vault add", n)
	}
	switch a[0] {
	case "test":
		if e := c.f.only("key"); e != nil {
			return nil, e
		}
		if len(a) != 2 {
			return nil, invalid("vault test uses --key, not a positional key")
		}
		if c.f.has("key") {
			if _, e := c.s.vaultGet(ctx, n, c.f.get("key")); e != nil {
				return nil, e
			}
			return "Vault value accessible (not displayed).", nil
		}
		if _, _, e := p.checkProvider(spec, "vault", false, true, nil); e != nil {
			return nil, e
		}
		return "Local vault configuration and dependencies valid; decryption not attempted.", nil
	case "get":
		if e := c.f.only("reveal"); e != nil {
			return nil, e
		}
		if len(a) != 3 {
			return nil, invalid("vault get needs a key")
		}
		v, e := c.s.vaultGet(ctx, n, a[2])
		if e != nil {
			return nil, e
		}
		if c.f.has("reveal") {
			return string(v), nil
		}
		return "<secret>", nil
	case "put":
		if e := c.f.only("stdin"); e != nil {
			return nil, e
		}
		if len(a) != 3 {
			return nil, invalid("vault put needs a key, not a secret argument")
		}
		x, cfg, e := p.checkProvider(spec, "vault", false, true, nil)
		if e != nil {
			return nil, e
		}
		if !x.M.has("put") {
			return nil, fail(1, "unsupported", "Choose a provider that supports writing.", "vault provider %s does not support put", x.M.Name)
		}
		var value string
		if c.f.has("stdin") {
			b, re := readLimit(c.in, maxDocument)
			e = re
			value = string(b)
		} else {
			value, e = c.s.prompt("Secret value")
		}
		if e != nil {
			return nil, e
		}
		c.s.remember(value)
		c.s.providerActive++
		_, e = c.s.invoke(ctx, x, "", "put", []any{cfg, a[2], value}, nil)
		c.s.providerActive--
		return "Vault value written.", e
	}
	return nil, invalid("unknown vault operation")
}
func (c *cli) datastore(ctx context.Context, a []string) (any, error) {
	if len(a) != 1 {
		return nil, invalid("usage: runnel datastore info/setup/test")
	}
	p := c.s.p
	switch a[0] {
	case "info":
		if e := c.f.only(); e != nil {
			return nil, e
		}
		s, implicit := p.storeSpec()
		x, cfg, e := p.checkProvider(s, "datastore", implicit, false, nil)
		if e != nil {
			return nil, e
		}
		v := map[string]any{"provider": x.M.Name, "version": x.M.Version, "guarantees": x.M.Guarantees, "operations": x.M.Operations, "max_object_bytes": p.config.MaxObject}
		for _, k := range []string{"path", "bucket", "prefix", "region", "endpoint", "write_mode", "path_style"} {
			if k == "endpoint" {
				if s, ok := cfg[k].(string); ok && !publicEndpoint.MatchString(s) {
					v[k] = "<invalid endpoint omitted>"
					continue
				}
			}
			if t, ok := cfg[k]; ok {
				v[k] = t
			}
		}
		return v, nil
	case "setup":
		if e := c.f.only("provider", "config", "switch-without-migration", "confirm"); e != nil {
			return nil, e
		}
		if !c.f.has("switch-without-migration") && !c.confirm("Change datastore without migrating or deleting old data?") {
			return nil, missing("datastore setup does not migrate or remove data; confirm with --switch-without-migration")
		}
		s, _, e := c.configured(ctx, "datastore")
		if e != nil {
			return nil, e
		}
		p.config.Datastore = &s
		return "Datastore configured. No data was migrated or deleted.", writeConfig(p.root, ".runnel/config.yaml", p.config)
	case "test":
		if e := c.f.only("confirm"); e != nil {
			return nil, e
		}
		if !c.f.has("confirm") && !c.confirm("Perform a read-only listing of the active datastore?") {
			return nil, missing("use datastore test --confirm for a read-only listing")
		}
		if _, e := c.s.list(ctx, "data/", "", 1); e != nil {
			return nil, e
		}
		return "Datastore list succeeded (read-only; write access was not tested).", nil
	}
	return nil, invalid("unknown datastore operation")
}
func (c *cli) objects(ctx context.Context, group string, a []string) (any, error) {
	if len(a) == 0 {
		return nil, invalid("missing %s operation", group)
	}
	s := c.s
	prefix := "data/"
	if group == "runs" {
		prefix = "runs/"
		if a[0] != "get" && a[0] != "list" {
			return nil, invalid("usage: runnel runs list/get [id]")
		}
	}
	if a[0] == "list" {
		if e := c.f.only("cursor", "limit"); e != nil {
			return nil, e
		}
		limit := 100
		var e error
		if c.f.has("limit") {
			limit, e = strconv.Atoi(c.f.get("limit"))
			if e != nil {
				return nil, invalid("invalid --limit")
			}
		}
		if len(a) > 2 {
			return nil, invalid("list takes at most one prefix")
		}
		filter := ""
		if len(a) == 2 {
			filter = a[1]
		}
		if !keyOK(filter, true) {
			return nil, invalid("invalid listing prefix")
		}
		page, e := s.list(ctx, prefix+filter, c.f.get("cursor"), limit)
		for i, k := range page.Keys {
			page.Keys[i] = strings.TrimPrefix(k, prefix)
		}
		return page, e
	}
	if len(a) < 2 || !keyOK(a[1], false) {
		return nil, invalid("object operation requires a valid key")
	}
	key := prefix + a[1]
	if a[0] == "put" {
		if e := c.f.only("stdin"); e != nil {
			return nil, e
		}
		if !c.f.has("stdin") || len(a) != 2 {
			return nil, invalid("usage: runnel data put <key> --stdin")
		}
		b, e := readLimit(c.in, int64(s.p.config.MaxObject))
		if e != nil {
			return nil, e
		}
		v, e := parseJSON(b)
		if e != nil {
			return nil, invalid("%v", e)
		}
		return "Object written.", s.dataPut(ctx, a[1], v)
	}
	if e := c.f.only("force"); e != nil {
		return nil, e
	}
	switch a[0] {
	case "get", "delete":
		if len(a) != 2 || c.f.has("force") {
			return nil, invalid("get/delete takes one key")
		}
		if a[0] == "delete" {
			ok, e := s.delete(ctx, key)
			return map[string]any{"deleted": ok}, e
		}
		b, e := s.bytesGet(ctx, key)
		if e != nil {
			return nil, e
		}
		v, e := parseJSON(b)
		return map[string]any{"value": v}, e
	case "get-file", "put-file":
		if len(a) != 3 {
			return nil, invalid("file operation requires key and local path")
		}
		path := projectPath(s.p.root, a[2])
		if a[0] == "put-file" {
			if c.f.has("force") {
				return nil, invalid("--force only applies to get-file")
			}
			b, e := readFile(path, int64(s.p.config.MaxObject))
			if e != nil {
				return nil, e
			}
			return "File stored.", s.bytesPut(ctx, key, b)
		}
		b, e := s.bytesGet(ctx, key)
		if e != nil {
			return nil, e
		}
		if c.f.has("force") {
			e = atomicPath(path, b, 0600)
		} else {
			f, er := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if er != nil {
				return nil, er
			}
			_, e = f.Write(b)
			ce := f.Close()
			if e == nil {
				e = ce
			} else {
				os.Remove(path)
			}
		}
		return "File retrieved.", e
	}
	return nil, invalid("unknown object operation")
}
