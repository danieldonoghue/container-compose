//go:build integration

// Integration tests on the real runtime: make integration (it needs `container system start`).
// Each test uses a project named ccprobe-it-<random> and removes all its resources (CLAUDE.md).
package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/danieldonoghue/container-compose/internal/orchestrate"
	"github.com/danieldonoghue/container-compose/internal/runtime"
)

type itProject struct {
	t    *testing.T
	name string
	dir  string
	deps Deps
	rt   *runtime.Apple
}

func newIT(t *testing.T, compose string) *itProject {
	t.Helper()
	if os.Getenv("CONTAINER_COMPOSE_IT") != "1" {
		t.Skip("set CONTAINER_COMPOSE_IT=1 to run tests on the runtime")
	}
	var rnd [4]byte
	rand.Read(rnd[:])
	name := "ccprobe-it-" + hex.EncodeToString(rnd[:])
	dir := filepath.Join(t.TempDir(), name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	rt, err := runtime.NewApple("")
	if err != nil {
		t.Fatal(err)
	}
	p := &itProject{t: t, name: name, dir: dir, rt: rt}
	p.deps = Deps{
		NewRuntime: func(string) (runtime.Runtime, error) { return rt, nil },
		Getenv:     os.Getenv,
		Environ:    os.Environ,
		StateDir:   filepath.Join(t.TempDir(), "state"),
	}
	p.write("compose.yaml", strings.ReplaceAll(compose, "PROJECT", name))
	t.Chdir(dir)
	t.Cleanup(p.cleanup)
	return p
}

func (p *itProject) write(name, content string) {
	p.t.Helper()
	if err := os.WriteFile(filepath.Join(p.dir, name), []byte(content), 0o644); err != nil {
		p.t.Fatal(err)
	}
}

func (p *itProject) run(args ...string) (string, error) {
	p.t.Helper()
	var out bytes.Buffer
	root := newRoot("container-compose", &out, &out, p.deps)
	root.SetArgs(args)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	err := root.ExecuteContext(ctx)
	return out.String(), err
}

func (p *itProject) mustRun(args ...string) string {
	p.t.Helper()
	out, err := p.run(args...)
	if err != nil {
		p.t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return out
}

// cleanup removes everything and fails the test if a resource with the project label stays.
func (p *itProject) cleanup() {
	ctx := context.Background()
	if out, err := p.run("-p", p.name, "down", "-v"); err != nil {
		p.t.Errorf("cleanup down: %v\n%s", err, out)
	}
	cs, _ := p.rt.ListContainers(ctx, true)
	for _, c := range cs {
		if c.Labels[orchestrate.LabelProject] == p.name {
			p.t.Errorf("container %s stays", c.ID)
			p.rt.Delete(ctx, c.ID, true)
		}
	}
	ns, _ := p.rt.ListNetworks(ctx)
	for _, n := range ns {
		if n.Labels[orchestrate.LabelProject] == p.name {
			p.t.Errorf("network %s stays", n.ID)
			p.rt.DeleteNetwork(ctx, n.ID)
		}
	}
	vs, _ := p.rt.ListVolumes(ctx)
	for _, v := range vs {
		if v.Labels[orchestrate.LabelProject] == p.name {
			p.t.Errorf("volume %s stays", v.Name)
			p.rt.DeleteVolume(ctx, v.Name)
		}
	}
}

// PostgreSQL with a health check, a one-shot migration that checks the row count, and data that stays
// after down and up.
func TestITPostgresPersistence(t *testing.T) {
	p := newIT(t, `
name: PROJECT
services:
  db:
    image: postgres:17
    # A runtime volume has lost+found at its root, and initdb refuses that (APPLE_CONTAINER.md §5).
    environment: {POSTGRES_PASSWORD: it-secret, PGDATA: /var/lib/postgresql/data/pgdata}
    volumes: [data:/var/lib/postgresql/data]
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U postgres -h 127.0.0.1"]
      interval: 1s
      start_period: 60s
      start_interval: 1s
  migrate:
    image: postgres:17
    environment: {PGPASSWORD: it-secret, EXPECT: "${EXPECT}"}
    command: ["sh", "-c", "psql -h db -U postgres -tAc 'create table if not exists t(x int); insert into t values (1)' && test $$(psql -h db -U postgres -tAc 'select count(*) from t') = $$EXPECT"]
    depends_on: {db: {condition: service_healthy}}
  app:
    image: alpine:3.20
    command: ["sleep", "infinity"]
    depends_on: {migrate: {condition: service_completed_successfully}}
volumes:
  data: {}
`)
	t.Setenv("EXPECT", "1")
	p.mustRun("up", "-d")
	p.mustRun("down")
	t.Setenv("EXPECT", "2")
	p.mustRun("up", "-d") // the row from the first up is still in the volume
}

// NATS and an application that reaches it by service name.
func TestITNats(t *testing.T) {
	p := newIT(t, `
name: PROJECT
services:
  nats:
    image: nats:2.10-alpine
  check:
    image: alpine:3.20
    command: ["sh", "-c", "for i in $$(seq 30); do nc -z nats 4222 && exit 0; sleep 1; done; exit 1"]
    depends_on: [nats]
  app:
    image: alpine:3.20
    command: ["sleep", "infinity"]
    depends_on: {check: {condition: service_completed_successfully}}
`)
	p.mustRun("up", "-d")
}

// PostgreSQL, Redis and an application with health checks.
func TestITPostgresRedis(t *testing.T) {
	p := newIT(t, `
name: PROJECT
services:
  db:
    image: postgres:17
    environment: {POSTGRES_PASSWORD: it-secret}
    healthcheck: {test: ["CMD-SHELL", "pg_isready -U postgres -h 127.0.0.1"], interval: 1s, start_period: 60s, start_interval: 1s}
  cache:
    image: redis:7.4-alpine
    healthcheck: {test: ["CMD", "redis-cli", "ping"], interval: 1s, start_period: 30s, start_interval: 1s}
  check:
    image: redis:7.4-alpine
    command: ["sh", "-c", "redis-cli -h cache set k v && test $$(redis-cli -h cache get k) = v && nc -z db 5432"]
    depends_on:
      db: {condition: service_healthy}
      cache: {condition: service_healthy}
  app:
    image: alpine:3.20
    command: ["sleep", "infinity"]
    depends_on: {check: {condition: service_completed_successfully}}
`)
	p.mustRun("up", "-d")
	out := p.mustRun("ps", "--format", "json")
	for _, s := range []string{"db", "cache", "app"} {
		if !strings.Contains(out, `"service": "`+s+`"`) {
			t.Errorf("ps does not show %s:\n%s", s, out)
		}
	}
}

// A failed dependency stops up and the rollback removes all that up made.
func TestITDependencyFailure(t *testing.T) {
	p := newIT(t, `
name: PROJECT
services:
  broken:
    image: alpine:3.20
    command: ["sh", "-c", "echo it-failure-marker; exit 7"]
  app:
    image: alpine:3.20
    command: ["sleep", "infinity"]
    depends_on: {broken: {condition: service_completed_successfully}}
`)
	out, err := p.run("up", "-d")
	if err == nil || !strings.Contains(err.Error(), "exited with code 7") || !strings.Contains(err.Error(), "it-failure-marker") {
		t.Fatalf("got %v\n%s", err, out)
	}
	cs, _ := p.rt.ListContainers(context.Background(), true)
	for _, c := range cs {
		if c.Labels[orchestrate.LabelProject] == p.name {
			t.Errorf("the rollback left %s", c.ID)
		}
	}
}

// A port is published on 127.0.0.1, and the test process can connect to it.
func TestITPorts(t *testing.T) {
	p := newIT(t, `
name: PROJECT
services:
  web:
    image: alpine:3.20
    command: ["sh", "-c", "while true; do printf 'HTTP/1.0 200 OK\\r\\n\\r\\nit-web\\n' | nc -l -p 80; done"]
    ports: ["18099:80"]
`)
	p.mustRun("up", "-d")
	var body string
	for range 20 {
		resp, err := http.Get("http://127.0.0.1:18099/")
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			body = string(b)
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if !strings.Contains(body, "it-web") {
		t.Errorf("got %q", body)
	}
}

// After a dependency gets a new address, up makes the dependent again with a correct hosts file.
func TestITNameResolutionAfterRestart(t *testing.T) {
	p := newIT(t, `
name: PROJECT
services:
  db:
    image: alpine:3.20
    command: ["sh", "-c", "while true; do echo pong | nc -l -p 5000; done"]
  app:
    image: alpine:3.20
    command: ["sleep", "infinity"]
    depends_on: [db]
`)
	p.mustRun("up", "-d")
	ctx := context.Background()
	db := p.name + "-db-1"
	if err := p.rt.Stop(ctx, db, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := p.rt.Start(ctx, db); err != nil {
		t.Fatal(err)
	}
	out := p.mustRun("up", "-d")
	if !strings.Contains(out, "Removed (name resolution changed)") {
		t.Errorf("app was not made again:\n%s", out)
	}
	var got strings.Builder
	code, err := p.rt.Exec(ctx, p.name+"-app-1", []string{"sh", "-c", "nc db 5000 </dev/null"}, &got)
	if err != nil || code != 0 || !strings.Contains(got.String(), "pong") {
		t.Errorf("app cannot reach db: %d %v %q", code, err, got.String())
	}
}

// A new secret value makes the container again. Then up removes the old secret file, because the
// runtime gives the mount sources and no container mounts the old file.
func TestITOldSecretFileRemoved(t *testing.T) {
	t.Setenv("CCPROBE_IT_SECRET", "one")
	p := newIT(t, `
services:
  a: {image: alpine:3.20, command: [sleep, "3600"], secrets: [s]}
secrets:
  s: {environment: CCPROBE_IT_SECRET}
`)
	files := func() []string {
		m, _ := filepath.Glob(filepath.Join(p.deps.StateDir, "projects", "*", "secret-*"))
		return m
	}
	p.mustRun("up", "-d")
	first := files()
	if len(first) != 1 {
		t.Fatalf("secret files after the first up: %v", first)
	}
	t.Setenv("CCPROBE_IT_SECRET", "two")
	p.mustRun("up", "-d")
	got := files()
	if len(got) != 1 || got[0] == first[0] {
		t.Fatalf("secret files after a new value: %v (first %v)", got, first)
	}
	if b, _ := os.ReadFile(got[0]); string(b) != "two" {
		t.Errorf("content %q", b)
	}
	cs, _ := p.rt.ListContainers(context.Background(), true)
	for _, c := range cs {
		if c.ID == p.name+"-a-1" && !strings.Contains(strings.Join(c.Mounts, " "), filepath.Base(got[0])) {
			t.Errorf("the container does not mount the new file: %q", c.Mounts)
		}
	}
}

// discovery: dns. Each service resolves each service on its networks, also with no depends_on. A new
// address of a service or of the DNS container makes no container again.
func TestITDNSDiscovery(t *testing.T) {
	p := newIT(t, `
name: PROJECT
services:
  db:
    image: alpine:3.20
    command: ["sh", "-c", "while true; do echo pong | nc -l -p 5000; done"]
    networks: [back]
  web:
    image: alpine:3.20
    command: ["sleep", "infinity"]
    networks: [front, back]
  proxy:
    image: alpine:3.20
    command: ["sleep", "infinity"]
    networks: [front]
networks:
  front: {}
  back: {}
x-container-compose:
  discovery: dns
`)
	ctx := context.Background()
	p.mustRun("up", "-d")
	sh := func(svc, script string) (string, int) {
		t.Helper()
		var got strings.Builder
		code, err := p.rt.Exec(ctx, p.name+"-"+svc+"-1", []string{"sh", "-c", script}, &got)
		if err != nil {
			t.Fatalf("exec %s: %v", svc, err)
		}
		return got.String(), code
	}
	// CoreDNS reloads its hosts file after about 1 s (NAME_RESOLUTION.md); a busy Mac can need more.
	reach := func(when string) {
		t.Helper()
		var out string
		var code int
		for range 10 {
			if out, code = sh("web", "nc db 5000 </dev/null"); code == 0 && strings.Contains(out, "pong") {
				return
			}
			time.Sleep(time.Second)
		}
		t.Errorf("%s: web cannot reach db after 10 s: %d %q", when, code, out)
	}
	reach("after up")
	if _, code := sh("db", "getent hosts web"); code != 0 {
		t.Error("db cannot resolve web (no depends_on)")
	}
	if _, code := sh("proxy", "getent hosts web"); code != 0 {
		t.Error("proxy cannot resolve web")
	}

	// A restart outside the tool gives db a new address. up updates the names and makes nothing again.
	db := p.name + "-db-1"
	if err := p.rt.Stop(ctx, db, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := p.rt.Start(ctx, db); err != nil {
		t.Fatal(err)
	}
	if out := p.mustRun("up", "-d"); strings.Contains(out, "Removed") {
		t.Errorf("up made a container again:\n%s", out)
	}
	reach("after a restart of db")

	// The DNS container gets a new address. The resolv files follow.
	dns := p.name + "-dns"
	if err := p.rt.Stop(ctx, dns, time.Second); err != nil {
		t.Fatal(err)
	}
	if out := p.mustRun("up", "-d"); strings.Contains(out, "Removed") || !strings.Contains(out, dns+"  Started") {
		t.Errorf("up after a stop of the DNS container:\n%s", out)
	}
	reach("after a restart of the DNS container")
}

// tty keeps sh running after a detached start; without it, sh ends (APPLE_CONTAINER.md §8). A second
// up keeps the container.
func TestITTTY(t *testing.T) {
	p := newIT(t, `
name: PROJECT
services:
  shell:
    image: alpine:3.20
    command: ["sh"]
    tty: true
    stdin_open: true
  plain:
    image: alpine:3.20
    command: ["sh"]
`)
	p.mustRun("up", "-d")
	time.Sleep(4 * time.Second)
	ctx := context.Background()
	state := func(svc string) runtime.State {
		cs, err := p.rt.ListContainers(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cs {
			if c.ID == p.name+"-"+svc+"-1" {
				return c.State
			}
		}
		return runtime.StateUnknown
	}
	if s := state("shell"); s != runtime.StateRunning {
		t.Errorf("shell with tty: %s, want running", s)
	}
	if s := state("plain"); s != runtime.StateStopped {
		t.Errorf("plain sh without tty: %s, want stopped", s)
	}
	if out := p.mustRun("up", "-d"); strings.Contains(out, "Removed (") {
		t.Errorf("the second up made a container again:\n%s", out)
	}
}

// A build secret from the environment reaches the build, and no secret file stays in the state
// directory after the build (DESIGN.md D25).
func TestITBuildSecret(t *testing.T) {
	p := newIT(t, `
name: PROJECT
services:
  app:
    build:
      context: .
      secrets: [tok]
    image: PROJECT-app:it
    command: ["sleep", "infinity"]
secrets:
  tok: {environment: IT_BUILD_TOKEN}
`)
	value := "it-secret-" + p.name
	sum := sha256.Sum256([]byte(value))
	p.write("Dockerfile", "FROM alpine:3.20\nRUN --mount=type=secret,id=tok test \"$(sha256sum < /run/secrets/tok | cut -c1-64)\" = \""+hex.EncodeToString(sum[:])+"\"\n")
	t.Setenv("IT_BUILD_TOKEN", value)
	out := p.mustRun("build")
	if strings.Contains(out, value) {
		t.Errorf("the value is in the output:\n%s", out)
	}
	err := filepath.WalkDir(p.deps.StateDir, func(path string, d os.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(d.Name(), "env-") {
			t.Errorf("secret file %s stays", path)
		}
		return err
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := p.rt.ImageDelete(context.Background(), p.name+"-app:it"); err != nil {
		t.Errorf("delete the test image: %v", err)
	}
}

// pull_policy never stops before a change when the image is not on this Mac.
func TestITPullPolicyNever(t *testing.T) {
	p := newIT(t, `
name: PROJECT
services:
  app:
    image: ccprobe-not-local:1
    pull_policy: never
`)
	out, err := p.run("up", "-d")
	if err == nil || !strings.Contains(out+err.Error(), "is not on this Mac, and pull_policy is never") {
		t.Errorf("got %v\n%s", err, out)
	}
}
