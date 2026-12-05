package runtime

import (
	"strings"
	"testing"
	"unicode"
)

// Options of `container create` whose value is the next word. Such a value must not look like an option.
var separateValue = map[string]bool{
	"--name": true, "--label": true, "--cpus": true, "--memory": true, "--volume": true,
	"--tmpfs": true, "--network": true, "--publish": true,
}

// FuzzCreateArgs checks that a value from the Compose file cannot become an option or move the image.
func FuzzCreateArgs(f *testing.F) {
	f.Add("p-web-1", "alpine:3.20", "/app", "sh", "1000:1000", "com.example.team", "core", "/Users/x/src", "/src", "data", "-c")
	f.Add("-rm", "--privileged", "rel", "--x", "-u", "-k", "-v=1", "/a:/b", "/b", "-v", "--")
	f.Add("a.b", "img", "/", "", "root", "dev.container-compose.project", "x=y", "/", "/a/../b", "../x", "--help")
	f.Fuzz(func(t *testing.T, name, image, workdir, entrypoint, user, labelKey, labelValue, bindSrc, target, volume, arg string) {
		s := ContainerSpec{
			Name: name, Image: image, WorkingDir: workdir, Entrypoint: entrypoint, User: user,
			UserLabels: map[string]string{labelKey: labelValue},
			Labels:     map[string]string{"dev.container-compose.project": labelValue},
			Mounts: []Mount{
				{Type: MountBind, Source: bindSrc, Target: target},
				{Type: MountVolume, Source: volume, Target: target + "2"},
				{Type: MountTmpfs, Target: target + "3"},
			},
			Networks: []string{volume},
			Command:  []string{arg, arg},
			// Flags without a value must not move the image.
			TTY: len(arg)%2 == 0, Interactive: len(name)%2 == 0,
		}
		args, err := CreateArgs(s)
		if err != nil {
			return
		}
		img := len(args) - len(s.Command) - 1
		if args[0] != "create" || args[img] != image || strings.HasPrefix(image, "-") {
			t.Fatalf("the image is not the first positional argument: %q", args)
		}
		for i := 1; i < img; i++ {
			a := args[i]
			// The entrypoint is free text, as in Compose. argv has no shell, so only NUL is a problem.
			if strings.ContainsRune(a, 0) || !strings.HasPrefix(a, "--entrypoint=") && strings.ContainsAny(a, "\n\r") {
				t.Errorf("argument %q contains a control character", a)
			}
			if separateValue[a] {
				i++
				if v := args[i]; v == "" || strings.HasPrefix(v, "-") {
					t.Errorf("the value of %s is %q", a, v)
				}
				continue
			}
			if !strings.HasPrefix(a, "--") {
				t.Errorf("argument %q is not an option, in %q", a, args)
			}
		}
	})
}

// FuzzRedact checks that the debug log never shows a secret value.
func FuzzRedact(f *testing.F) {
	f.Add("API_TOKEN", "value", "--env=")
	f.Add("db_password", "a=b", "")
	f.Add("x", "--y", "--build-arg=")
	f.Fuzz(func(t *testing.T, key, value, prefix string) {
		const marker = "SECRETVALUE"
		// The tool makes only NAME=VALUE and --opt=NAME=VALUE words.
		optPrefix := strings.HasPrefix(prefix, "--") && strings.Index(prefix, "=") == len(prefix)-1
		if strings.Contains(key+prefix, marker[:6]) || strings.Contains(key, "=") || strings.Contains(prefix, "=") && !optPrefix {
			return
		}
		cases := [][]string{
			{"build", "--build-arg=" + key + "=" + marker + value},
			{"login", "--password", marker + value},
			{"login", "--token", marker + value},
			{"x", prefix + "MY_SECRET" + key + "=" + marker + value},
			{"x", prefix + key + "_PASSWORD=" + marker + value},
		}
		for _, argv := range cases {
			got := Redact(argv)
			if len(got) != len(argv) {
				t.Fatalf("Redact changed the length: %q", got)
			}
			if strings.Contains(strings.Join(got, " "), marker) {
				t.Errorf("Redact(%q) = %q", argv, got)
			}
		}
	})
}

// FuzzParse checks that output from the runtime cannot crash the tool.
func FuzzParse(f *testing.F) {
	for _, s := range []string{`[]`, `[{}]`, `null`, `{"a":1}`, `[{"configuration":{"id":"x","labels":{"a":"b"}},"status":"running","networks":[{"address":"192.168.64.3/24"}]}]`, `[{"id":"n","state":"running","config":{"labels":{}},"status":{"address":"10.0.0.0/24","gateway":"10.0.0.1"}}]`, `[{"descriptor":{"digest":"sha256:00"}}]`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		ParseContainers(data)
		ParseNetworks(data)
		ParseVolumes(data)
		ParseImageDigest(data)
		ParseImageDigests(data)
	})
}

// A build secret must give exactly the fields id and src, so a value cannot add env= or another src.
func FuzzBuildSecretArgs(f *testing.F) {
	f.Add("npm", "/Users/x/Library/Application Support/s")
	f.Add("a,src=/etc/passwd", "/a")
	f.Add("a", "/b,env=HOME")
	f.Add("a", "/p/\"x,src=/etc/passwd\"")
	f.Fuzz(func(t *testing.T, id, src string) {
		args, err := BuildArgs(BuildSpec{Tag: "p-a", Context: "/c", Dockerfile: "/c/D", Secrets: []BuildSecret{{id, src}}})
		if err != nil {
			return
		}
		var n int
		for _, a := range args {
			v, ok := strings.CutPrefix(a, "--secret=")
			if !ok {
				continue
			}
			n++
			fields := strings.Split(v, ",")
			if len(fields) != 2 || fields[0] != "id="+id || fields[1] != "src="+src || strings.ContainsFunc(v, unicode.IsControl) {
				t.Errorf("secret argument %q from id %q and src %q", a, id, src)
			}
		}
		if n != 1 {
			t.Errorf("%d secret arguments", n)
		}
	})
}
