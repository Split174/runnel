package runnel

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func integration(t *testing.T, name string, tools ...string) {
	t.Helper()
	if os.Getenv("RUNNEL_INTEGRATION") != name {
		t.Skipf("enable with RUNNEL_INTEGRATION=%s", name)
	}
	for _, tool := range tools {
		if _, e := exec.LookPath(tool); e != nil {
			t.Fatalf("required integration tool %s: %v", tool, e)
		}
	}
}
func cliTool(t *testing.T, input string, argv ...string) []byte {
	t.Helper()
	c := exec.Command(argv[0], argv[1:]...)
	c.Stdin = strings.NewReader(input)
	out, e := c.CombinedOutput()
	if e != nil {
		t.Fatalf("fixture tool %s: %v (%s)", argv[0], e, out)
	}
	return out
}
func TestIntegrationSOPS(t *testing.T) {
	integration(t, "sops", "sops", "age-keygen")
	r := t.TempDir()
	keyFile := filepath.Join(r, "age.key")
	cliTool(t, "", "age-keygen", "-o", keyFile)
	public := strings.TrimSpace(string(cliTool(t, "", "age-keygen", "-y", keyFile)))
	t.Setenv("SOPS_AGE_KEY_FILE", keyFile)
	plain := filepath.Join(r, "plain.yaml")
	write(t, r, "plain.yaml", "api:\n  token: only-integration-token\n")
	encrypted := cliTool(t, "", "sops", "--encrypt", "--age", public, "--input-type", "yaml", "--output-type", "yaml", plain)
	os.Remove(plain)
	write(t, r, "secrets.enc.yaml", string(encrypted))
	write(t, r, "provider.yaml", "file: secrets.enc.yaml\n")
	cliOK(t, r, "", "vault", "add", "main", "--provider", "@runnel/sops", "--config", "provider.yaml", "--confirm")
	if o := cliOK(t, r, "", "vault", "get", "main", "/api/token", "--reveal"); strings.TrimSpace(o) != "only-integration-token" {
		t.Fatal("test secret mismatch")
	}
	cliBad(t, r, 1, "vault", "get", "main", "/api/missing")
	other := filepath.Join(r, "other.key")
	cliTool(t, "", "age-keygen", "-o", other)
	t.Setenv("SOPS_AGE_KEY_FILE", other)
	_, diag := cliBad(t, r, 1, "vault", "get", "main", "/api/token")
	if strings.Contains(diag, "only-integration-token") {
		t.Fatal("secret leaked")
	}
	write(t, r, "secrets.enc.yaml", "broken: plain\n")
	cliBad(t, r, 1, "vault", "get", "main", "/api/token")
}
func TestIntegrationKeePassXC(t *testing.T) {
	integration(t, "keepassxc", "keepassxc-cli")
	r := t.TempDir()
	db := filepath.Join(r, "fixture.kdbx")
	master := "master-fixture-password"
	fixture := "unique-test-entry-password"
	cliTool(t, master+"\n"+master+"\n", "keepassxc-cli", "db-create", "--set-password", db)
	cliTool(t, master+"\n"+fixture+"\n", "keepassxc-cli", "add", "--username", "fixture-user", "--password-prompt", db, "Item")
	write(t, r, "provider.yaml", "database: fixture.kdbx\npassword_env: RUNNEL_FIXTURE_MASTER\n")
	cliOK(t, r, "", "vault", "add", "main", "--provider", "@runnel/keepassxc", "--config", "provider.yaml", "--confirm")
	t.Setenv("RUNNEL_FIXTURE_MASTER", master)
	if o := cliOK(t, r, "", "vault", "get", "main", "Item#Password", "--reveal"); strings.TrimSpace(o) != fixture {
		t.Fatal("test entry mismatch")
	}
	cliBad(t, r, 1, "vault", "get", "main", "Absent")
	t.Setenv("RUNNEL_FIXTURE_MASTER", "wrong-password")
	_, e := cliBad(t, r, 1, "vault", "get", "main", "Item")
	if strings.Contains(e, master) || strings.Contains(e, fixture) {
		t.Fatal("secret leaked")
	}
}
func TestIntegrationOpenSSH(t *testing.T) {
	integration(t, "ssh", "sshd", "ssh-keygen", "ssh", "sftp", "scp")
	r := t.TempDir()
	who, e := user.Current()
	if e != nil {
		t.Fatal(e)
	}
	key := filepath.Join(r, "client")
	hostKey := filepath.Join(r, "host")
	for _, k := range []string{key, hostKey} {
		cliTool(t, "", "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", k)
	}
	pub, e := os.ReadFile(key + ".pub")
	if e != nil {
		t.Fatal(e)
	}
	write(t, r, "authorized_keys", string(pub))
	hp, e := os.ReadFile(hostKey + ".pub")
	if e != nil {
		t.Fatal(e)
	}
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	config := fmt.Sprintf("Port %d\nListenAddress 127.0.0.1\nHostKey %s\nPidFile %s\nAuthorizedKeysFile %s\nUsePAM no\nStrictModes no\nPasswordAuthentication no\nKbdInteractiveAuthentication no\nPermitRootLogin prohibit-password\nSubsystem sftp internal-sftp\n", port, hostKey, filepath.Join(r, "pid"), filepath.Join(r, "authorized_keys"))
	write(t, r, "sshd_config", config)
	serverLog := filepath.Join(r, "server.log")
	sshdPath, e := exec.LookPath("sshd")
	if e != nil {
		t.Fatal(e)
	}
	sshd := exec.Command(sshdPath, "-D", "-E", serverLog, "-f", filepath.Join(r, "sshd_config"))
	sshd.Stderr = os.Stderr
	if e = sshd.Start(); e != nil {
		t.Fatal(e)
	}
	defer func() { sshd.Process.Kill(); sshd.Wait() }()
	t.Cleanup(func() {
		if t.Failed() {
			b, _ := os.ReadFile(serverLog)
			t.Log(string(b))
		}
	})
	ready := false
	for i := 0; i < 100; i++ {
		if c, e := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second); e == nil {
			c.Close()
			ready = true
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !ready {
		t.Fatal("sshd did not become ready")
	}
	known := "known hosts"
	write(t, r, known, fmt.Sprintf("[127.0.0.1]:%d %s", port, hp))
	cliOK(t, r, "", "extension", "add", "@runnel/ssh@1.0.0")
	s := newTestSession(t, r)
	ctx := context.Background()
	common := map[string]any{"host": "127.0.0.1", "port": port, "user": who.Username, "key_file": key, "known_hosts": known, "timeout": "5s"}
	act := func(action string, m map[string]any) (map[string]any, error) {
		args := map[string]any{}
		for k, v := range common {
			args[k] = v
		}
		for k, v := range m {
			args[k] = v
		}
		out, _, e := s.action(ctx, "@runnel/ssh."+action, args, nil)
		return out, e
	}
	if o, e := act("exec", map[string]any{"command": "printf hello"}); e != nil || o["stdout"] != "hello" {
		t.Fatal(o, e)
	}
	file := filepath.Join(r, "file with ' quotes")
	write(t, r, "local file", "initial")
	if _, e = act("upload", map[string]any{"source": "local file", "remote_path": file}); e != nil {
		t.Fatal(e)
	}
	os.Chmod(file, 0640)
	if o, e := act("read_file", map[string]any{"remote_path": file, "sensitive": false}); e != nil || o["body"] != "initial" {
		t.Fatal(o, e)
	}
	before, e := os.Stat(file)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = act("write_file_atomic", map[string]any{"remote_path": file, "secret_body": secret("updated\x00data")}); e != nil {
		t.Fatal(e)
	}
	after, e := os.Stat(file)
	if e != nil || os.SameFile(before, after) || after.Mode().Perm() != 0640 {
		t.Fatal("replacement did not preserve mode or did not replace the old object", e)
	}
	if b, e := os.ReadFile(file); e != nil || string(b) != "updated\x00data" {
		t.Fatal("replacement data mismatch", e)
	}
	write(t, r, known, "")
	if _, e = act("exec", map[string]any{"command": "true"}); e == nil {
		t.Fatal("unknown host key accepted")
	}
	write(t, r, known, fmt.Sprintf("[127.0.0.1]:%d %s", port, pub))
	if _, e = act("exec", map[string]any{"command": "true"}); e == nil {
		t.Fatal("changed host key accepted")
	}
}
func TestIntegrationMinIO(t *testing.T) {
	integration(t, "minio", "aws")
	r := t.TempDir()
	endpoint := os.Getenv("RUNNEL_TEST_MINIO_ENDPOINT")
	if !strings.HasPrefix(endpoint, "http://127.0.0.1:") {
		t.Fatal("expected explicitly local RUNNEL_TEST_MINIO_ENDPOINT")
	}
	t.Setenv("AWS_ACCESS_KEY_ID", "runneltest")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "runnel-test-fixture-password")
	t.Setenv("AWS_DEFAULT_REGION", "us-east-1")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(r, "awsconfig"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(r, "credentials"))
	t.Setenv("AWS_SESSION_TOKEN", "")
	bucket := "fixture-" + randomHex()
	cliTool(t, "", "aws", "--endpoint-url", endpoint, "s3api", "create-bucket", "--bucket", bucket)
	write(t, r, "provider.yaml", fmt.Sprintf("bucket: %s\nprefix: project/fixture\nendpoint: %s\npath_style: true\nwrite_mode: single-writer\n", bucket, endpoint))
	cliOK(t, r, "", "datastore", "setup", "--provider", "@runnel/datastore-s3", "--config", "provider.yaml", "--switch-without-migration", "--confirm")
	conformance(t, r)
	raw := string(cliTool(t, "", "aws", "--endpoint-url", endpoint, "s3api", "list-objects-v2", "--bucket", bucket))
	if !strings.Contains(raw, "project/fixture/data/a/nested!") {
		t.Fatal("object not stored at selected prefix", raw)
	}
	t.Setenv("AWS_ACCESS_KEY_ID", "bad-credentials")
	s := newTestSession(t, r)
	if _, e := s.bytesGet(context.Background(), "data/a"); e == nil || issue(e).Code == "not_found" {
		t.Fatal("authorization failure confused with missing key", e)
	}
	t.Setenv("AWS_ACCESS_KEY_ID", "runneltest")
	write(t, r, ".runnel/config.yaml", fmt.Sprintf("datastore:\n  provider: '@runnel/datastore-s3'\n  config: {bucket: %s, prefix: fixture, endpoint: 'http://127.0.0.1:1', timeout: 200ms, write_mode: single-writer}\n", bucket))
	s = newTestSession(t, r)
	s.log = io.Discard
	if e := s.bytesPut(context.Background(), "data/key", []byte("v")); e == nil || issue(e).Code != "uncertain_write" {
		t.Fatal("network failure did not warn of uncertain outcome", e)
	}
	if _, e := os.Stat(filepath.Join(r, ".runnel/data")); !os.IsNotExist(e) {
		t.Fatal("fell back to FS")
	}
}
