package runnel

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	lua "github.com/yuin/gopher-lua"
	"golang.org/x/term"
)

func timeout(m map[string]any, d time.Duration) (time.Duration, error) {
	x, ok := m["timeout"]
	if !ok {
		return d, nil
	}
	str, ok := x.(string)
	if !ok {
		return 0, fmt.Errorf("timeout must be a duration string")
	}
	t, e := time.ParseDuration(str)
	if e != nil || t <= 0 {
		return 0, fmt.Errorf("invalid positive timeout")
	}
	return t, nil
}

type capped struct {
	b        bytes.Buffer
	max      int
	overflow bool
	cancel   context.CancelFunc
}

func (w *capped) Write(p []byte) (int, error) {
	if w.b.Len()+len(p) > w.max {
		w.overflow = true
		w.cancel()
		return 0, fmt.Errorf("process output exceeds limit")
	}
	return w.b.Write(p)
}
func runProcess(ctx context.Context, root string, args any, opts map[string]any) (map[string]any, error) {
	a, ok := args.([]any)
	if !ok || len(a) == 0 {
		return nil, fmt.Errorf("exec expects a non-empty argv array")
	}
	argv := make([]string, len(a))
	for i, v := range a {
		str, ok := v.(string)
		if !ok || strings.ContainsRune(str, 0) {
			return nil, fmt.Errorf("invalid process argument (use stdin for secrets)")
		}
		argv[i] = str
	}
	if !commandName.MatchString(argv[0]) && !strings.Contains(argv[0], "/") {
		return nil, fmt.Errorf("invalid executable name")
	}
	if strings.Contains(argv[0], "/") {
		argv[0] = projectPath(root, argv[0])
	}
	d, e := timeout(opts, 30*time.Second)
	if e != nil {
		return nil, e
	}
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = root
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		e := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if e == syscall.ESRCH {
			return os.ErrProcessDone
		}
		return e
	}
	cmd.WaitDelay = 2 * time.Second
	if v, found := opts["stdin"]; found {
		switch x := v.(type) {
		case string:
			cmd.Stdin = strings.NewReader(x)
		case secret:
			cmd.Stdin = strings.NewReader(string(x))
		default:
			return nil, fmt.Errorf("stdin must be bytes or secret")
		}
	}
	if v, found := opts["env"]; found {
		env, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("env must be an object")
		}
		for k, v := range env {
			var str string
			switch x := v.(type) {
			case string:
				str = x
			case secret:
				str = string(x)
			default:
				return nil, fmt.Errorf("invalid environment value")
			}
			if !envName.MatchString(k) || strings.ContainsRune(str, 0) {
				return nil, fmt.Errorf("invalid environment variable")
			}
			cmd.Env = append(cmd.Env, k+"="+str)
		}
		cmd.Env = append(os.Environ(), cmd.Env...)
	}
	max := 8 << 20
	if v, found := opts["max_output"]; found {
		n, ok := number(v)
		if !ok || n < 1 || n > 40<<20 || float64(int(n)) != n {
			return nil, fmt.Errorf("invalid max_output")
		}
		max = int(n)
	}
	o, er := &capped{max: max, cancel: cancel}, &capped{max: max, cancel: cancel}
	cmd.Stdout, cmd.Stderr = o, er
	e = cmd.Run()
	if o.overflow || er.overflow {
		return nil, fail(1, "output_limit", "Increase the explicit output limit or limit the command's output.", "%s output exceeded the limit", argv[0])
	}
	if ctx.Err() != nil {
		return nil, fail(1, "timeout", "Check external state before retrying.", "%s interrupted or timed out", argv[0])
	}
	exit := 0
	if e != nil {
		var ee *exec.ExitError
		if errors.As(e, &ee) {
			exit = ee.ExitCode()
		} else if errors.Is(e, exec.ErrNotFound) || os.IsNotExist(e) {
			return nil, missing("command %s not found; check PATH with runnel doctor", argv[0])
		} else {
			return nil, fmt.Errorf("cannot run %s: %s", argv[0], e)
		}
	}
	return map[string]any{"stdout": o.b.String(), "stderr": er.b.String(), "exit_code": exit}, nil
}
func origin(u *url.URL) string {
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return u.Scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}
func httpRequest(ctx context.Context, root string, m map[string]any) (map[string]any, error) {
	method, _ := m["method"].(string)
	if method == "" {
		method = "GET"
	}
	switch method {
	case "GET", "POST", "PUT", "PATCH", "DELETE":
	default:
		return nil, fmt.Errorf("unsupported HTTP method")
	}
	urlText, ok := m["url"].(string)
	if !ok {
		return nil, fmt.Errorf("HTTP URL required")
	}
	u, e := url.Parse(urlText)
	if e != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("invalid HTTP(S) URL (userinfo is unsupported)")
	}
	d, e := timeout(m, 30*time.Second)
	if e != nil {
		return nil, e
	}
	body, _ := m["body"].(string)
	req, e := http.NewRequestWithContext(ctx, method, u.String(), strings.NewReader(body))
	if e != nil {
		return nil, fmt.Errorf("invalid HTTP request")
	}
	if v, found := m["headers"]; found {
		h, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("HTTP headers must be an object")
		}
		for k, v := range h {
			switch x := v.(type) {
			case string:
				req.Header.Add(k, x)
			case secret:
				req.Header.Add(k, string(x))
			case []any:
				for _, a := range x {
					str, ok := a.(string)
					if !ok {
						return nil, fmt.Errorf("invalid HTTP header value")
					}
					req.Header.Add(k, str)
				}
			default:
				return nil, fmt.Errorf("invalid HTTP header value")
			}
		}
	}
	if v, found := m["bearer_token"]; found {
		token, ok := v.(secret)
		if !ok {
			return nil, fmt.Errorf("bearer_token must be a secret")
		}
		req.Header.Set("Authorization", "Bearer "+string(token))
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	defer tr.CloseIdleConnections()
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	if path, ok := m["ca_bundle"].(string); ok {
		pem, e := readFile(projectPath(root, path), maxDocument)
		if e != nil {
			return nil, fmt.Errorf("cannot read custom CA bundle")
		}
		pool, e := x509.SystemCertPool()
		if e != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("invalid custom CA bundle")
		}
		tr.TLSClientConfig.RootCAs = pool
	}
	client := http.Client{Transport: tr, Timeout: d, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 5 || req.URL.User != nil {
			return fmt.Errorf("unsafe or excessive HTTP redirects")
		}
		if origin(req.URL) != origin(via[0].URL) { // Don't forward custom authorization, cookies, or bodies to another origin.
			req.Header = make(http.Header)
			if req.Body != nil && req.Body != http.NoBody {
				return fmt.Errorf("cross-origin redirect would forward a request body")
			}
		}
		return nil
	}}
	res, e := client.Do(req)
	if e != nil {
		if errors.Is(e, context.DeadlineExceeded) {
			return nil, fail(1, "timeout", "Check the service and timeout.", "HTTP request timed out")
		}
		return nil, fmt.Errorf("HTTP request failed (connection, TLS, request headers or redirect)")
	}
	defer res.Body.Close()
	b, e := readLimit(res.Body, 8<<20)
	if e != nil {
		return nil, fmt.Errorf("HTTP response unreadable or larger than 8 MiB")
	}
	h := map[string]any{}
	for k, a := range res.Header {
		arr := make([]any, 0, len(a))
		for _, v := range a {
			arr = append(arr, v)
		}
		h[k] = arr
	}
	return map[string]any{"status": res.StatusCode, "headers": h, "body": string(b)}, nil
}
func (s *session) prompt(label string) (string, error) {
	f, ok := s.in.(*os.File)
	if !ok || !s.interactive || !term.IsTerminal(int(f.Fd())) {
		return "", missing("no interactive terminal; configure an explicit secret source for CI")
	}
	fmt.Fprint(s.log, s.redact(label), ": ")
	b, e := term.ReadPassword(int(f.Fd()))
	fmt.Fprintln(s.log)
	return string(b), e
}
func (b *luaBridge) fs() *lua.LTable {
	s := b.s
	return b.funcs(map[string]lua.LGFunction{
		"read": func(L *lua.LState) int {
			p := projectPath(s.p.root, L.CheckString(1))
			limit := L.OptInt(2, maxDocument)
			if limit < 1 || limit > 32<<20 {
				return b.result(nil, fmt.Errorf("invalid file size limit"))
			}
			v, e := readFile(p, int64(limit))
			return b.result(string(v), e)
		},
		"write": func(L *lua.LState) int {
			p := projectPath(s.p.root, L.CheckString(1))
			str := L.CheckString(2)
			return b.result(true, atomicPath(p, []byte(str), 0600))
		},
		"exists": func(L *lua.LState) int {
			st, e := os.Stat(projectPath(s.p.root, L.CheckString(1)))
			if os.IsNotExist(e) {
				return b.result(false, nil)
			}
			if e != nil {
				return b.result(nil, e)
			}
			return b.result(st.Mode().IsRegular(), nil)
		},
		"with_temp": func(L *lua.LState) int {
			fn := L.CheckFunction(1)
			dir, e := os.MkdirTemp("", "runnel-")
			if e != nil {
				return b.result(nil, e)
			}
			defer os.RemoveAll(dir)
			if e = L.CallByParam(lua.P{Fn: fn, NRet: 1, Protect: true}, lua.LString(dir)); e != nil {
				if ae, ok := e.(*lua.ApiError); ok {
					L.Error(ae.Object, 1)
				}
				return b.result(nil, e)
			}
			return 1
		},
	})
}
func (b *luaBridge) data(ctx context.Context) *lua.LTable {
	s := b.s
	return b.funcs(map[string]lua.LGFunction{
		"get": func(L *lua.LState) int { return b.result(s.dataGet(ctx, L.CheckString(1))) },
		"put": func(L *lua.LState) int { return b.result(true, s.dataPut(ctx, L.CheckString(1), b.value(2))) },
		"delete": func(L *lua.LState) int {
			k, e := dataKey(L.CheckString(1))
			if e != nil {
				return b.result(nil, e)
			}
			return b.result(s.delete(ctx, k))
		},
		"list": func(L *lua.LState) int {
			prefix := L.OptString(1, "")
			if !keyOK(prefix, true) {
				return b.result(nil, fmt.Errorf("invalid data prefix"))
			}
			p, e := s.list(ctx, "data/"+prefix, L.OptString(2, ""), L.OptInt(3, 100))
			for i, k := range p.Keys {
				p.Keys[i] = strings.TrimPrefix(k, "data/")
			}
			return b.result(p, e)
		},
		"get_file": func(L *lua.LState) int {
			k, e := dataKey(L.CheckString(1))
			if e != nil {
				return b.result(nil, e)
			}
			v, e := s.bytesGet(ctx, k)
			if e != nil {
				return b.result(nil, e)
			}
			return b.result(true, atomicPath(projectPath(s.p.root, L.CheckString(2)), v, 0600))
		},
		"put_file": func(L *lua.LState) int {
			k, e := dataKey(L.CheckString(1))
			if e != nil {
				return b.result(nil, e)
			}
			v, e := readFile(projectPath(s.p.root, L.CheckString(2)), int64(s.p.config.MaxObject))
			if e != nil {
				return b.result(nil, e)
			}
			return b.result(true, s.bytesPut(ctx, k, v))
		},
	})
}

// Keep imports checked by the compiler as host interfaces evolve.
var _ io.Writer = (*capped)(nil)
