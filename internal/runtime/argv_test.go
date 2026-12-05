package runtime

import (
	"flag"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// Each golden file has one argument on each line, quoted, so whitespace and control characters show.
func checkGolden(t *testing.T, name string, args []string) {
	t.Helper()
	var b strings.Builder
	for _, a := range args {
		b.WriteString(strconv.Quote(a))
		b.WriteByte('\n')
	}
	path := filepath.Join("testdata", "argv", name+".golden")
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update)", err)
	}
	if b.String() != string(want) {
		t.Errorf("%s: argv differs from the golden file\ngot:\n%s\nwant:\n%s", name, b.String(), want)
	}
}

func mustArgs(t *testing.T) func([]string, error) []string {
	return func(args []string, err error) []string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return args
	}
}

func TestArgvGolden(t *testing.T) {
	must := mustArgs(t)
	full := ContainerSpec{
		Name:        "web-app-1",
		Image:       "docker.io/library/nginx:1.27",
		Entrypoint:  "-x",
		WorkingDir:  "/srv/app",
		EnvFile:     "/Users/x/Library/Application Support/container-compose/projects/0123/env-abc",
		CPUs:        2,
		MemoryMiB:   512,
		UserLabels:  map[string]string{"com.example.Team": "core"},
		User:        "1000:1000",
		CapAdd:      []string{"NET_ADMIN"},
		CapDrop:     []string{"ALL"},
		Init:        true,
		ReadOnly:    true,
		TTY:         true,
		Interactive: true,
		Ulimits:     []Ulimit{{Name: "nofile", Soft: 1024, Hard: 2048}},
		Platform:    "linux/amd64",
		ShmSizeMiB:  128,
		// Arguments that look like options or contain shell characters stay values after the image.
		Command: []string{"--config=/etc/x", "-c", "echo $HOME; rm -rf / && `id`", "line1\nline2"},
		Labels: map[string]string{
			"dev.container-compose.service": "app",
			"dev.container-compose.project": "web",
		},
		Networks: []string{"web_default"},
		Mounts: []Mount{
			{Type: MountBind, Source: "/Users/x/src/app", Target: "/app", ReadOnly: true},
			{Type: MountVolume, Source: "web_data", Target: "/var/lib/data"},
			{Type: MountTmpfs, Target: "/tmp"},
		},
		Ports: []Port{
			{HostPort: 8080, ContainerPort: 80},
			{HostIP: netip.MustParseAddr("0.0.0.0"), HostPort: 8443, ContainerPort: 443, Protocol: "tcp"},
			{HostIP: netip.MustParseAddr("::1"), HostPort: 5353, ContainerPort: 53, Protocol: "udp"},
		},
	}
	checkGolden(t, "create-full", must(CreateArgs(full)))
	checkGolden(t, "create-minimal", must(CreateArgs(ContainerSpec{Name: "p-s-1", Image: "alpine:3.20"})))
	checkGolden(t, "list-all", ListArgs(true))
	checkGolden(t, "list-running", ListArgs(false))
	checkGolden(t, "inspect", must(InspectArgs("p-s-1")))
	checkGolden(t, "start", must(StartArgs("p-s-1")))
	checkGolden(t, "exec-interactive", must(ExecInteractiveArgs("p-s-1", ExecSpec{Argv: []string{"psql", "-U", "postgres"},
		Interactive: true, TTY: true, User: "postgres", WorkDir: "/tmp", EnvFile: "/s/env-1", EnvNames: []string{"PGPASSWORD"}})))
	checkGolden(t, "logs-follow", must(LogsArgs("p-s-1", LogOptions{Follow: true, Tail: 20})))
	checkGolden(t, "logs", must(LogsArgs("p-s-1", LogOptions{})))
	checkGolden(t, "start-attached", must(StartAttachedArgs("p-s-1")))
	checkGolden(t, "exec", must(ExecArgs("p-s-1", []string{"/bin/sh", "-c", "pg_isready -U postgres || exit 1"})))
	checkGolden(t, "stop", must(StopArgs("p-s-1", 1500*time.Millisecond)))
	checkGolden(t, "stop-signal", must(StopSignalArgs("p-s-1", 30*time.Second, "SIGQUIT")))
	checkGolden(t, "delete-force", must(DeleteArgs("p-s-1", true)))
	checkGolden(t, "delete", must(DeleteArgs("p-s-1", false)))
	checkGolden(t, "network-list", NetworkListArgs())
	checkGolden(t, "network-create", must(NetworkCreateArgs(NetworkSpec{
		Name:   "web_default",
		Labels: map[string]string{"dev.container-compose.project": "web", "dev.container-compose.network": "default"},
	})))
	checkGolden(t, "network-delete", must(NetworkDeleteArgs("web_default")))
	checkGolden(t, "network-create-internal", must(NetworkCreateArgs(NetworkSpec{Name: "web_back", Internal: true})))
	checkGolden(t, "volume-list", VolumeListArgs())
	checkGolden(t, "image-list", ImageListArgs())
	checkGolden(t, "build", must(BuildArgs(BuildSpec{Tag: "shop-api", Context: "/src/shop/api", Dockerfile: "/src/shop/api/Dockerfile",
		Args: map[string]string{"VERSION": "1.2", "EQ": "a=b"}, Target: "dev", NoCache: true, Pull: true})))
	checkGolden(t, "image-inspect", must(ImageInspectArgs("postgres:17")))
	checkGolden(t, "image-pull", must(ImagePullArgs("postgres:17", "")))
	checkGolden(t, "image-save", must(ImageSaveArgs("postgres:17", "/Users/x/state/projects/0123/image-abc", "")))
	checkGolden(t, "volume-create", must(VolumeCreateArgs(VolumeSpec{Name: "web_data",
		Labels: map[string]string{"dev.container-compose.project": "web", "dev.container-compose.volume": "data"}})))
	checkGolden(t, "volume-delete", must(VolumeDeleteArgs("web_data")))
}

func TestArgvRejects(t *testing.T) {
	ok := ContainerSpec{Name: "p-s-1", Image: "alpine"}
	cases := map[string]func(*ContainerSpec){
		"name with option":    func(s *ContainerSpec) { s.Name = "--privileged" },
		"name with slash":     func(s *ContainerSpec) { s.Name = "../x" },
		"name dot first":      func(s *ContainerSpec) { s.Name = ".ab" },
		"image with option":   func(s *ContainerSpec) { s.Image = "--mount=type=bind,source=/,target=/h" },
		"image with shell":    func(s *ContainerSpec) { s.Image = "alpine;id" },
		"label key upper":     func(s *ContainerSpec) { s.Labels = map[string]string{"A": "b"} },
		"label value equals":  func(s *ContainerSpec) { s.Labels = map[string]string{"a": "b=c"} },
		"label value nl":      func(s *ContainerSpec) { s.Labels = map[string]string{"a": "b\nc"} },
		"network option":      func(s *ContainerSpec) { s.Networks = []string{"--x"} },
		"port zero":           func(s *ContainerSpec) { s.Ports = []Port{{HostPort: 0, ContainerPort: 80}} },
		"port proto":          func(s *ContainerSpec) { s.Ports = []Port{{HostPort: 1, ContainerPort: 1, Protocol: "sctp"}} },
		"port range end":      func(s *ContainerSpec) { s.Ports = []Port{{HostPort: 65530, ContainerPort: 1, Count: 10}} },
		"port limit":          func(s *ContainerSpec) { s.Ports = make([]Port, MaxPublish+1) },
		"port count negative": func(s *ContainerSpec) { s.Ports = []Port{{HostPort: 1, ContainerPort: 1, Count: -5}} },
		"command NUL":         func(s *ContainerSpec) { s.Command = []string{"a\x00b"} },
		"entrypoint NUL":      func(s *ContainerSpec) { s.Entrypoint = "a\x00" },
		"workdir relative":    func(s *ContainerSpec) { s.WorkingDir = "tmp" },
		"env file relative":   func(s *ContainerSpec) { s.EnvFile = "x.env" },
		"bind relative":       func(s *ContainerSpec) { s.Mounts = []Mount{{Type: MountBind, Source: "src", Target: "/a"}} },
		"bind dotdot":         func(s *ContainerSpec) { s.Mounts = []Mount{{Type: MountBind, Source: "/a/../etc", Target: "/a"}} },
		"bind colon":          func(s *ContainerSpec) { s.Mounts = []Mount{{Type: MountBind, Source: "/a:/etc", Target: "/a"}} },
		"target colon":        func(s *ContainerSpec) { s.Mounts = []Mount{{Type: MountVolume, Source: "v", Target: "/a:ro"}} },
		"target relative":     func(s *ContainerSpec) { s.Mounts = []Mount{{Type: MountVolume, Source: "v", Target: "a"}} },
		"volume slash":        func(s *ContainerSpec) { s.Mounts = []Mount{{Type: MountVolume, Source: "../v", Target: "/a"}} },
		"volume option":       func(s *ContainerSpec) { s.Mounts = []Mount{{Type: MountVolume, Source: "-v", Target: "/a"}} },
		"mount type":          func(s *ContainerSpec) { s.Mounts = []Mount{{Type: "npipe", Source: "/a", Target: "/a"}} },
		"memory small":        func(s *ContainerSpec) { s.MemoryMiB = 100 },
		"user label ours":     func(s *ContainerSpec) { s.UserLabels = map[string]string{"dev.container-compose.project": "x"} },
		"user label space":    func(s *ContainerSpec) { s.UserLabels = map[string]string{"a b": "x"} },
		"user label equals":   func(s *ContainerSpec) { s.UserLabels = map[string]string{"a": "b=c"} },
		"user label option":   func(s *ContainerSpec) { s.UserLabels = map[string]string{"-x": "y"} },
		"user option":         func(s *ContainerSpec) { s.User = "--privileged" },
		"cap":                 func(s *ContainerSpec) { s.CapAdd = []string{"a b"} },
		"ulimit":              func(s *ContainerSpec) { s.Ulimits = []Ulimit{{Name: "nofile", Soft: 5, Hard: 1}} },
		"platform":            func(s *ContainerSpec) { s.Platform = "--x" },
		"cpus negative":       func(s *ContainerSpec) { s.CPUs = -1 },
		"env file newline":    func(s *ContainerSpec) { s.EnvFile = "/a\n--privileged" },
		"workdir dotdot":      func(s *ContainerSpec) { s.WorkingDir = "/a/../b" },
	}
	for name, mutate := range cases {
		s := ok
		mutate(&s)
		if args, err := CreateArgs(s); err == nil {
			t.Errorf("%s: accepted, argv %q", name, args)
		}
	}
	for _, id := range []string{"", "-f", "--all", "a/b", "a b", "x"} {
		if _, err := StopArgs(id, time.Second); err == nil {
			t.Errorf("StopArgs(%q) accepted", id)
		}
		if _, err := DeleteArgs(id, true); err == nil {
			t.Errorf("DeleteArgs(%q) accepted", id)
		}
	}
	if _, err := NetworkCreateArgs(NetworkSpec{Name: "Upper"}); err == nil {
		t.Error("NetworkCreateArgs accepted an uppercase name")
	}
}

func TestStopSignalRejects(t *testing.T) {
	for _, sig := range []string{"", "--x", "sig quit", "SIG;KILL"} {
		if _, err := StopSignalArgs("p-s-1", time.Second, sig); err == nil {
			t.Errorf("accepted %q", sig)
		}
	}
}

func TestExecArgsRejects(t *testing.T) {
	for _, argv := range [][]string{nil, {""}, {"--privileged"}, {"sh", "a\x00b"}} {
		if args, err := ExecArgs("p-s-1", argv); err == nil {
			t.Errorf("ExecArgs(%q) accepted: %q", argv, args)
		}
	}
	if _, err := ExecArgs("-x", []string{"true"}); err == nil {
		t.Error("accepted an ID that starts with '-'")
	}
}

func TestExecInteractiveRejects(t *testing.T) {
	for name, s := range map[string]ExecSpec{
		"user option": {Argv: []string{"sh"}, User: "--privileged"},
		"user space":  {Argv: []string{"sh"}, User: "a b"},
		"workdir":     {Argv: []string{"sh"}, WorkDir: "tmp"},
		"env name":    {Argv: []string{"sh"}, EnvNames: []string{"A=B"}},
		"env file":    {Argv: []string{"sh"}, EnvFile: "rel"},
		"command":     {Argv: []string{"-x"}},
	} {
		if args, err := ExecInteractiveArgs("p-s-1", s); err == nil {
			t.Errorf("%s: accepted %q", name, args)
		}
	}
}

func TestBuildArgsReject(t *testing.T) {
	ok := BuildSpec{Tag: "x", Context: "/c", Dockerfile: "/c/Dockerfile"}
	for name, mutate := range map[string]func(*BuildSpec){
		"tag option":   func(s *BuildSpec) { s.Tag = "--x" },
		"relative ctx": func(s *BuildSpec) { s.Context = "c" },
		"ctx dotdot":   func(s *BuildSpec) { s.Context = "/a/../c" },
		"arg name":     func(s *BuildSpec) { s.Args = map[string]string{"A B": "x"} },
		"arg newline":  func(s *BuildSpec) { s.Args = map[string]string{"A": "x\ny"} },
		"target":       func(s *BuildSpec) { s.Target = "--x" },
	} {
		s := ok
		mutate(&s)
		if args, err := BuildArgs(s); err == nil {
			t.Errorf("%s: accepted %q", name, args)
		}
	}
}

func TestImageArgsReject(t *testing.T) {
	if _, err := ImageSaveArgs("--all", "/tmp/x", ""); err == nil {
		t.Error("accepted an image that starts with '-'")
	}
	if _, err := ImageSaveArgs("alpine", "rel/x", ""); err == nil {
		t.Error("accepted a relative output path")
	}
	if _, err := ImagePullArgs("alpine;id", ""); err == nil {
		t.Error("accepted a shell character")
	}
	if _, err := ImagePullArgs("alpine", "linux/s390x"); err == nil {
		t.Error("accepted a platform that the runtime cannot run")
	}
	if args, _ := ImagePullArgs("alpine", "linux/amd64"); !slices.Contains(args, "linux/amd64") {
		t.Errorf("platform not used: %q", args)
	}
}

func TestStopTimeoutRoundsUp(t *testing.T) {
	must := mustArgs(t)
	for d, want := range map[time.Duration]string{0: "0", -time.Second: "0", time.Millisecond: "1", 10 * time.Second: "10"} {
		args := must(StopArgs("p-s-1", d))
		if args[2] != want {
			t.Errorf("timeout %v: got %q, want %q", d, args[2], want)
		}
	}
}

func TestPortRangeArg(t *testing.T) {
	args, err := CreateArgs(ContainerSpec{Name: "p-s-1", Image: "alpine", Ports: []Port{
		{HostPort: 10000, ContainerPort: 20000, Protocol: "udp", Count: 100},
		{HostPort: 8088, ContainerPort: 8088, Count: 1},
	}})
	if err != nil {
		t.Fatal(err)
	}
	j := strings.Join(args, " ")
	if !strings.Contains(j, "--publish 127.0.0.1:10000-10099:20000-20099/udp") || !strings.Contains(j, "--publish 127.0.0.1:8088:8088/tcp") {
		t.Errorf("argv %q", j)
	}
}

func TestCreateArgsDNS(t *testing.T) {
	args, err := CreateArgs(ContainerSpec{Name: "p-a-1", Image: "alpine", DNS: []string{"1.1.1.1"}, DNSSearch: []string{"x.example"}, DNSOptions: []string{"ndots:2"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--dns=1.1.1.1", "--dns-search=x.example", "--dns-option=ndots:2"} {
		if !slices.Contains(args, want) {
			t.Errorf("no %s in %q", want, args)
		}
	}
	for _, bad := range []ContainerSpec{{DNS: []string{"-x"}}, {DNSSearch: []string{"--net"}}, {DNSOptions: []string{"-o"}}} {
		bad.Name, bad.Image = "p-a-1", "alpine"
		if _, err := CreateArgs(bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestCreateArgsMAC(t *testing.T) {
	args, err := CreateArgs(ContainerSpec{Name: "p-a-1", Image: "alpine", Networks: []string{"p_a", "p_b"}, NetworkMACs: map[string]string{"p_b": "02:42:ac:11:00:03"}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(args, "p_a") || !slices.Contains(args, "p_b,mac=02:42:ac:11:00:03") {
		t.Errorf("args %q", args)
	}
	for _, bad := range []ContainerSpec{
		{Networks: []string{"p_a"}, NetworkMACs: map[string]string{"p_a": "01:00:5e:00:00:01"}},
		{Networks: []string{"p_a"}, NetworkMACs: map[string]string{"p_a": "02:42:ac:11:00:03,alias=x.y"}},
		{Networks: []string{"p_a"}, NetworkMACs: map[string]string{"p_other": "02:42:ac:11:00:03"}},
	} {
		bad.Name, bad.Image = "p-a-1", "alpine"
		if _, err := CreateArgs(bad); err == nil {
			t.Errorf("accepted %+v", bad.NetworkMACs)
		}
	}
}

func TestBuildArgsLabelsTagsSSH(t *testing.T) {
	args, err := BuildArgs(BuildSpec{Tag: "p-a", Context: "/src", Dockerfile: "/src/Dockerfile",
		Labels: map[string]string{"k": "v"}, Tags: []string{"p-a:extra"}, SSH: true})
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(args, " ")
	for _, want := range []string{"--tag=p-a:extra", "--label k=v", "--ssh default"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in %q", want, got)
		}
	}
	if args[len(args)-1] != "/src" {
		t.Errorf("the context is not last: %q", args)
	}
	if _, err := BuildArgs(BuildSpec{Tag: "p-a", Context: "/src", Dockerfile: "/src/Dockerfile", Tags: []string{"-x"}}); err == nil {
		t.Error("accepted a tag that starts with '-'")
	}
}

// Review: build and save take the platform; the arm64 forms become linux/arm64.
func TestPlatformArgs(t *testing.T) {
	b, _ := BuildArgs(BuildSpec{Tag: "p-a", Context: "/src", Dockerfile: "/src/Dockerfile", Platform: "linux/amd64"})
	s, _ := ImageSaveArgs("alpine", "/tmp/x", "linux/amd64")
	v8, _ := ImagePullArgs("alpine", "linux/arm64/v8")
	if !slices.Contains(b, "linux/amd64") || !slices.Contains(s, "linux/amd64") || !slices.Contains(v8, "linux/arm64") {
		t.Errorf("build %q, save %q, pull %q", b, s, v8)
	}
}

func TestBuildSecretArgs(t *testing.T) {
	spec := BuildSpec{Tag: "p-a", Context: "/src", Dockerfile: "/src/Dockerfile",
		Secrets: []BuildSecret{{ID: "npm", Src: "/Users/x/Library/Application Support/container-compose/env-1"}}}
	args, err := BuildArgs(spec)
	if err != nil || !slices.Contains(args, "--secret=id=npm,src=/Users/x/Library/Application Support/container-compose/env-1") {
		t.Fatalf("%q %v", args, err)
	}
	for _, bad := range []BuildSecret{{"npm", "rel/path"}, {"npm", "/a,b"}, {"npm", "/a\"b"}, {"npm", "/a/../b"}, {"npm", "/a\nb"}, {"-x", "/a"}, {"a,src=/etc/passwd", "/a"}, {"", "/a"}} {
		spec.Secrets = []BuildSecret{bad}
		if _, err := BuildArgs(spec); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}
