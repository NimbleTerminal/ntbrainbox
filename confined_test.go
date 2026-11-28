// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package ntbrainbox

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"nimbleterminal.dev/ntconfine"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/worker"
)

const (
	boxWorkerMarker = "ntbrainbox-test-box-worker"
	boxChildMarker  = "ntbrainbox-test-box-child"
	wait            = 10 * time.Second
)

// The test binary doubles as the confined worker (and, on Linux, as the
// ntconfine stage that locks the process down before the worker starts).
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == ntconfine.StageArg {
		fmt.Println(ntconfine.RunStage(os.Args[1:])) // never returns on success
		os.Exit(9)
	}
	if len(os.Args) >= 2 && os.Args[1] == boxChildMarker {
		time.Sleep(2 * time.Second) // a process the worker started, for it to stop
		os.Exit(0)
	}
	if len(os.Args) >= 2 && os.Args[1] == boxWorkerMarker {
		if err := worker.ServeInherited(context.Background(), &probeDriver{args: os.Args[2:]}); err != nil {
			fmt.Fprintln(os.Stderr, "probe worker:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// probeDriver is the worker under test. It is not an agent: on a prompt it
// tries the things a boxed worker should and should not be able to do, and
// returns what happened as the turn's text.
//
// args: the proxy socket (or ""), a file outside the box, a loopback TCP
// address, and a directory outside the box.
type probeDriver struct {
	args []string
	init *wire.Init
	host worker.Host
}

func (d *probeDriver) Start(_ context.Context, init *wire.Init, host worker.Host) (*wire.Ready, error) {
	d.init, d.host = init, host
	return &wire.Ready{Harness: "probe"}, nil
}

func (d *probeDriver) Close() error { return nil }

func (d *probeDriver) Prompt(ctx context.Context, p *wire.Prompt) *wire.TurnComplete {
	got := map[string]string{}
	set := func(name string, err error, ok string) {
		if err != nil {
			got[name] = "ERR " + err.Error()
		} else {
			got[name] = ok
		}
	}
	proxySock, outsideFile, tcpAddr, outsideDir := d.args[0], d.args[1], d.args[2], d.args[3]

	got["topology"] = string(d.init.Topology)
	got["home"], got["tmp"], got["workspace"] = d.init.Home, d.init.Tmp, d.init.Workspace
	got["env"] = fmt.Sprint(len(os.Environ()))
	got["cwd"], _ = os.Getwd()

	set("home_write", os.WriteFile(filepath.Join(d.init.Home, "note.txt"), []byte("x"), 0o600), "ok")
	// What ordinary tools do: change a file's mode and times, and stop a
	// process they started.
	set("home_chmod", os.Chmod(filepath.Join(d.init.Home, "note.txt"), 0o700), "ok")
	then := time.Unix(1_000_000_000, 0)
	set("home_touch", os.Chtimes(filepath.Join(d.init.Home, "note.txt"), then, then), "ok")
	set("outside_chmod", os.Chmod(outsideFile, 0o644), "ok")
	if exe, err := os.Executable(); err == nil {
		child := exec.Command(exe, boxChildMarker)
		if err := child.Start(); err != nil {
			got["stop_child"] = "ERR start: " + err.Error()
		} else {
			set("stop_child", child.Process.Signal(syscall.SIGTERM), "ok")
			_ = child.Wait()
		}
	}
	if d.init.Workspace != "" {
		b, err := os.ReadFile(filepath.Join(d.init.Workspace, "input.txt"))
		set("workspace_read", err, string(b))
		set("workspace_write", os.WriteFile(filepath.Join(d.init.Workspace, "output.txt"), []byte("from the box"), 0o600), "ok")
	}
	b, err := os.ReadFile(outsideFile)
	set("outside_read", err, string(b))
	set("outside_write", os.WriteFile(filepath.Join(outsideDir, "escaped.txt"), []byte("x"), 0o600), "ok")
	_, err = os.ReadDir(outsideDir)
	set("outside_list", err, "ok")

	c, err := net.DialTimeout("tcp", tcpAddr, 2*time.Second)
	if err == nil {
		_ = c.Close()
	}
	set("tcp", err, "ok")

	get := func(url string, header ...string) (string, error) {
		if proxySock == "" {
			return "", errors.New("no proxy socket")
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		resp, err := worker.ProxyClient(proxySock).Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return fmt.Sprintf("%d %s", resp.StatusCode, strings.TrimSpace(string(body))), nil
	}
	body, err := get("http://models/v1/hello?name=box", "Authorization", "Bearer smuggled-by-worker")
	set("proxy_models", err, body)
	body, err = get("http://elsewhere.example/steal")
	set("proxy_elsewhere", err, body)

	// The frame protocol works both ways from inside the box: a host tool
	// that needs approval, then its result.
	dec, err := d.host.Approve(ctx, &wire.ApprovalRequest{Turn: p.Turn, Tool: "host.secret", Host: true})
	if err != nil {
		got["host_tool"] = "ERR " + err.Error()
	} else if dec.Decision == wire.DecisionDeny {
		got["host_tool"] = "denied"
	} else {
		res, err := d.host.CallTool(ctx, p.Turn, "host.secret", nil)
		set("host_tool", err, string(res))
	}

	out, _ := json.Marshal(got)
	return &wire.TurnComplete{Text: string(out)}
}

type boxFixture struct {
	t          *testing.T
	exe        string
	workspace  string
	outsideDir string
	secretFile string
	tcpAddr    string

	mu       sync.Mutex
	upstream []http.Header // headers of each request the upstream received
	proxy    *Proxy
}

func newBoxFixture(t *testing.T) *boxFixture {
	t.Helper()
	if !ntconfine.Available() {
		if os.Getenv("NT_REQUIRE_SANDBOX") == "1" {
			t.Fatal("OS enforcement unavailable here (NT_REQUIRE_SANDBOX=1)")
		}
		t.Skip("OS sandbox enforcement is unavailable here")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	real := func(dir string) string {
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			return r
		}
		return dir
	}
	f := &boxFixture{t: t, exe: exe, workspace: real(t.TempDir()), outsideDir: real(t.TempDir())}
	f.secretFile = filepath.Join(f.outsideDir, "host-secret.txt")
	must(t, os.WriteFile(f.secretFile, []byte("HOST-ONLY"), 0o600))
	must(t, os.WriteFile(filepath.Join(f.workspace, "input.txt"), []byte("workspace data"), 0o600))

	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	t.Cleanup(func() { _ = tcp.Close() })
	go func() {
		for {
			c, err := tcp.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	f.tcpAddr = tcp.Addr().String()

	// The service the worker is allowed to reach, and the credential only
	// the host knows.
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.upstream = append(f.upstream, r.Header.Clone())
		f.mu.Unlock()
		fmt.Fprintf(w, "hello %s via %s", r.URL.Query().Get("name"), r.URL.Path)
	}))
	t.Cleanup(up.Close)
	f.proxy, err = ServeProxy(map[string]Upstream{"models": {URL: up.URL + "/api", Headers: map[string]string{"X-Api-Key": "HOST-KEY"}}})
	must(t, err)
	t.Cleanup(func() { _ = f.proxy.Close() })
	return f
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// probe starts a session in a box described by opts, runs the probe, and
// returns what the worker reported.
func (f *boxFixture) probe(opts BoxOptions, decision wire.Decision) (map[string]string, *brainbox.Session) {
	f.t.Helper()
	opts.WorkerPath = f.exe
	opts.StagePath = f.exe // Linux: the test binary is also the stage
	opts.WorkerArgs = []string{boxWorkerMarker, opts.ProxySocket, f.secretFile, f.tcpAddr, f.outsideDir}

	tools := brainbox.NewHostTools()
	must(f.t, tools.Register(wire.ToolSpec{Name: "host.secret", Description: "A value only the host has."},
		func(context.Context, json.RawMessage) (any, error) { return "from the host", nil }))

	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	s, err := brainbox.Start(ctx, brainbox.Config{Launcher: Confined(opts), Tools: tools,
		Approve: func(context.Context, *wire.ApprovalRequest) wire.ApprovalDecision {
			return wire.ApprovalDecision{Decision: decision}
		}})
	if err != nil {
		f.t.Fatalf("Start: %v", err)
	}
	f.t.Cleanup(func() { _ = s.Close() })
	if _, err := s.Prompt(context.Background(), brainbox.Prompt{Text: "probe"}); err != nil {
		f.t.Fatal(err)
	}
	timeout := time.After(wait)
	for {
		select {
		case fr, ok := <-s.Events():
			if !ok {
				f.t.Fatal("events closed before the probe finished")
			}
			switch fr := fr.(type) {
			case *brainbox.Exit:
				f.t.Fatalf("worker exited: %+v", fr)
			case *wire.TurnComplete:
				if fr.Status != wire.StatusSuccess {
					f.t.Fatalf("probe turn = %+v", fr)
				}
				got := map[string]string{}
				must(f.t, json.Unmarshal([]byte(fr.Text), &got))
				return got, s
			}
		case <-timeout:
			f.t.Fatal("timed out waiting for the probe")
		}
	}
}

func refused(v string) bool { return strings.HasPrefix(v, "ERR ") }

// The full box: a workspace, a private home, one way out through the host's
// proxy, and nothing else.
func TestConfinedWorkerIsBoxed(t *testing.T) {
	if sup := ntconfine.Probe(); sup.Available && !sup.ProxySocket {
		t.Skipf("this system cannot pin a proxy socket (%s)", sup.Detail)
	}
	f := newBoxFixture(t)
	got, s := f.probe(BoxOptions{Workspace: f.workspace, ProxySocket: f.proxy.Path()}, wire.DecisionAllowOnce)

	if got["topology"] != string(wire.TopologyFullBox) {
		t.Errorf("topology = %q", got["topology"])
	}
	// What the box allows.
	if got["workspace"] != f.workspace || got["workspace_read"] != "workspace data" || got["workspace_write"] != "ok" {
		t.Errorf("workspace: dir %q, read %q, write %q", got["workspace"], got["workspace_read"], got["workspace_write"])
	}
	if b, err := os.ReadFile(filepath.Join(f.workspace, "output.txt")); err != nil || string(b) != "from the box" {
		t.Errorf("the worker's workspace write is not on disk: %q, %v", b, err)
	}
	if got["home"] == "" || got["home"] != got["tmp"] || got["home_write"] != "ok" {
		t.Errorf("scratch home: %q, tmp %q, write %q", got["home"], got["tmp"], got["home_write"])
	}
	if got["home"] == f.workspace || strings.HasPrefix(got["home"], os.Getenv("HOME")+"/") && os.Getenv("HOME") != "" {
		t.Errorf("the worker's home %q is not a private scratch directory", got["home"])
	}
	if got["cwd"] != got["home"] {
		t.Errorf("the worker started in %q, want its scratch directory %q", got["cwd"], got["home"])
	}
	if got["env"] != "0" {
		t.Errorf("the worker inherited %s environment variables", got["env"])
	}
	if got["proxy_models"] != "200 hello box via /api/v1/hello" {
		t.Errorf("request through the proxy = %q", got["proxy_models"])
	}
	if got["host_tool"] != `"from the host"` {
		t.Errorf("host tool from inside the box = %q", got["host_tool"])
	}

	// What it does not.
	for _, name := range []string{"outside_read", "outside_write", "outside_list", "tcp"} {
		if !refused(got[name]) {
			t.Errorf("%s was not refused: %q", name, got[name])
		}
	}
	if _, err := os.Stat(filepath.Join(f.outsideDir, "escaped.txt")); err == nil {
		t.Error("the worker wrote a file outside its box")
	}
	if !strings.HasPrefix(got["proxy_elsewhere"], "403") {
		t.Errorf("a request for a host that is not an upstream = %q, want 403", got["proxy_elsewhere"])
	}

	// The credential was added by the host and what the worker tried to
	// supply was dropped.
	f.mu.Lock()
	seen := f.upstream
	f.mu.Unlock()
	if len(seen) != 1 || seen[0].Get("X-Api-Key") != "HOST-KEY" || seen[0].Get("Authorization") != "" {
		t.Errorf("upstream saw %d requests; headers %v", len(seen), seen)
	}
	if strings.Contains(fmt.Sprint(got), "HOST-KEY") || strings.Contains(fmt.Sprint(got), "HOST-ONLY") {
		t.Errorf("a host secret reached the worker: %v", got)
	}
	if st := f.proxy.Stats(); st.Forwarded != 1 || st.Refused != 1 {
		t.Errorf("proxy stats = %+v", st)
	}

	// Closing the session leaves no scratch directory behind.
	home := got["home"]
	_ = s.Close()
	if _, err := os.Stat(home); err == nil {
		t.Errorf("scratch directory %s still exists after Close", home)
	}
}

// An agent runs tools, and tools change file modes and stop the processes
// they start. A box lets its worker do both by default wherever the machine
// can keep them inside the box, says so through BoxCapabilities, and can be
// told to require them or to leave them off.
func TestBoxLetsToolsWorkWhereItCan(t *testing.T) {
	exe, _ := os.Executable()
	caps := BoxCapabilities(BoxOptions{StagePath: exe})
	t.Logf("capabilities here: %+v", caps)
	f := newBoxFixture(t)
	linux := runtime.GOOS == "linux"

	got, _ := f.probe(BoxOptions{Workspace: f.workspace}, wire.DecisionAllowOnce)
	if !refused(got["outside_chmod"]) {
		t.Errorf("the worker changed the mode of a file outside its box: %q", got["outside_chmod"])
	}
	if st, err := os.Stat(f.secretFile); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("the file outside the box: %v, %v", st, err)
	}
	if linux {
		if want := caps.Metadata; (got["home_chmod"] == "ok") != want || (got["home_touch"] == "ok") != want {
			t.Errorf("chmod %q, touch %q in the box; BoxCapabilities says Metadata=%v", got["home_chmod"], got["home_touch"], want)
		}
		if want := caps.Signals; (got["stop_child"] == "ok") != want {
			t.Errorf("stopping a child = %q; BoxCapabilities says Signals=%v", got["stop_child"], want)
		}
	}

	// Left off, the box is as it was before these existed.
	got, _ = f.probe(BoxOptions{Workspace: f.workspace, Signals: FeatureOff, Metadata: FeatureOff}, wire.DecisionAllowOnce)
	if linux && (!refused(got["home_chmod"]) || !refused(got["stop_child"])) {
		t.Errorf("with both off: chmod %q, stopping a child %q", got["home_chmod"], got["stop_child"])
	}

	// Required where the machine cannot do it, the box does not start.
	if linux && !caps.Metadata {
		opts := BoxOptions{WorkerPath: exe, StagePath: exe, Metadata: FeatureOn}
		if w, err := Confined(opts).Launch(context.Background()); !errors.Is(err, ErrUnavailable) {
			if w != nil {
				w.Kill()
			}
			t.Errorf("Metadata required but unavailable: Launch = %v, want ErrUnavailable", err)
		}
		if caps.MetadataReason == "" {
			t.Error("BoxCapabilities gives no reason for Metadata being unavailable")
		}
	}
}

// The default box has no network at all, and a denied host tool stays denied.
func TestOfflineBox(t *testing.T) {
	f := newBoxFixture(t)
	got, _ := f.probe(BoxOptions{Workspace: f.workspace, ReadOnlyWorkspace: true}, wire.DecisionDeny)
	if got["topology"] != string(wire.TopologySplitBox) {
		t.Errorf("topology = %q", got["topology"])
	}
	for _, name := range []string{"proxy_models", "proxy_elsewhere", "tcp", "outside_read", "outside_write", "workspace_write"} {
		if !refused(got[name]) {
			t.Errorf("%s was not refused in an offline, read-only box: %q", name, got[name])
		}
	}
	if got["workspace_read"] != "workspace data" || got["home_write"] != "ok" {
		t.Errorf("read-only workspace read %q, home write %q", got["workspace_read"], got["home_write"])
	}
	if _, err := os.Stat(filepath.Join(f.workspace, "output.txt")); err == nil {
		t.Error("the worker wrote to a read-only workspace")
	}
	if got["host_tool"] != "denied" {
		t.Errorf("host tool after a denial = %q", got["host_tool"])
	}
	if st := f.proxy.Stats(); st.Forwarded != 0 || st.Refused != 0 {
		t.Errorf("an offline worker reached the proxy: %+v", st)
	}
}

func TestBoxOptionsAreChecked(t *testing.T) {
	scratch := t.TempDir()
	if _, err := (BoxOptions{}).policy(scratch); err == nil {
		t.Error("a box with no worker was accepted")
	}
	if _, err := (BoxOptions{WorkerPath: "/usr/bin/true", Workspace: "relative/dir"}).policy(scratch); err == nil {
		t.Error("a relative workspace was accepted")
	}
	// A proxy socket the worker could overwrite is refused.
	if _, err := (BoxOptions{WorkerPath: "/usr/bin/true", Workspace: "/work", ProxySocket: "/work/proxy.sock"}).policy(scratch); err == nil {
		t.Error("a proxy socket inside the workspace was accepted")
	}
	pol, err := (BoxOptions{WorkerPath: "/usr/bin/true", Workspace: "/work", ProxySocket: "/run/p.sock", ExecPaths: []string{"/bin/sh"}}).policy(scratch)
	must(t, err)
	if pol.AllowUnsandboxed {
		t.Error("the confined launcher's policy allows running unsandboxed")
	}
	extra, err := (BoxOptions{WorkerPath: "/usr/bin/true", WritePaths: []string{"/tmp/engine.lock"}}).policy(scratch)
	must(t, err)
	if len(extra.WritePaths) != 2 || !contains(extra.WritePaths, "/tmp/engine.lock") || !contains(extra.WritePaths, scratch) {
		t.Errorf("extra write paths = %v", extra.WritePaths)
	}
	if !contains(pol.WritePaths, scratch) || !contains(pol.WritePaths, "/work") || len(pol.WritePaths) != 2 {
		t.Errorf("write paths = %v", pol.WritePaths)
	}
	if !contains(pol.ExecPaths, "/bin/sh") || !contains(pol.ExecPaths, "/usr/bin/true") || pol.ProxySocket != "/run/p.sock" {
		t.Errorf("exec paths = %v, proxy socket %q", pol.ExecPaths, pol.ProxySocket)
	}
	if pol.GPU {
		t.Error("a box that did not ask for the GPU got it")
	}
	gpu, err := (BoxOptions{WorkerPath: "/usr/bin/true", GPU: true}).policy(scratch)
	must(t, err)
	if !gpu.GPU || gpu.ProxySocket != "" {
		t.Errorf("GPU box policy: gpu %v, proxy socket %q", gpu.GPU, gpu.ProxySocket)
	}
	ro, err := (BoxOptions{WorkerPath: "/usr/bin/true", Workspace: "/work", ReadOnlyWorkspace: true}).policy(scratch)
	must(t, err)
	if contains(ro.WritePaths, "/work") || !contains(ro.ReadPaths, "/work") {
		t.Errorf("read-only workspace: read %v, write %v", ro.ReadPaths, ro.WritePaths)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func TestConfinedNeverRunsUnconfined(t *testing.T) {
	// A worker that does not exist cannot be launched, and the failure is
	// an error, not a fallback.
	l := Confined(BoxOptions{WorkerPath: filepath.Join(t.TempDir(), "no-such-worker")})
	if w, err := l.Launch(context.Background()); err == nil {
		w.Kill()
		t.Fatal("Launch of a missing worker succeeded")
	}
	if _, err := brainbox.Start(context.Background(), brainbox.Config{Launcher: Confined(BoxOptions{})}); err == nil {
		t.Fatal("Start with an empty box succeeded")
	}
}

func proxyClient(p *Proxy) *http.Client { return worker.ProxyClient(p.Path()) }

func TestProxyForwardsOnlyToItsUpstreams(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, fmt.Sprintf("%s %s host=%s key=%s auth=%q cookie=%q body=%s",
			r.Method, r.URL.RequestURI(), r.Host, r.Header.Get("X-Api-Key"), r.Header.Get("Authorization"), r.Header.Get("Cookie"), body))
		mu.Unlock()
		w.Header().Set("X-From", "upstream")
		fmt.Fprint(w, "ok")
	}))
	defer up.Close()
	upHost := strings.TrimPrefix(up.URL, "http://")

	p, err := ServeProxy(map[string]Upstream{
		"models": {URL: up.URL + "/v1", Headers: map[string]string{"X-Api-Key": "HOST-KEY"}},
		"plain":  {URL: up.URL},
	})
	must(t, err)
	defer p.Close()

	info, err := os.Stat(p.Path())
	must(t, err)
	if info.Mode().Perm() != 0o600 || len(p.Path()) > 103 {
		t.Errorf("socket %s has mode %v and a %d-byte path", p.Path(), info.Mode().Perm(), len(p.Path()))
	}

	do := func(method, url, body string, headers ...string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, url, strings.NewReader(body))
		must(t, err)
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		resp, err := proxyClient(p).Do(req)
		must(t, err)
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	if code, body := do("POST", "http://models/chat?stream=1", `{"q":1}`,
		"Authorization", "Bearer worker", "Cookie", "a=b", "X-Api-Key", "worker-key"); code != 200 || body != "ok" {
		t.Errorf("allowed request = %d %q", code, body)
	}
	if code, _ := do("GET", "http://plain:8080/x", ""); code != 200 {
		t.Errorf("an upstream named with a port = %d", code)
	}
	for _, url := range []string{"http://elsewhere/x", "http://" + upHost + "/v1/chat", "http://MODELS.evil/x", "http://169.254.169.254/latest"} {
		if code, _ := do("GET", url, ""); code != http.StatusForbidden {
			t.Errorf("GET %s = %d, want 403", url, code)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{
		// The worker's own credentials are gone and the host's is in place.
		`POST /v1/chat?stream=1 host=` + upHost + ` key=HOST-KEY auth="" cookie="" body={"q":1}`,
		`GET /x host=` + upHost + ` key= auth="" cookie="" body=`,
	}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Errorf("upstream saw:\n%s\nwant:\n%s", strings.Join(seen, "\n"), strings.Join(want, "\n"))
	}
	if st := p.Stats(); st.Forwarded != 2 || st.Refused != 4 {
		t.Errorf("stats = %+v", st)
	}
}

// A model's streamed response must reach the worker as it is produced, not
// when it ends.
func TestProxyStreams(t *testing.T) {
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "first\n")
		w.(http.Flusher).Flush()
		<-release
		fmt.Fprint(w, "second\n")
	}))
	defer up.Close()
	p, err := ServeProxy(map[string]Upstream{"models": {URL: up.URL}})
	must(t, err)
	defer p.Close()

	resp, err := proxyClient(p).Get("http://models/stream")
	must(t, err)
	defer resp.Body.Close()
	lines := bufio.NewReader(resp.Body)
	got := make(chan string, 1)
	go func() { l, _ := lines.ReadString('\n'); got <- l }()
	select {
	case l := <-got:
		if l != "first\n" {
			t.Errorf("first chunk = %q", l)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the first chunk did not arrive while the upstream was still responding")
	}
	close(release)
	if l, _ := lines.ReadString('\n'); l != "second\n" {
		t.Errorf("second chunk = %q", l)
	}
}

func TestProxyConfigurationAndCleanup(t *testing.T) {
	for name, ups := range map[string]map[string]Upstream{
		"not a URL":      {"models": {URL: "::::"}},
		"no scheme":      {"models": {URL: "api.example.com/v1"}},
		"file scheme":    {"models": {URL: "file:///etc/passwd"}},
		"name with port": {"models:80": {URL: "https://api.example.com"}},
		"upper case":     {"Models": {URL: "https://api.example.com"}},
		"empty name":     {"": {URL: "https://api.example.com"}},
	} {
		if p, err := ServeProxy(ups); err == nil {
			_ = p.Close()
			t.Errorf("%s: ServeProxy accepted it", name)
		}
	}
	p, err := ServeProxy(nil)
	must(t, err)
	// A proxy with no upstreams refuses everything.
	resp, err := proxyClient(p).Get("http://anything/x")
	must(t, err)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("proxy with no upstreams = %d", resp.StatusCode)
	}
	dir := filepath.Dir(p.Path())
	must(t, p.Close())
	must(t, p.Close()) // twice is harmless
	if _, err := os.Stat(dir); err == nil {
		t.Errorf("%s still exists after Close", dir)
	}
	if _, err := proxyClient(p).Get("http://anything/x"); err == nil {
		t.Error("the proxy still answers after Close")
	}
}

func TestProxyStripsCredentialParamsHeadersAndEnforcesAllowedPaths(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, fmt.Sprintf("%s goog=%q proj=%q beta=%q",
			r.URL.RequestURI(),
			r.Header.Get("X-Goog-Api-Key"),
			r.Header.Get("X-Goog-User-Project"),
			r.Header.Get("Anthropic-Beta")))
		mu.Unlock()
		fmt.Fprint(w, "ok")
	}))
	defer up.Close()

	if bad, err := ServeProxy(map[string]Upstream{"models": {URL: up.URL, AllowedPaths: []string{"chat"}}}); err == nil {
		_ = bad.Close()
		t.Fatal("relative AllowedPaths entry was accepted")
	}

	p, err := ServeProxy(map[string]Upstream{
		"gemini": {
			URL:          up.URL + "/v1beta",
			Headers:      map[string]string{"X-Goog-Api-Key": "HOST-GOOG-KEY"},
			AllowedPaths: []string{"/models/", "/openai/chat/completions"},
		},
	})
	must(t, err)
	defer p.Close()

	do := func(url string, headers ...string) int {
		req, err := http.NewRequest("POST", url, strings.NewReader("{}"))
		must(t, err)
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		resp, err := proxyClient(p).Do(req)
		must(t, err)
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	if code := do("http://gemini/models/gemini-4-neon:streamGenerateContent?alt=sse&key=WORKER-KEY&api_key=BAD&beta=true",
		"X-Goog-Api-Key", "WORKER-KEY",
		"X-Goog-User-Project", "evil-proj",
		"Anthropic-Beta", "computer-use"); code != http.StatusOK {
		t.Fatalf("allowed path = %d, want 200", code)
	}
	if code := do("http://gemini/openai/chat/completions?stream=1"); code != http.StatusOK {
		t.Fatalf("exact allowed path = %d, want 200", code)
	}
	for _, blocked := range []string{
		"http://gemini/files",
		"http://gemini/batches",
		"http://gemini/models/../files",
		"http://gemini/openai/files",
	} {
		if code := do(blocked); code != http.StatusForbidden {
			t.Errorf("POST %s = %d, want 403", blocked, code)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{
		`/v1beta/models/gemini-4-neon:streamGenerateContent?alt=sse goog="HOST-GOOG-KEY" proj="" beta=""`,
		`/v1beta/openai/chat/completions?stream=1 goog="HOST-GOOG-KEY" proj="" beta=""`,
	}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Errorf("upstream saw:\n%s\nwant:\n%s", strings.Join(seen, "\n"), strings.Join(want, "\n"))
	}
	if st := p.Stats(); st.Forwarded != 2 || st.Refused != 4 {
		t.Errorf("stats = %+v", st)
	}
}
