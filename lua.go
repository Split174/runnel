package runnel

import (
	"context"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
	lua "github.com/yuin/gopher-lua"
	"go.yaml.in/yaml/v3"
)

type session struct {
	p              *project
	in             io.Reader
	log            io.Writer
	interactive    bool
	verbose        bool
	inputs         map[string]any
	outputs        map[string]map[string]any
	redactions     []string
	providerActive int
	storePkg       *pkg
	storeConfig    map[string]any
}

func newSession(p *project, in io.Reader, log io.Writer, interactive bool) *session {
	return &session{p: p, in: in, log: log, interactive: interactive, outputs: map[string]map[string]any{}}
}
func (s *session) remember(t string) {
	if t == "" {
		return
	}
	for _, v := range s.redactions {
		if t == v {
			return
		}
	}
	s.redactions = append(s.redactions, t)
	sort.SliceStable(s.redactions, func(i, j int) bool { return len(s.redactions[i]) > len(s.redactions[j]) })
}
func (s *session) redact(t string) string {
	if len(s.redactions) == 0 {
		return t
	}
	pairs := make([]string, 0, len(s.redactions)*2)
	for _, v := range s.redactions {
		pairs = append(pairs, v, "<secret>")
	}
	return strings.NewReplacer(pairs...).Replace(t)
}
func (s *session) mask(v any) any {
	switch x := v.(type) {
	case string:
		return s.redact(x)
	case map[string]any:
		m := map[string]any{}
		for k, y := range x {
			m[s.redact(k)] = s.mask(y)
		}
		return m
	case []any:
		a := make([]any, len(x))
		for i, y := range x {
			a[i] = s.mask(y)
		}
		return a
	}
	return v
}

type luaNull struct{}
type luaBridge struct {
	L        *lua.LState
	arr, obj *lua.LTable
	null     *lua.LUserData
	s        *session
}

func newBridge(L *lua.LState, s *session) *luaBridge {
	b := &luaBridge{L: L, arr: L.NewTable(), obj: L.NewTable(), s: s}
	b.null = L.NewUserData()
	b.null.Value = luaNull{}
	mt := L.NewTable()
	L.SetField(mt, "__tostring", L.NewFunction(func(l *lua.LState) int { l.Push(lua.LString("null")); return 1 }))
	L.SetMetatable(b.null, mt)
	return b
}
func (b *luaBridge) raise(e error) {
	u := b.L.NewUserData()
	u.Value = e
	mt := b.L.NewTable()
	b.L.SetField(mt, "__index", b.goValue(map[string]any{"code": issue(e).Code, "message": b.s.redact(e.Error())}))
	b.L.SetField(mt, "__tostring", b.L.NewFunction(func(l *lua.LState) int { l.Push(lua.LString(b.s.redact(e.Error()))); return 1 }))
	b.L.SetMetatable(u, mt)
	b.L.Error(u, 1)
}
func (b *luaBridge) goValue(v any) lua.LValue {
	switch x := v.(type) {
	case nil:
		return b.null
	case bool:
		return lua.LBool(x)
	case string:
		return lua.LString(x)
	case secret:
		u := b.L.NewUserData()
		u.Value = x
		mt := b.L.NewTable()
		b.L.SetField(mt, "__tostring", b.L.NewFunction(func(l *lua.LState) int { l.Push(lua.LString("<secret>")); return 1 }))
		b.L.SetMetatable(u, mt)
		return u
	case time.Time, toml.LocalDate, toml.LocalTime, toml.LocalDateTime, tomlFloat:
		u := b.L.NewUserData()
		u.Value = x
		return u
	case map[string]any:
		t := b.L.NewTable()
		b.L.SetMetatable(t, b.obj)
		for k, y := range x {
			t.RawSetString(k, b.goValue(y))
		}
		return t
	case []any:
		t := b.L.NewTable()
		b.L.SetMetatable(t, b.arr)
		for _, y := range x {
			t.Append(b.goValue(y))
		}
		return t
	case page:
		a := make([]any, 0, len(x.Keys))
		for _, k := range x.Keys {
			a = append(a, k)
		}
		m := map[string]any{"keys": a}
		if x.Cursor != "" {
			m["cursor"] = x.Cursor
		}
		return b.goValue(m)
	default:
		if n, ok := number(x); ok {
			return lua.LNumber(n)
		}
		b.raise(fmt.Errorf("unsupported value or number outside Lua's safe range"))
		return lua.LNil
	}
}
func (b *luaBridge) fromLua(v lua.LValue, seen map[*lua.LTable]bool, depth int) (any, error) {
	if depth > 100 {
		return nil, fmt.Errorf("Lua value nesting exceeds limit")
	}
	switch x := v.(type) {
	case *lua.LNilType:
		return nil, nil
	case lua.LBool:
		return bool(x), nil
	case lua.LString:
		return string(x), nil
	case lua.LNumber:
		if n, ok := number(float64(x)); ok {
			return n, nil
		}
		return nil, fmt.Errorf("number outside Lua's safe range")
	case *lua.LUserData:
		switch x.Value.(type) {
		case luaNull:
			return nil, nil
		case secret, time.Time, toml.LocalDate, toml.LocalTime, toml.LocalDateTime, tomlFloat:
			return x.Value, nil
		}
	case *lua.LTable:
		if seen[x] {
			return nil, fmt.Errorf("cyclic Lua table")
		}
		seen[x] = true
		defer delete(seen, x)
		m := map[string]any{}
		a := map[int]any{}
		var e error
		x.ForEach(func(k, y lua.LValue) {
			if e != nil {
				return
			}
			v, err := b.fromLua(y, seen, depth+1)
			if err != nil {
				e = err
				return
			}
			switch k := k.(type) {
			case lua.LString:
				m[string(k)] = v
			case lua.LNumber:
				i := int(k)
				if i < 1 || i > 1000000 || lua.LNumber(i) != k {
					e = fmt.Errorf("invalid array index")
					return
				}
				a[i] = v
			default:
				e = fmt.Errorf("invalid table key")
			}
		})
		if e != nil {
			return nil, e
		}
		mt := b.L.GetMetatable(x)
		if len(a) > 0 || mt == b.arr {
			if len(m) > 0 || mt == b.obj {
				return nil, fmt.Errorf("mixed Lua array/object")
			}
			arr := make([]any, len(a))
			for i := 1; i <= len(a); i++ {
				y, ok := a[i]
				if !ok {
					return nil, fmt.Errorf("sparse Lua array")
				}
				arr[i-1] = y
			}
			return arr, nil
		}
		return m, nil
	}
	return nil, fmt.Errorf("unsupported Lua value type %s", v.Type())
}
func (b *luaBridge) value(i int) any {
	v, e := b.fromLua(b.L.Get(i), map[*lua.LTable]bool{}, 0)
	if e != nil {
		b.raise(e)
	}
	return v
}
func (b *luaBridge) table(i int) map[string]any {
	m, ok := b.value(i).(map[string]any)
	if !ok {
		b.raise(fmt.Errorf("argument %d must be an object", i))
	}
	return m
}
func (b *luaBridge) result(v any, e error) int {
	if e != nil {
		b.raise(e)
	}
	b.L.Push(b.goValue(v))
	return 1
}
func (b *luaBridge) funcs(f map[string]lua.LGFunction) *lua.LTable {
	return b.L.SetFuncs(b.L.NewTable(), f)
}
func (b *luaBridge) formats(format string) *lua.LTable {
	L := b.L
	t := b.funcs(map[string]lua.LGFunction{"decode": func(L *lua.LState) int { return b.result(decodeFormat(format, L.CheckString(1))) }, "encode": func(L *lua.LState) int { out, e := encodeFormat(format, b.value(1)); return b.result(string(out), e) }})
	if format == "yaml" {
		L.SetField(t, "document", L.NewFunction(func(L *lua.LState) int { return b.yamlDocument(L.CheckString(1)) }))
	}
	return t
}
func (b *luaBridge) yamlDocument(s string) int {
	d, e := document([]byte(s))
	if e != nil {
		b.raise(e)
	}
	root := d.Content[0]
	at := func(s string) (*yaml.Node, bool) {
		p, e := pointer(s)
		if e != nil {
			b.raise(e)
		}
		return nodeAt(root, p)
	}
	get := func(n *yaml.Node) any {
		var v any
		if e := n.Decode(&v); e != nil {
			b.raise(fmt.Errorf("invalid YAML value"))
		}
		return v
	}
	node := func(i int) *yaml.Node {
		enc, e := encodeFormat("yaml", b.value(i))
		if e != nil {
			b.raise(e)
		}
		d, e := document(enc)
		if e != nil {
			b.raise(e)
		}
		return d.Content[0]
	}
	L := b.L
	doc := b.funcs(map[string]lua.LGFunction{
		"get": func(L *lua.LState) int {
			if n, ok := at(L.CheckString(2)); ok {
				return b.result(get(n), nil)
			}
			L.Push(lua.LNil)
			return 1
		},
		"find": func(L *lua.LState) int {
			p, k := L.CheckString(2), L.CheckString(3)
			v := b.value(4)
			n, ok := at(p)
			if !ok || n.Kind != yaml.SequenceNode {
				b.raise(fmt.Errorf("find expects a sequence pointer"))
			}
			for i, y := range n.Content {
				if x, ok := nodeAt(y, []string{k}); ok {
					a, _ := scalar(get(x))
					c, _ := scalar(v)
					if fmt.Sprintf("%T", get(x)) == fmt.Sprintf("%T", v) && a == c {
						return b.result(fmt.Sprintf("%s/%d", p, i), nil)
					}
					if n1, ok1 := number(get(x)); ok1 {
						if n2, ok2 := number(v); ok2 && n1 == n2 {
							return b.result(fmt.Sprintf("%s/%d", p, i), nil)
						}
					}
				}
			}
			L.Push(lua.LNil)
			return 1
		},
		"set": func(L *lua.LState) int {
			n, ok := at(L.CheckString(2))
			if !ok {
				b.raise(fmt.Errorf("YAML pointer not found"))
			}
			replaceNode(n, node(3))
			return 0
		},
		"merge": func(L *lua.LState) int {
			n, ok := at(L.CheckString(2))
			other := node(3)
			if !ok || n.Kind != yaml.MappingNode || other.Kind != yaml.MappingNode {
				b.raise(fmt.Errorf("merge expects two mappings"))
			}
			for i := 0; i < len(other.Content); i += 2 {
				k, v := other.Content[i], other.Content[i+1]
				if old, ok := nodeAt(n, []string{k.Value}); ok {
					replaceNode(old, v)
				} else {
					n.Content = append(n.Content, k, v)
				}
			}
			return 0
		},
		"append": func(L *lua.LState) int {
			n, ok := at(L.CheckString(2))
			if !ok || n.Kind != yaml.SequenceNode {
				b.raise(fmt.Errorf("append expects a sequence"))
			}
			n.Content = append(n.Content, node(3))
			return 0
		},
		"encode": func(L *lua.LState) int { x, e := yaml.Marshal(d); return b.result(string(x), e) },
	})
	L.Push(doc)
	return 1
}
func replaceNode(n, v *yaml.Node) {
	v.HeadComment, v.LineComment, v.FootComment = n.HeadComment, n.LineComment, n.FootComment
	*n = *v
}
func (s *session) action(ctx context.Context, uses string, in map[string]any, stack []string) (map[string]any, string, error) {
	name, a, e := splitUses(uses)
	if e != nil {
		return nil, "", e
	}
	for _, n := range stack {
		if n == name {
			return nil, "", fmt.Errorf("runtime dependency cycle: %s -> %s", strings.Join(stack, " -> "), name)
		}
	}
	if len(stack) >= 32 {
		return nil, "", fmt.Errorf("runtime dependency depth exceeded")
	}
	p, e := s.p.resolve(name, false)
	if e != nil {
		return nil, "", e
	}
	if e = s.p.verify(p, a, true, nil); e != nil {
		return nil, "", e
	}
	spec := p.M.Actions[a]
	m, e := spec.Inputs.values(in, s.p.root, nil)
	if e != nil {
		return nil, "", invalid("%s inputs: %v", uses, e)
	}
	if e = validateFiles(spec.Requires.Files, m, uses); e != nil {
		return nil, "", e
	}
	v, e := s.invoke(ctx, p, a, a, []any{m}, append(stack, name))
	if e != nil {
		return nil, "", fmt.Errorf("%s: %w", uses, e)
	}
	r, ok := v.(map[string]any)
	if !ok {
		return nil, "", fmt.Errorf("%s: expected action result object", uses)
	}
	out, ok := r["outputs"].(map[string]any)
	if !ok {
		return nil, "", fmt.Errorf("%s: expected result.outputs object", uses)
	}
	checked, e := spec.Outputs.values(out, s.p.root, nil)
	if e != nil {
		return nil, "", fmt.Errorf("%s output schema: %s", uses, e)
	}
	summary, _ := r["summary"].(string)
	if len(summary) > 256 {
		summary = summary[:256] + "…"
	}
	return checked, summary, nil
}
func (s *session) invoke(ctx context.Context, p *pkg, action, op string, args []any, stack []string) (out any, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	L := lua.NewState(lua.Options{SkipOpenLibs: true})
	defer L.Close()
	L.SetContext(ctx)
	lua.OpenBase(L)
	lua.OpenTable(L)
	lua.OpenString(L)
	lua.OpenMath(L)
	for _, k := range []string{"dofile", "loadfile", "load", "loadstring", "module", "require", "print"} {
		L.SetGlobal(k, lua.LNil)
	}
	b := newBridge(L, s)
	defer func() {
		if v := recover(); v != nil {
			if e, ok := v.(*lua.ApiError); ok {
				err = s.luaError(ctx, e, p)
			} else {
				panic(v)
			}
		}
	}()
	code, e := readFS(p.FS, p.M.Entry, maxDocument)
	if e != nil {
		return nil, e
	}
	f, e := L.Load(strings.NewReader(string(code)), p.M.Name+"/"+p.M.Entry)
	if e != nil {
		return nil, s.luaError(ctx, e, p)
	}
	if e = L.CallByParam(lua.P{Fn: f, NRet: 1, Protect: true}); e != nil {
		return nil, s.luaError(ctx, e, p)
	}
	mod, ok := L.Get(-1).(*lua.LTable)
	if !ok {
		return nil, fmt.Errorf("module must return a table")
	}
	L.Pop(1)
	if op == fixtureOperation {
		source, e := readFS(p.FS, "tests/test.lua", maxDocument)
		if e != nil {
			return nil, e
		}
		suite, e := L.Load(strings.NewReader(string(source)), p.M.Name+"/tests/test.lua")
		if e != nil {
			return nil, s.luaError(ctx, e, p)
		}
		if e = L.CallByParam(lua.P{Fn: suite, NRet: 1, Protect: true}); e != nil {
			return nil, s.luaError(ctx, e, p)
		}
		check, ok := L.Get(-1).(*lua.LFunction)
		if !ok {
			return nil, fmt.Errorf("tests/test.lua must return a function")
		}
		L.Pop(1)
		host := b.host(ctx, p, "", nil)
		if p.M.Kind == "actions" {
			L.SetField(host, "test_action", L.NewFunction(func(L *lua.LState) int {
				name := L.CheckString(1)
				if !ident.MatchString(name) {
					return b.result(nil, invalid("test_action expects an action name from this package"))
				}
				outputs, _, e := s.action(ctx, p.M.Name+"."+name, b.table(2), nil)
				return b.result(outputs, e)
			}))
		}
		if e = L.CallByParam(lua.P{Fn: check, NRet: 0, Protect: true}, host, mod); e != nil {
			return nil, s.luaError(ctx, e, p)
		}
		return true, nil
	}
	if p.M.Kind == "actions" {
		mod, ok = mod.RawGetString("actions").(*lua.LTable)
		if !ok {
			return nil, fmt.Errorf("module must export actions table")
		}
	}
	fn, ok := mod.RawGetString(op).(*lua.LFunction)
	if !ok {
		return nil, fmt.Errorf("module lacks implementation for %s", op)
	}
	av := []lua.LValue{b.host(ctx, p, action, stack)}
	for _, v := range args {
		av = append(av, b.goValue(v))
	}
	if e = L.CallByParam(lua.P{Fn: fn, NRet: 1, Protect: true}, av...); e != nil {
		return nil, s.luaError(ctx, e, p)
	}
	return b.fromLua(L.Get(-1), map[*lua.LTable]bool{}, 0)
}
func (s *session) luaError(ctx context.Context, e error, p *pkg) error {
	if ctx.Err() != nil {
		return fmt.Errorf("Lua execution ended: %w", ctx.Err())
	}
	if a, ok := e.(*lua.ApiError); ok {
		if u, ok := a.Object.(*lua.LUserData); ok {
			if underlying, ok := u.Value.(error); ok {
				return underlying
			}
		}
		msg := a.Object.String()
		if s.verbose && a.StackTrace != "" {
			msg += "\n" + a.StackTrace
		}
		if p.M.Kind == "vault" && !strings.HasPrefix(msg, p.M.Name) {
			return fmt.Errorf("vault Lua execution failed")
		}
		return fmt.Errorf("%s", s.redact(msg))
	}
	return e
}
func (b *luaBridge) host(ctx context.Context, p *pkg, action string, stack []string) *lua.LTable {
	L := b.L
	s := b.s
	ctxT := b.funcs(map[string]lua.LGFunction{
		"log": func(L *lua.LState) int {
			if p.M.Kind != "vault" {
				fmt.Fprintln(s.log, s.redact(L.CheckString(1)))
			}
			return 0
		},
		"exec": func(L *lua.LState) int {
			m := map[string]any{}
			if L.GetTop() > 1 {
				m = b.table(2)
			}
			return b.result(runProcess(ctx, s.p.root, b.value(1), m))
		},
		"prompt_secret": func(L *lua.LState) int {
			t, e := s.prompt(L.CheckString(1))
			if e != nil {
				return b.result(nil, e)
			}
			s.remember(t)
			return b.result(secret(t), nil)
		},
		"call": func(L *lua.LState) int {
			u := L.CheckString(1)
			n, a, e := splitUses(u)
			if e != nil {
				return b.result(nil, e)
			}
			for _, d := range mergeDeps(p.M, action) {
				if n == d.Name {
					for _, allowed := range d.Actions {
						if allowed == a {
							m, _, e := s.action(ctx, u, b.table(2), stack)
							return b.result(m, e)
						}
					}
				}
			}
			return b.result(nil, fmt.Errorf("%s: undeclared ctx.call action %s", p.M.Name, u))
		},
		"fail": func(L *lua.LState) int {
			c, m := L.CheckString(1), L.CheckString(2)
			switch c {
			case "not_found", "conflict", "unavailable", "access_denied", "unsupported", "missing_setup", "timeout", "uncertain_write", "invalid":
			default:
				c = "execution_failed"
			}
			exit := 1
			if c == "missing_setup" {
				exit = 3
			}
			return b.result(nil, fail(exit, c, "Review the provider configuration and external state.", "%s", m))
		},
		"object": func(L *lua.LState) int {
			t := L.OptTable(1, L.NewTable())
			L.SetMetatable(t, b.obj)
			L.Push(t)
			return 1
		},
		"array": func(L *lua.LState) int {
			t := L.OptTable(1, L.NewTable())
			L.SetMetatable(t, b.arr)
			L.Push(t)
			return 1
		},
	})
	L.SetField(ctxT, "null", b.null)
	L.SetField(ctxT, "max_object_bytes", lua.LNumber(s.p.config.MaxObject))
	for _, f := range []string{"json", "yaml", "toml"} {
		L.SetField(ctxT, f, b.formats(f))
	}
	L.SetField(ctxT, "env", b.funcs(map[string]lua.LGFunction{"get": func(L *lua.LState) int {
		v, ok := os.LookupEnv(L.CheckString(1))
		if !ok {
			L.Push(lua.LNil)
			return 1
		}
		return b.result(v, nil)
	}}))
	L.SetField(ctxT, "secret", b.funcs(map[string]lua.LGFunction{"wrap": func(L *lua.LState) int { v := L.CheckString(1); s.remember(v); return b.result(secret(v), nil) }, "reveal": func(L *lua.LState) int {
		v, ok := b.value(1).(secret)
		if !ok {
			return b.result(nil, fmt.Errorf("expected secret"))
		}
		s.remember(string(v))
		return b.result(string(v), nil)
	}}))
	L.SetField(ctxT, "http", b.funcs(map[string]lua.LGFunction{"request": func(L *lua.LState) int { return b.result(httpRequest(ctx, s.p.root, b.table(1))) }}))
	L.SetField(ctxT, "fs", b.fs())
	L.SetField(ctxT, "data", b.data(ctx))
	L.SetField(ctxT, "objects", b.funcs(map[string]lua.LGFunction{"filesystem": func(L *lua.LState) int {
		op, cfg, k := L.CheckString(1), b.table(2), L.CheckString(3)
		if p.M.Kind != "datastore" || !keyOK(k, op == "list") {
			return b.result(nil, fmt.Errorf("invalid filesystem object operation"))
		}
		if _, ok := cfg["path"].(string); !ok {
			return b.result(nil, fmt.Errorf("filesystem objects require a path"))
		}
		var bytes []byte
		cursor := ""
		limit := 100
		switch op {
		case "put":
			bytes = []byte(L.CheckString(4))
		case "list":
			cursor = L.CheckString(4)
			limit = L.CheckInt(5)
			if limit < 1 || limit > 1000 {
				return b.result(nil, fmt.Errorf("invalid filesystem list limit"))
			}
		}
		v, e := fsObjects(s.p.root, cfg, op, k, bytes, cursor, limit, s.p.config.MaxObject)
		if v == nil && e == nil {
			L.Push(lua.LNil)
			return 1
		}
		return b.result(v, e)
	}}))
	return ctxT
}
