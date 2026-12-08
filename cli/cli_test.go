package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func mustParse(t *testing.T, args ...string) *newOpts {
	t.Helper()
	o, err := parseNew(args)
	if err != nil {
		t.Fatalf("parseNew(%v): %v", args, err)
	}
	return o
}

func TestProfilesCombineInCanonicalOrder(t *testing.T) {
	a := mustParse(t, "--profile", "vpn", "--profile", "k8s").features.canonical()
	b := mustParse(t, "--profile", "k8s, vpn").features.canonical()
	if a != b || a != "core,devlite,k8s,vpn" {
		t.Fatalf("got %q and %q", a, b)
	}
	if got := mustParse(t).features.canonical(); got != "core" {
		t.Fatalf("default features = %q", got)
	}
	if got := mustParse(t, "-p", "op").features.canonical(); got != "core,op" {
		t.Fatalf("op profile = %q", got)
	}
}

func TestUnknownNamesAreRejected(t *testing.T) {
	for _, args := range [][]string{
		{"--profile", "nope"}, {"--features", "nope"}, {"--bogus"}, {"--cpus"},
		{"--logins", "mine"}, {"--op-token", "ops_literal_token"},
	} {
		if _, err := parseNew(args); err == nil {
			t.Errorf("parseNew(%v) should fail", args)
		}
	}
}

func TestAgentVMsAreIsolatedByDefault(t *testing.T) {
	ai := mustParse(t, "--profile", "ai")
	if ai.logins != "own" || ai.agent != "off" {
		t.Fatalf("ai: logins=%s agent=%s", ai.logins, ai.agent)
	}
	plain := mustParse(t, "--profile", "devlite")
	if plain.logins != "shared" || plain.agent != "on" {
		t.Fatalf("devlite: logins=%s agent=%s", plain.logins, plain.agent)
	}
	// each half opts back in on its own
	o := mustParse(t, "--profile", "ai", "--logins", "shared")
	if o.logins != "shared" || o.agent != "off" {
		t.Fatalf("ai+shared: logins=%s agent=%s", o.logins, o.agent)
	}
	o = mustParse(t, "--profile", "ai", "--forward-agent")
	if o.logins != "own" || o.agent != "on" {
		t.Fatalf("ai+agent: logins=%s agent=%s", o.logins, o.agent)
	}
}

func TestAutoSize(t *testing.T) {
	cases := []struct {
		feats    string
		cpu, mem int
		want     vmSize
	}{
		{"core", 10, 32, vmSize{2, 2, 20}},
		{"core,devlite,ai", 10, 32, vmSize{4, 8, 60}},
		{"core,devlite,dev,ai,docker", 10, 32, vmSize{4, 8, 80}},
		{"core,devlite,ai", 2, 8, vmSize{2, 4, 60}}, // capped to the host
		{"core,devlite,ai", 0, 0, vmSize{4, 8, 60}}, // host unknown: no cap
	}
	for _, c := range cases {
		f := featureSet{}
		for _, n := range strings.Split(c.feats, ",") {
			f[n] = true
		}
		if got := autoSize(f, c.cpu, c.mem); got != c.want {
			t.Errorf("autoSize(%s, %d, %d) = %v, want %v", c.feats, c.cpu, c.mem, got, c.want)
		}
	}
	for _, f := range knownFeatures {
		if _, ok := sizes[f]; !ok {
			t.Errorf("feature %s has no size row", f)
		}
	}
}

func TestNormMount(t *testing.T) {
	cases := map[string]string{
		"~/code":      "/h/code:w",
		"~/notes:ro":  "/h/notes",
		"~":           "/h:w",
		"/abs/dir/:w": "/abs/dir:w",
		"rel":         "/cwd/rel:w",
		"./rel:r":     "/cwd/rel",
		"":            "",
		"/a,b/c":      "/a,b/c:w",
		"/with space": "/with space:w",
	}
	for in, want := range cases {
		if got := normMount(in, "/cwd", "/h"); got != want {
			t.Errorf("normMount(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseRefs(t *testing.T) {
	got := parseRefs("# comment\nGH_TOKEN=op://Private/GitHub/token\n\n#X=op://a/b/c\nBAD=plain\nA_1=op://v/i with space/f\n")
	want := []secretRef{{"GH_TOKEN", "op://Private/GitHub/token"}, {"A_1", "op://v/i with space/f"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
}

func TestPickKey(t *testing.T) {
	keys := []string{"ssh-ed25519 AAAA1 other", "ssh-ed25519 AAAA2 Github Key"}
	if k, ok := pickKey(keys, "github"); !ok || !strings.Contains(k, "AAAA2") {
		t.Fatalf("pattern match failed: %q %v", k, ok)
	}
	if _, ok := pickKey(keys, "nomatch"); ok {
		t.Fatal("several keys and no match must not pick one")
	}
	if k, ok := pickKey(keys[:1], "nomatch"); !ok || !strings.Contains(k, "AAAA1") {
		t.Fatal("a lone key should be taken as it is")
	}
}

func TestProxyAgentXML(t *testing.T) {
	x := proxyAgentXML("/bin/dotenv-tools", "hsg", "9090", "", "/log")
	for _, want := range []string{
		"<string>dotenv.vm-proxy.hsg</string>", "<string>/bin/dotenv-tools</string>",
		"<string>ensure</string>", "<string>9090</string>", "<string>--quiet</string>",
		"<integer>60</integer>",
	} {
		if !strings.Contains(x, want) {
			t.Errorf("plist lacks %s", want)
		}
	}
	if strings.Contains(x, "LIMA_HOME") {
		t.Error("LIMA_HOME should only appear when set")
	}
}

// ---- dotenv-persist ----------------------------------------------------------------

func persistDirs(t *testing.T) (homeDir, store string) {
	t.Helper()
	d := t.TempDir()
	homeDir, store = filepath.Join(d, "home"), filepath.Join(d, "store")
	for _, p := range []string{homeDir, store} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(d, "config"))
	return
}

func write(t *testing.T, p, content string, age time.Duration) {
	t.Helper()
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	ts := time.Now().Add(-age)
	_ = os.Chtimes(p, ts, ts)
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestLinkOneCapturesFirstLogin(t *testing.T) {
	h, s := persistDirs(t)
	write(t, filepath.Join(h, ".config/gh/hosts.yml"), "tok", 0)
	linkOne(h, s, ".config/gh/hosts.yml")
	if !linksTo(filepath.Join(h, ".config/gh/hosts.yml"), filepath.Join(s, ".config/gh/hosts.yml")) {
		t.Fatal("not linked into the store")
	}
	if read(t, filepath.Join(s, ".config/gh/hosts.yml")) != "tok" {
		t.Fatal("content not captured")
	}
	if fi, _ := os.Stat(filepath.Join(s, ".config/gh/hosts.yml")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode changed to %v", fi.Mode().Perm())
	}
	linkOne(h, s, ".config/gh/hosts.yml") // idempotent
	if read(t, filepath.Join(h, ".config/gh/hosts.yml")) != "tok" {
		t.Fatal("second run broke it")
	}
}

func TestLinkOneNewerLocalWins(t *testing.T) {
	h, s := persistDirs(t)
	write(t, filepath.Join(s, "f"), "old", time.Hour)
	write(t, filepath.Join(h, "f"), "rotated", 0) // a tool replaced our symlink by rename()
	linkOne(h, s, "f")
	if read(t, filepath.Join(h, "f")) != "rotated" || read(t, filepath.Join(s, "f.dotenv-bak")) != "old" {
		t.Fatal("newer local credential was not promoted, or the old one was not kept")
	}
}

func TestLinkOneNewerStoreWins(t *testing.T) {
	h, s := persistDirs(t)
	write(t, filepath.Join(s, "f"), "stored", 0)
	write(t, filepath.Join(h, "f"), "stale", time.Hour)
	linkOne(h, s, "f")
	if read(t, filepath.Join(h, "f")) != "stored" || read(t, filepath.Join(h, "f.dotenv-bak")) != "stale" {
		t.Fatal("stored credential should win, with the local one kept as a backup")
	}
}

func TestLinkOneDanglingAndUnsafe(t *testing.T) {
	h, s := persistDirs(t)
	linkOne(h, s, ".ssh/id_ed25519_vm") // neither side exists yet
	if !linksTo(filepath.Join(h, ".ssh/id_ed25519_vm"), filepath.Join(s, ".ssh/id_ed25519_vm")) {
		t.Fatal("expected a dangling link for the first write to follow")
	}
	linkOne(h, s, "../escape")
	if _, err := os.Lstat(filepath.Join(h, "../escape")); err == nil {
		t.Fatal("unsafe path was linked")
	}
}

func TestRetireRemovesOnlyStoreLinks(t *testing.T) {
	h, s := persistDirs(t)
	_ = os.Symlink(filepath.Join(s, ".claude.json"), filepath.Join(h, ".claude.json"))
	write(t, filepath.Join(h, ".claude/.credentials.json"), "local", 0)
	retireOne(h, s, ".claude.json")
	retireOne(h, s, ".claude/.credentials.json")
	if _, err := os.Lstat(filepath.Join(h, ".claude.json")); err == nil {
		t.Fatal("link into the store should be gone")
	}
	if read(t, filepath.Join(h, ".claude/.credentials.json")) != "local" {
		t.Fatal("a real local file must be left alone")
	}
}

func TestParseLimaList(t *testing.T) {
	vms := parseLimaList(`{"name":"work","status":"Running","dir":"/l/work","cpus":2,"memory":4294967296,"disk":32212254720}
garbage
{"name":"box","status":"Stopped","cpus":4,"memory":8589934592,"disk":64424509440}`)
	if len(vms) != 2 || vms[0].Name != "box" || vms[1].CPUs != 2 || gib(vms[1].Memory) != "4" || vms[1].Dir != "/l/work" {
		t.Fatalf("%+v", vms)
	}
}

func TestChecker(t *testing.T) {
	c := &checker{}
	c.problem("x", "broken", func() bool { t.Fatal("repaired without --fix"); return true })
	c.warn("y", "odd")
	if c.bad != 2 || c.fixable != 1 {
		t.Fatalf("%+v", c)
	}
	c = &checker{fix: true}
	c.problem("x", "broken", func() bool { return true })
	c.problem("x", "broken", func() bool { return false })
	if c.bad != 1 || c.done != 1 {
		t.Fatalf("%+v", c)
	}
}

func TestLinkTmuxState(t *testing.T) {
	h, store := t.TempDir(), t.TempDir()
	old := filepath.Join(h, ".local/share/tmux/resurrect")
	os.MkdirAll(old, 0o755)
	os.WriteFile(filepath.Join(old, "tmux_resurrect_1.txt"), []byte("state"), 0o644)
	os.Symlink("tmux_resurrect_1.txt", filepath.Join(old, "last"))
	linkTmuxState(h, store, "lima-work")
	linkTmuxState(h, store, "lima-work") // idempotent
	if b, _ := os.ReadFile(filepath.Join(old, "last")); string(b) != "state" {
		t.Fatalf("save not reachable through the link: %q", b)
	}
	if !exists(filepath.Join(store, "tmux/lima-work/tmux_resurrect_1.txt")) {
		t.Fatal("save not in the store")
	}
	// a rebuilt VM: empty home, same store
	h2 := t.TempDir()
	linkTmuxState(h2, store, "lima-work")
	if b, _ := os.ReadFile(filepath.Join(h2, ".local/share/tmux/resurrect/last")); string(b) != "state" {
		t.Fatal("rebuilt VM does not see the save")
	}
}
