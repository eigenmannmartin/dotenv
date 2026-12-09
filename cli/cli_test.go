package main

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"os/exec"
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
	a := mustParse(t, "--profile", "vpn", "--profile", "ai").features.canonical()
	b := mustParse(t, "--profile", "ai, vpn").features.canonical()
	if a != b || a != "core,dev,vpn,ai" {
		t.Fatalf("got %q and %q", a, b)
	}
	if got := mustParse(t).features.canonical(); got != "core" {
		t.Fatalf("default features = %q", got)
	}
	if got := mustParse(t, "-p", "min,devlite,op,k8s,docker").features.canonical(); got != "core,dev" {
		t.Fatalf("retired profiles = %q", got)
	}
	if got := mustParse(t, "-p", "vpn").features.canonical(); got != "core,vpn" {
		t.Fatalf("vpn is a lean proxy box: %q", got)
	}
}

func TestUnknownNamesAreRejected(t *testing.T) {
	for _, args := range [][]string{
		{"--profile", "nope"}, {"--features", "core"}, {"--bogus"}, {"--cpus"},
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
	plain := mustParse(t, "--profile", "dev")
	if plain.logins != "shared" || plain.agent != "on" {
		t.Fatalf("dev: logins=%s agent=%s", plain.logins, plain.agent)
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
		{"core,vpn", 10, 32, vmSize{2, 2, 20}},
		{"core,dev", 10, 32, vmSize{4, 8, 80}},
		{"core,dev,ai", 2, 8, vmSize{2, 4, 80}}, // capped to the host
		{"core,dev,ai", 0, 0, vmSize{4, 8, 80}}, // host unknown: no cap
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

func TestRecordArgsMakesMountsAbsolute(t *testing.T) {
	args := []string{"--profile", "ai", "--mount", ".", "-m", "~/notes:ro", "--repo", "--mount", "--mount", "/abs:w"}
	o := mustParse(t, args...)
	got := recordArgs(args, o.mountAt, "/cwd/proj", "/h")
	want := []string{"--profile", "ai", "--mount", "/cwd/proj:w", "-m", "/h/notes:ro", "--repo", "--mount", "--mount", "/abs:w"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("recordArgs = %q, want %q", got, want)
	}
	if args[3] != "." {
		t.Error("recordArgs changed its input")
	}
	// What is recorded must read back as the same mounts.
	if back := mustParse(t, got...); !reflect.DeepEqual(back.mounts, []string{"/cwd/proj:w", "/h/notes:ro", "/abs:w"}) {
		t.Errorf("recorded mounts read back as %q", back.mounts)
	}
}

func TestAddMountLaterWins(t *testing.T) {
	d := t.TempDir()
	m := addMount(nil, d)
	m = addMount(m, d+":ro")
	if !reflect.DeepEqual(m, []string{d}) {
		t.Errorf("read-only after writable = %q, want it read-only", m)
	}
	if m = addMount(m, d+":w"); !reflect.DeepEqual(m, []string{d + ":w"}) {
		t.Errorf("writable after read-only = %q", m)
	}
}

func TestCSVQuote(t *testing.T) {
	cases := map[string]string{
		"/h/code:w":       "/h/code:w",
		"/h/a,b:w":        `"/h/a,b:w"`,
		`/h/say "hi"`:     `"/h/say ""hi"""`,
		"/h/with space:w": "/h/with space:w",
	}
	for in, want := range cases {
		if got := csvQuote(in); got != want {
			t.Errorf("csvQuote(%q) = %q, want %q", in, got, want)
		}
	}
}

// A VM can write to its login store, so whatever it plants there must not steer a
// write of ours to somewhere else on the host.
func TestStoreWritesDoNotFollowLinks(t *testing.T) {
	store, victim := t.TempDir(), filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The old predictable temp name and the target itself, both pointing at the victim.
	_ = os.MkdirAll(filepath.Join(store, ".config/git"), 0o755)
	_ = os.Symlink(victim, filepath.Join(store, ".config/git/identity.new"))
	_ = os.Symlink(victim, filepath.Join(store, ".config/git/identity"))
	if err := writeBelow(store, ".config/git/identity", []byte("id"), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "mine" {
		t.Errorf("victim was overwritten: %q", b)
	}
	if isSymlink(filepath.Join(store, ".config/git/identity")) {
		t.Error("the link at the target was kept, not replaced")
	}
	left, _ := filepath.Glob(filepath.Join(store, ".config/git/.identity.*"))
	if len(left) != 0 {
		t.Errorf("temp files left behind: %v", left)
	}

	// A linked directory on the way is refused.
	outside := t.TempDir()
	_ = os.Symlink(outside, filepath.Join(store, ".config/dotenv"))
	if err := writeBelow(store, ".config/dotenv/op-service-account-token", []byte("tok"), 0o600); err == nil {
		t.Error("wrote through a symlinked directory")
	}
	if exists(filepath.Join(outside, "op-service-account-token")) {
		t.Error("token landed outside the store")
	}

	// What a write would refuse is known without writing: `vm rebuild` asks before it deletes.
	fresh := t.TempDir()
	if err := checkBelow(fresh, opTokenRel); err != nil {
		t.Errorf("an empty store refused: %v", err)
	}
	if exists(filepath.Join(fresh, ".config")) {
		t.Error("checkBelow created something")
	}
	if err := checkBelow(store, opTokenRel); err == nil {
		t.Error("checkBelow missed the symlinked directory")
	}
	_ = os.WriteFile(filepath.Join(fresh, ".config"), nil, 0o644)
	if err := checkBelow(fresh, opTokenRel); err == nil {
		t.Error("checkBelow missed a file where a directory has to be")
	}
	if err := checkBelow(filepath.Join(fresh, ".config"), opTokenRel); err == nil {
		t.Error("checkBelow missed a store that is a file")
	}
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, opTokenRel), 0o755)
	if err := checkBelow(dir, opTokenRel); err == nil {
		t.Error("checkBelow missed a directory at the file's place")
	}
}

func TestSizeErr(t *testing.T) {
	for _, ok := range [][2]string{{"--cpus", "4"}, {"--memory", "8"}, {"--memory", "7.5"}, {"--disk", "100"}} {
		if err := sizeErr(ok[0], ok[1]); err != nil {
			t.Errorf("%s %s: %v", ok[0], ok[1], err)
		}
	}
	for _, bad := range [][2]string{{"--cpus", "0"}, {"--cpus", "08"}, {"--cpus", "+4"}, {"--cpus", "2.5"}, {"--cpus", "abc"}, {"--memory", "8G"}, {"--disk", "50GiB"}, {"--disk", "-1"}, {"--memory", "NaN"}, {"--memory", "Inf"}, {"--disk", ""}} {
		if sizeErr(bad[0], bad[1]) == nil {
			t.Errorf("%s %q was accepted", bad[0], bad[1])
		}
	}
	if _, err := parseNew([]string{"--memory", "8G"}); err == nil {
		t.Error("vm new --memory 8G was accepted")
	}
	if o := mustParse(t, "--cpus", "6", "--disk", "80"); o.cpus != "6" || o.disk != "80" {
		t.Errorf("sizes not kept: %+v", o)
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
	// The name is what is matched, not the key type or blob …
	if _, ok := pickKey(keys, "ed25519"); ok {
		t.Fatal("a pattern must not match the key type")
	}
	// … except a whole blob, which is how dx names the VM's key to a container, or a
	// pasted public key.
	for _, pat := range []string{"AAAA1", "ssh-ed25519 AAAA1", "ssh-ed25519 AAAA1 whatever"} {
		if k, ok := pickKey(keys, pat); !ok || !strings.Contains(k, "other") {
			t.Fatalf("key %q as the pattern: %q %v", pat, k, ok)
		}
	}
	if _, ok := pickKey(keys, "ssh-rsa AAAA1"); ok {
		t.Fatal("a public key of another type must not match")
	}
}

// ~/.gitconfig is copied into devcontainers, under another home: what setup wrote as
// absolute paths by earlier versions is rewritten to forms valid anywhere.
func TestMakePortable(t *testing.T) {
	d := t.TempDir()
	t.Setenv("HOME", d)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	os.MkdirAll(filepath.Join(d, ".ssh"), 0o700)
	pub := filepath.Join(d, ".ssh/signing_key.pub")
	os.WriteFile(pub, []byte("ssh-ed25519 AAAA1 Github Key\n"), 0o644)
	gitSet("user.signingkey", pub)
	gitSet("gpg.ssh.allowedSignersFile", filepath.Join(d, ".ssh/allowed_signers"))
	if u := unportable(); u != "user.signingkey, gpg.ssh.allowedSignersFile" {
		t.Fatalf("unportable: %q", u)
	}
	makePortable()
	if k := gitGet("user.signingkey"); k != "key::ssh-ed25519 AAAA1" || keyBlob(k) != "AAAA1" {
		t.Errorf("agent key: %q", k)
	}
	if a := gitGet("gpg.ssh.allowedSignersFile"); a != signersConf || unportable() != "" {
		t.Errorf("allowed signers: %q (%s)", a, unportable())
	}

	gitSet("user.signingkey", localKeyPath())
	makePortable()
	if k := gitGet("user.signingkey"); k != localKeyConf || !isLocalKey(k) {
		t.Errorf("own key: %q", k)
	}
	// Not ours, or gone: left for doctor to report, never guessed at.
	for _, k := range []string{"/elsewhere/id_rsa", filepath.Join(d, ".ssh/gone.pub")} {
		gitSet("user.signingkey", k)
		makePortable()
		if got := gitGet("user.signingkey"); got != k {
			t.Errorf("%s rewritten to %q", k, got)
		}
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

// `dotenv-persist add .config/gh/` links the directory; the file listed inside it is
// then already in the store, and linking it again would make it a link to itself.
func TestLinkOneInsideAKeptDirectory(t *testing.T) {
	h, store := t.TempDir(), t.TempDir()
	_ = os.MkdirAll(filepath.Join(h, ".config"), 0o755)
	_ = os.MkdirAll(filepath.Join(store, ".config/gh"), 0o755)
	_ = os.WriteFile(filepath.Join(store, ".config/gh/hosts.yml"), []byte("token"), 0o600)
	linkOne(h, store, ".config/gh/")
	for _, rel := range []string{".config/gh/hosts.yml", ".config/gh/not-there-yet"} {
		linkOne(h, store, rel)
		if isSymlink(filepath.Join(store, rel)) {
			t.Errorf("%s in the store became a symlink", rel)
		}
	}
	if b, err := os.ReadFile(filepath.Join(h, ".config/gh/hosts.yml")); err != nil || string(b) != "token" {
		t.Errorf("hosts.yml no longer readable through the kept directory: %q %v", b, err)
	}
	if left, _ := filepath.Glob(filepath.Join(store, ".config/gh/*.dotenv-bak")); len(left) != 0 {
		t.Errorf("backup files made: %v", left)
	}
}

func TestMergeEnv(t *testing.T) {
	got := mergeEnv([]string{"A=1", "TOK=", "B=2", "TOKEN=keep"}, []string{"TOK=new"})
	if want := []string{"A=1", "B=2", "TOKEN=keep", "TOK=new"}; !reflect.DeepEqual(got, want) {
		t.Errorf("mergeEnv = %q, want %q", got, want)
	}
	if got := mergeEnv([]string{"A=1"}, nil); !reflect.DeepEqual(got, []string{"A=1"}) {
		t.Errorf("mergeEnv without extras = %q", got)
	}
}

func TestDiskUse(t *testing.T) {
	pct, free, ok := diskUse(t.TempDir())
	if !ok || pct < 0 || pct > 100 || free < 0 {
		t.Errorf("diskUse = %d%% %.1f GiB %v", pct, free, ok)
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

func TestHostRef(t *testing.T) {
	repo, bin := t.TempDir(), t.TempDir()
	git := func(a ...string) {
		t.Helper()
		if b, err := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t"}, a...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", a, err, b)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	if got := hostRef(); got != "main" {
		t.Errorf("no chezmoi: %q", got)
	}
	git("init", "-q", "-b", "feature/x")
	os.Mkdir(filepath.Join(repo, "home"), 0o755)
	os.WriteFile(filepath.Join(bin, "chezmoi"), []byte("#!/bin/sh\necho '"+repo+"/home'\n"), 0o755)
	if got := hostRef(); got != "feature/x" {
		t.Errorf("on a branch: %q", got)
	}
	git("commit", "-q", "--allow-empty", "-m", "x")
	git("checkout", "-q", "--detach")
	if got := hostRef(); got != "main" {
		t.Errorf("detached: %q", got)
	}
}

func TestWorkDir(t *testing.T) {
	d := t.TempDir()
	t.Setenv("HOME", d)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(d, "config"))
	cfg := filepath.Join(d, "config", "dotenv")
	os.MkdirAll(filepath.Join(cfg, "vms"), 0o755)
	if got := workDir("none"); got != "" {
		t.Errorf("no record, no vm-mounts: %q", got)
	}
	os.WriteFile(filepath.Join(cfg, "vm-mounts"), []byte("# shared\n~/notes:ro\n"), 0o644)
	if got := workDir("none"); got != filepath.Join(d, "notes") {
		t.Errorf("vm-mounts only: %q", got)
	}
	os.WriteFile(filepath.Join(cfg, "vms", "box"), []byte("--profile\ndev\n--mount\n/Users/x/code/p q:w\n"), 0o644)
	if got := workDir("box"); got != "/Users/x/code/p q" {
		t.Errorf("own mount first: %q", got)
	}
	os.WriteFile(filepath.Join(cfg, "vms", "bare"), []byte("--no-mounts\n"), 0o644)
	if got := workDir("bare"); got != "" {
		t.Errorf("--no-mounts: %q", got)
	}
}

func TestInScope(t *testing.T) {
	scope := []string{"op://Dev/*", "op://Private/GitHub/token"}
	for ref, want := range map[string]bool{
		"op://Dev/db/password":           true,
		"op://Dev/db/section/field":      true,
		"op://Dev/otp/one?attribute=otp": true,
		"op://Private/GitHub/token":      true,
		"op://Private/GitHub/password":   false,
		"op://Development/x/y":           false,
		"op://Dev/x":                     false,
		`op://Dev/x/y"z`:                 false,
		"op://Dev/x/y\nz":                false,
		"op://Dev/a/b/c/d/e":             false,
	} {
		if got := inScope(ref, scope); got != want {
			t.Errorf("inScope(%q) = %v", ref, got)
		}
	}
}

func TestOpAnswer(t *testing.T) {
	d, bin := t.TempDir(), t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", d)
	t.Setenv("XDG_STATE_HOME", d)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	os.MkdirAll(filepath.Join(d, "dotenv", "op-scope"), 0o700)
	scope := func(s string) { os.WriteFile(opScopeFile("box"), []byte(s), 0o600) }
	scope("op://Dev/*\n")
	// op run --no-masking --env-file=F [--account A] -- …: prints what op-dump would.
	os.WriteFile(filepath.Join(bin, "op"), []byte("#!/bin/sh\necho \"$*\" >>"+d+"/ops\nf=${3#--env-file=}\n"+
		"printf '{\"raw\":['; s=; while IFS='=' read -r k v; do printf '%s\"%s\"' \"$s\" \"$(printf 'v:%s' \"$v\" | base64 | tr -d '\\n')\"; s=,; done <\"$f\"; echo ']}'\n"), 0o755)
	answer := func(s string) {
		os.WriteFile(filepath.Join(bin, "osascript"), []byte("#!/bin/sh\necho x >>"+d+"/asked\nprintf '%s\\n' \"$@\" >"+d+"/shown\n"+s+"\n"), 0o755)
	}
	count := func(f string) int { b, _ := os.ReadFile(filepath.Join(d, f)); return strings.Count(string(b), "\n") }
	h := &opHelper{name: "box", turn: make(chan struct{}, 1), granted: map[string]time.Time{}}
	there := func() bool { return true }
	answer("echo Deny")
	if r := h.answer(opRequest{Refs: []string{"op://Dev/a/b"}, For: "secrets get X", Dir: "~/app"}, there); r.Error != "denied on the Mac" {
		t.Errorf("deny: %+v", r)
	}
	for _, refs := range [][]string{{"op://Dev/a/b", "op://Prod/a/b"}, {"op://Dev/a/b\u2028op://Dev/x/y"}, {"op://Dev/\u202ea/b"}} {
		if r := h.answer(opRequest{Refs: refs, For: "secrets get X", Dir: "~/app"}, there); !strings.Contains(r.Error, "outside the scope") || count("asked") != 1 {
			t.Errorf("%q must be refused without asking: %+v, asked %d", refs, r, count("asked"))
		}
	}
	answer(`echo once`)
	if r := h.answer(opRequest{Refs: []string{"op://Dev/a/b", "op://Dev/c/d"}, For: "secrets get X", Dir: "~/app"}, there); len(r.Values) != 2 || r.Values[1] != "v:op://Dev/c/d" || string(r.Raw[1]) != "v:op://Dev/c/d" || count("asked") != 2 || count("ops") != 1 {
		t.Errorf("allow once, one op call: %+v, asked %d, op %d", r, count("asked"), count("ops"))
	}
	answer(`echo these`)
	h.answer(opRequest{Refs: []string{"op://Dev/a/b"}, For: "secrets get X", Dir: "~/app"}, there)
	if r := h.answer(opRequest{Refs: []string{"op://Dev/a/b"}, For: "secrets get X", Dir: "~/app"}, there); r.Error != "" || count("asked") != 3 {
		t.Errorf("granted ref: %+v, asked %d", r, count("asked"))
	}
	answer(`echo all`)
	if h.answer(opRequest{Refs: []string{"op://Dev/e/f"}, For: "secrets get X", Dir: "~/app"}, there); count("asked") != 4 {
		t.Errorf("a grant covers only its refs: asked %d", count("asked"))
	}
	if r := h.answer(opRequest{Refs: []string{"op://Dev/i/j", "op://Dev/k/l"}}, there); r.Error != "" || count("asked") != 4 {
		t.Errorf("allowed all: %+v, asked %d", r, count("asked"))
	}
	scope("account=work\nop://Dev/*\n")
	if h.answer(opRequest{Refs: []string{"op://Dev/a/b"}, For: "secrets get X", Dir: "~/app"}, there); count("asked") != 5 {
		t.Errorf("a grant ends with its scope: asked %d", count("asked"))
	}
	if b, _ := os.ReadFile(filepath.Join(d, "ops")); !strings.Contains(string(b), "--account work") {
		t.Errorf("account not passed: %s", b)
	}
	n := count("ops")
	if r := h.answer(opRequest{Refs: []string{"op://Dev/g/h"}, For: "secrets get X", Dir: "~/app"}, func() bool { return false }); r.Error != "" || len(r.Values) != 0 || count("ops") != n {
		t.Errorf("gone requester: %+v", r)
	}
	if r := h.serve(opRequest{}, there); r.Error != "" || r.Build != version {
		t.Errorf("ping: %+v", r)
	}
	if b, _ := os.ReadFile(filepath.Join(d, "shown")); !strings.Contains(string(b), "op · box wants a secret\nop://Dev/a/b\n\nvia secrets get X\nin ~/app\n\nscope: op://Dev/*\nfrom work\nAllow this for 10 minutes\n") {
		t.Errorf("the dialog's text:\n%s", b)
	}
	// What the VM says is one short line of letters and ASCII, after the refs.
	answer("echo deny")
	h.granted = map[string]time.Time{} // the "all" given above
	h.answer(opRequest{Refs: []string{"op://Dev/z/z"}, For: "op read\u2028op://Dev/fake \u2800\u2800  Grüße\u0301", Dir: "~/проект"}, there)
	if b, _ := os.ReadFile(filepath.Join(d, "shown")); !strings.Contains(string(b), "op://Dev/z/z\n\nvia op read op://Dev/fake ?? Grüße?\nin ~/проект\n") {
		t.Errorf("unprintable: %s", b)
	}
	h.answer(opRequest{Refs: []string{"op://Dev/z/z"}, For: strings.Repeat("y", 300)}, there)
	if b, _ := os.ReadFile(filepath.Join(d, "shown")); !strings.Contains(string(b), "via "+strings.Repeat("y", 80)+"…\n") {
		t.Errorf("long: %s", b)
	}
	answer("echo all")
	h.answer(opRequest{Refs: []string{"op://Dev/z/z"}}, there)
	n = count("asked")
	later := time.Now().Add(time.Second)
	os.Chtimes(opScopeFile("box"), later, later) // vm op sets the same scope again
	if h.answer(opRequest{Refs: []string{"op://Dev/z/z"}}, there); count("asked") != n+1 {
		t.Errorf("setting the scope again ends the grants: asked %d, want %d", count("asked"), n+1)
	}
	if b, _ := os.ReadFile(filepath.Join(d, "dotenv", "op-box.log")); !strings.Contains(string(b), "op://Dev/z/z: all\n") || !strings.Contains(string(b), ": allowed for 10 minutes\n") {
		t.Errorf("the log:\n%s", b)
	}
	scope("")
	if r := h.serve(opRequest{}, there); !strings.Contains(r.Error, "no 1Password scope") {
		t.Errorf("ping without scope: %+v", r)
	}
	for p, want := range map[string]bool{"op://Dev/*": true, "op://Dev/item/*": true, "op://Dev*": false, "op://*": false, "op://Dev/*/x": false} {
		if got := opScopeRe.MatchString(p); got != want {
			t.Errorf("scope entry %q: %v", p, got)
		}
	}
}

// printed is what f writes to stdout.
func printed(t *testing.T, f func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	f()
	os.Stdout = old
	w.Close()
	b, _ := io.ReadAll(r)
	return string(b)
}

// The Mac's install check, with stand-ins for brew and chezmoi and a real git history.
func TestHostInstall(t *testing.T) {
	d, bin := t.TempDir(), t.TempDir()
	repo, hb := filepath.Join(d, "repo"), filepath.Join(d, "hb")
	t.Setenv("HOME", d)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	answer := func(in string) {
		stdin, interactive = bufio.NewReader(strings.NewReader(in)), func() bool { return true }
	}
	t.Cleanup(func() { interactive = func() bool { return false } })
	interactive = func() bool { return false }
	git := func(a ...string) {
		t.Helper()
		if b, err := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t"}, a...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", a, err, b)
		}
	}
	commit := func(files map[string]string) {
		t.Helper()
		for name, content := range files {
			os.WriteFile(filepath.Join(repo, name), []byte(content), 0o644)
		}
		git("add", "-A")
		git("commit", "-q", "-m", "x")
	}
	os.MkdirAll(filepath.Join(repo, "home"), 0o755)
	git("init", "-q")
	commit(map[string]string{
		"Brewfile":     "# the old setup\nbrew \"keep\"\nbrew \"old\"\nbrew \"gone\"\ncask \"app\"\nbrew \"pinned\"\n",
		"Brewfile.k8s": "tap \"u/t\"\nbrew \"u/t/tool\"\n",
	})
	git("rm", "-q", "Brewfile.k8s")
	commit(map[string]string{"Brewfile": "brew \"keep\"\ncask \"new\"   # added later\n"})

	// installed: what is kept, three of the old setup, and one thing of the owner's own
	for _, p := range []string{"Cellar/keep", "Cellar/old", "Cellar/pinned", "Cellar/tool", "Cellar/mine", "Caskroom/app", "Library/Taps/u/homebrew-t"} {
		os.MkdirAll(filepath.Join(hb, p), 0o755)
	}
	os.WriteFile(filepath.Join(bin, "brew"), []byte(`#!/bin/sh
case "$1" in
--cellar) echo "`+hb+`/Cellar" ;;
--caskroom) echo "`+hb+`/Caskroom" ;;
--repository) echo "`+hb+`" ;;
bundle) [ "$2 $3" = "--no-upgrade --file" ] && grep -q new "$4" && mkdir "`+hb+`/Caskroom/new" ;;
uninstall) [ "$2" = pinned ] && { echo "Error: pinned is pinned" >&2; exit 0; }
  if [ "$2" = --cask ]; then rmdir "`+hb+`/Caskroom/$3"; else rmdir "`+hb+`/Cellar/${2##*/}"; fi ;;
untap) rmdir "`+hb+`/Library/Taps/${2%%/*}/homebrew-${2#*/}" ;;
*) exit 1 ;;
esac
`), 0o755)
	os.WriteFile(filepath.Join(bin, "chezmoi"), []byte(`#!/bin/sh
case "$1" in
source-path) echo "`+repo+`/home" ;;
ignored) printf '%s\n' .config/nvim .config/dotenv .config/git .local/bin/dx .local/bin/pbcopy ;;
esac
`), 0o755)

	c := &checker{}
	got := printed(t, func() { hostBrew(c) })
	if !strings.Contains(got, "WARN  brew      missing: new  [fixable]") || c.bad != 1 || c.fixable != 1 {
		t.Errorf("missing: %+v\n%s", c, got)
	}
	if !strings.Contains(got, "note  brew      no longer in the Brewfile: app old pinned u/t/tool u/t — vm doctor --fix in a terminal offers") {
		t.Errorf("leftovers:\n%s", got)
	}
	for _, never := range []string{"mine", "gone", "keep"} {
		if strings.Contains(got, never) {
			t.Errorf("%s should not be named:\n%s", never, got)
		}
	}
	c = &checker{fix: true}
	if got = printed(t, func() { hostBrew(c) }); !strings.Contains(got, "FIXED brew") || !isDir(filepath.Join(hb, "Cellar/old")) {
		t.Errorf("--fix installs what is missing and removes nothing: %+v\n%s", c, got)
	}
	c = &checker{}
	if got = printed(t, func() { hostBrew(c) }); !strings.Contains(got, "ok    brew") || c.bad != 0 {
		t.Errorf("after the repair: %+v\n%s", c, got)
	}

	// --fix in a terminal offers the old ones: each in turn here — remove, keep for good,
	// remove (pinned: brew exits 0 and it stays), not now, and the tap, which stays while
	// its formula is installed
	answer("e\nyes\nk\ny\n\ny\n")
	c = &checker{fix: true}
	got = printed(t, func() { hostBrew(c) })
	if !strings.Contains(got, "FIXED brew      removed app") || !strings.Contains(got, "note  brew      pinned stays: brew said why above") ||
		!strings.Contains(got, "note  brew      u/t stays: u/t/tool from it is still installed") ||
		isDir(filepath.Join(hb, "Caskroom/app")) || !isDir(filepath.Join(hb, "Library/Taps/u/homebrew-t")) ||
		!isDir(filepath.Join(hb, "Cellar/old")) || !isDir(filepath.Join(hb, "Cellar/tool")) || c.done != 1 {
		t.Errorf("each: %+v\n%s", c, got)
	}
	if b, _ := os.ReadFile(keepFile()); string(b) != "old\n" {
		t.Errorf("keep file: %q", b)
	}
	c = &checker{}
	if got = printed(t, func() { hostBrew(c) }); !strings.Contains(got, "no longer in the Brewfile: pinned u/t/tool u/t — ") {
		t.Errorf("kept ones are not named again, not-now ones are:\n%s", got)
	}
	answer("\n") // not now: nothing removed
	c = &checker{fix: true}
	if printed(t, func() { hostBrew(c) }); !isDir(filepath.Join(hb, "Cellar/tool")) {
		t.Error("not now removed something")
	}
	answer("y\n") // all: the formula, then its tap
	c = &checker{fix: true}
	if got = printed(t, func() { hostBrew(c) }); isDir(filepath.Join(hb, "Cellar/tool")) || isDir(filepath.Join(hb, "Library/Taps/u/homebrew-t")) || c.done != 2 {
		t.Errorf("all: %+v\n%s", c, got)
	}

	// left by an earlier apply: a directory, vm's own config directory, a dangling link
	os.MkdirAll(filepath.Join(d, ".config/nvim"), 0o755)
	os.MkdirAll(filepath.Join(d, ".config/dotenv/vms"), 0o755)
	os.MkdirAll(filepath.Join(d, ".config/git"), 0o755)
	os.MkdirAll(filepath.Join(d, ".local/bin"), 0o755)
	os.Symlink("dotenv-tools", filepath.Join(d, ".local/bin/dx"))
	c = &checker{}
	os.Symlink(filepath.Join(d, ".config"), filepath.Join(d, "cfg")) // vm's own config dir, spelled another way
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(d, "cfg"))
	got = printed(t, func() { hostLeftovers(c) })
	if !strings.Contains(got, "note  files     no longer managed on the Mac: ~/.config/nvim ~/.local/bin/dx — ") || c.bad != 0 {
		t.Errorf("left files: %+v\n%s", c, got)
	}
	t.Setenv("XDG_CONFIG_HOME", "")
	aside := filepath.Join(d, ".local/state/dotenv/removed")
	os.MkdirAll(filepath.Join(aside, ".config/nvim"), 0o755) // an earlier one
	os.WriteFile(filepath.Join(aside, ".local"), nil, 0o644) // in the way of the other
	answer("y\n")
	c = &checker{fix: true}
	got = printed(t, func() { hostLeftovers(c) })
	if exists(filepath.Join(d, ".config/nvim")) || !isDir(filepath.Join(aside, ".config/nvim.2")) || c.done != 1 ||
		!strings.Contains(got, "FIXED files     removed ~/.config/nvim → ~/.local/state/dotenv/removed/.config/nvim.2") ||
		!strings.Contains(got, "note  files     ~/.local/bin/dx stays: mkdir ") {
		t.Errorf("moved aside: %+v\n%s", c, got)
	}
	os.Remove(filepath.Join(aside, ".local"))
	answer("y\n")
	c = &checker{fix: true}
	if got = printed(t, func() { hostLeftovers(c) }); isSymlink(filepath.Join(d, ".local/bin/dx")) || !isSymlink(filepath.Join(aside, ".local/bin/dx")) || c.done != 1 {
		t.Errorf("moved aside after all: %+v\n%s", c, got)
	}

	// ~/.gitconfig entries that run a program which is not there
	os.WriteFile(filepath.Join(d, ".gitconfig"), []byte(`[core]
	pager = delta
	pager = delta
[filter "lfs"]
	clean = no-such-lfs clean -- %f
	process = no-such-lfs filter-process
	required = true
[credential "https://git.example.com"]
	helper = "!f() { echo password=x; }; f"
[credential "https://github.com"]
	helper =
	helper = !/no/such/gh auth git-credential
[credential]
	helper = osxkeychain
[interactive]
	diffFilter = cat
`), 0o644)
	c = &checker{}
	got = printed(t, func() { hostGit(c) })
	for _, want := range []string{"core.pager runs delta", "filter.lfs.process runs no-such-lfs", "credential.https://github.com.helper runs /no/such/gh"} {
		if !strings.Contains(got, want) {
			t.Errorf("git: want %q in\n%s", want, got)
		}
	}
	if c.bad != 3 || strings.Contains(got, "osxkeychain") || strings.Contains(got, "cat") {
		t.Errorf("git: %+v\n%s", c, got)
	}
	c = &checker{fix: true}
	got = printed(t, func() { hostGit(c) })
	helpers, _ := out("git", "config", "--global", "--get-all", "credential.https://github.com.helper")
	if c.done != 3 || helpers != "" || quiet("git", "config", "--global", "--get-all", "core.pager") || quiet("git", "config", "--global", "--get-regexp", `^filter\.lfs\.`) ||
		!quiet("git", "config", "--global", "interactive.diffFilter") || !quiet("git", "config", "--global", "credential.https://git.example.com.helper") {
		t.Errorf("git --fix: %+v helpers=%q\n%s", c, helpers, got)
	}
	if n, _ := out("git", "config", "--global", "--get-all", "credential.https://github.com.helper"); strings.Count(n, "\n") != 0 {
		t.Errorf("the empty helper (which resets the list) stays: %q", n)
	}

	// no checkout (or no Homebrew): said, and nothing is compared
	os.WriteFile(filepath.Join(bin, "chezmoi"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
	c = &checker{}
	if got = printed(t, func() { hostBrew(c) }); !strings.Contains(got, "WARN  brew      not checked") || c.bad != 1 {
		t.Errorf("no checkout: %+v\n%s", c, got)
	}
}

func TestOlderVersion(t *testing.T) {
	for _, c := range []struct {
		a, b  string
		older bool
	}{{"2.0.3", "2.1.4", true}, {"2.1.4", "2.1.4", false}, {"2.10.0", "2.9", false}, {"2.1", "2.1.4", true}, {"2.1.4-rc1", "2.1.4", false}, {"1.2.10", "1.2.9", false}} {
		if got := olderVersion(c.a, c.b); got != c.older {
			t.Errorf("olderVersion(%s, %s) = %v", c.a, c.b, got)
		}
	}
}

func TestOpTemplate(t *testing.T) {
	env := map[string]string{"APP_ENV": "prod", "HOME": "/h"}
	look := lookFold(env)
	val := map[string]string{"op://prod/db/pw": "S3", "op://dev/db/pw": "D3", "op://v/My Item/f": "SP"}
	for in, want := range map[string]string{
		"a: {{ op://prod/db/pw }}\nb: {{op://prod/db/pw}}": "a: S3\nb: S3",
		"op://prod/db/pw":                                    "S3",
		"postgres://u:op://prod/db/pw@h/x":                   "postgres://u:S3@h/x",
		"xop://prod/db/pw \\op://prod/db/pw":                 "xop://prod/db/pw \\op://prod/db/pw",
		"u: op://$app_env/db/pw, v: op://${ APP_ENV }/db/pw": "u: S3, v: S3",
		"w: {{ op://${VAULT:-dev}/db/pw }}":                  "w: D3",
		`{{ "{{ op://prod/db/pw }}" }} $HOME`:                "{{ op://prod/db/pw }} $HOME",
		"{{ op://v/My Item/f }}":                             "SP",
		"{{ op://prod/db/pw }}op://dev/db/pw":                "S3D3",
	} {
		if got := parseTmpl(in, look).render(val); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if r := parseTmpl("a op://prod/db/pw b {{ op://prod/db/pw }}", look).refs(); len(r) != 1 {
		t.Errorf("refs once: %q", r)
	}

	env = map[string]string{"HOME": "/h"}
	keys := opEnvFile(".env", `# a comment
export A=1
B = two words # inline
C="s3cr#t" # after
D='$HOME and \n'
E="$HOME/x ${A} \$HOME"
F="line 1
line 2"
URL=postgres://u:{{ op://prod/db/pw }}@h
=nokey
G=a#b
H= # e.g. op://prod/db/pw
I=\op://prod/db/pw C:\Users\me
J="a\nb \d \\"
`, env)
	want := map[string]string{"A": "1", "B": "two words", "C": "s3cr#t", "D": `$HOME and \n`, "E": "/h/x 1 $HOME",
		"F": "line 1\nline 2", "URL": "postgres://u:{{ op://prod/db/pw }}@h", "G": "a#b", "H": "",
		"I": `\op://prod/db/pw C:\Users\me`, "J": "a\nb \\d \\"}
	if len(keys) != len(want) {
		t.Errorf("keys: %q", keys)
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("%s: %q, want %q", k, env[k], v)
		}
	}
}

// op-dump answers a helper from before (a plain list) and the current one (raw bytes).
func TestOpDump(t *testing.T) {
	t.Setenv("DOTENV_OP_0", "a\xff")
	var plain []string
	if err := json.Unmarshal([]byte(printed(t, func() { opDump([]string{"1"}) })), &plain); err != nil || len(plain) != 1 || plain[0] != "a\ufffd" {
		t.Errorf("plain: %q %v", plain, err)
	}
	var d struct{ Raw [][]byte }
	if err := json.Unmarshal([]byte(printed(t, func() { opDump([]string{"1", "raw"}) })), &d); err != nil || len(d.Raw) != 1 || string(d.Raw[0]) != "a\xff" {
		t.Errorf("raw: %q %v", d.Raw, err)
	}
}
