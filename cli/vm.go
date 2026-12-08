package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const vmUsage = `vm — purpose-built Lima VMs from this dotfiles repo. Runs on the HOST (the Mac).

  vm new scratch                        throwaway box: shell only, fastest build
  vm new work --profile devlite         + neovim/LazyVim, lazygit, node, devcontainer
  vm new hsg  --profile vpn             + openconnect/cisco-vpn
  vm new lab  --profile k8s,vpn         profiles combine (also: --profile k8s --profile vpn)
  vm new work --mount ~/code --mount ~/notes:ro     share just these dirs
  vm new box  --profile ai              + claude code & codex CLIs — ISOLATED, see below
  vm new box  --profile ai,op --op-token op://Private/box-sa/credential
  vm new big  --profile full --cpus 8 --memory 16 --disk 120 --autostart

  vm ls | vm shell <name> [cmd…] | vm ssh <name> [-t] [cmd…] | vm start|stop|rm <name>
  vm resize work --cpus 8 --memory 16   change a VM after the fact (disk can only grow)
  vm rebuild work [new-options…]        delete + recreate with the options it was made with
  vm autostart work [on|off]            start the VM when you log in to the Mac
  vm update [name…|--all] [--system] [--clean]   pull dotfiles + apply; apt upgrade; free disk
  vm doctor [name…|--all]               disk, pending updates, restart-needed, logins, signing

  vm proxy hsg [port]                   SOCKS5 on :1080 — browse via that VM's VPN
  vm proxy open hsg [url]               …and a Chrome window that uses it (own profile)
  vm proxy autostart hsg [port]         keep it up: at login, and re-checked every minute
  vm proxy ensure hsg | status | stop [name] | autostart off hsg | hsg --foreground

Profiles: min | devlite | dev | k8s | vpn | ai | docker | op | full. Everything except
min and op implies devlite. --features names features directly.

Size follows the profile (core 2 cpu/2 GiB/20 GiB … ai 4/8/60, docker 4/8/80), capped
to this Mac; --cpus/--memory/--disk win.

Your home directory is NOT shared. Share directories explicitly with --mount, writable
unless you say :ro; the ones you always want go in ~/.config/dotenv/vm-mounts.

Logins (atuin, gh, op…) live in a small host directory so they survive a rebuild:
  --logins shared   one store for every such VM: log in once, anywhere   (the default)
  --logins own      a store only THIS VM sees: survives its rebuild, shared with no one
  --logins none     nothing leaves the VM                  (--persist DIR picks a path)
A VM with the ai feature is ISOLATED by default: --logins own, and the Mac's SSH agent
is NOT forwarded into it — an agent gets its own gh token, its own 1Password service
account and its own signing key, never yours. --logins shared and --forward-agent opt
back in, one at a time.
`

// ---- features and sizes ----------------------------------------------------------

// Order matters: canonical() emits in this order, so two equivalent invocations freeze
// the same DOTENV_FEATURES. Keep in sync with home/.chezmoi.toml.tmpl.
var knownFeatures = []string{"core", "devlite", "dev", "k8s", "vpn", "ai", "docker", "op"}

var profiles = map[string][]string{
	"min": {"core"}, "core": {"core"},
	"devlite": {"core", "devlite"}, "lite": {"core", "devlite"},
	"dev": {"core", "devlite", "dev"},
	"k8s": {"core", "devlite", "k8s"},
	"vpn": {"core", "devlite", "vpn"},
	// ai brings devlite with it: both CLIs install through npm, which devlite provides.
	"ai":     {"core", "devlite", "ai"},
	"docker": {"core", "devlite", "dev", "docker"},
	// The 1Password CLI needs nothing from devlite, so `op` alone stays a small box.
	"op": {"core", "op"}, "secrets": {"core", "op"},
	"full": knownFeatures, "all": knownFeatures,
}

type vmSize struct{ cpus, mem, disk int }

// Lima's own default is 4 cpus / 4 GiB / 100 GiB for everything: too much for a
// shell-only scratch box, too little for one running an agent plus a toolchain. A VM
// gets the largest value in each column across its features. The disk is sparse (a
// ceiling, not an allocation) but can never shrink, which is why these start small.
var sizes = map[string]vmSize{
	"core": {2, 2, 20}, "op": {2, 2, 20},
	"devlite": {2, 4, 30}, "vpn": {2, 4, 30},
	"dev": {2, 4, 40}, "k8s": {2, 4, 40},
	"ai":     {4, 8, 60},
	"docker": {4, 8, 80},
}

type featureSet map[string]bool

func (f featureSet) add(name string) error {
	for _, k := range knownFeatures {
		if k == name {
			f[name] = true
			return nil
		}
	}
	return fmt.Errorf("unknown feature '%s' (%s)", name, strings.Join(knownFeatures, "|"))
}

func (f featureSet) addProfile(name string) error {
	feats, ok := profiles[name]
	if !ok {
		return fmt.Errorf("unknown profile '%s' (min|devlite|dev|k8s|vpn|ai|docker|op|full)", name)
	}
	for _, x := range feats {
		f[x] = true
	}
	return nil
}

func (f featureSet) canonical() string {
	var res []string
	for _, k := range knownFeatures {
		if f[k] {
			res = append(res, k)
		}
	}
	return strings.Join(res, ",")
}

// autoSize is the profile's size capped to the host: all its cores is fine (they are
// shared), but more than half its RAM starves the Mac once the guest fills its cache.
func autoSize(f featureSet, hostCPUs, hostMemGiB int) vmSize {
	s := vmSize{1, 1, 10}
	for name := range f {
		r := sizes[name]
		s.cpus, s.mem, s.disk = max(s.cpus, r.cpus), max(s.mem, r.mem), max(s.disk, r.disk)
	}
	if hostCPUs > 0 {
		s.cpus = min(s.cpus, hostCPUs)
	}
	if hostMemGiB >= 2 {
		s.mem = min(s.mem, hostMemGiB/2)
	}
	return s
}

func hostMemGiB() int {
	if v, err := out("sysctl", "-n", "hw.memsize"); err == nil {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return int(n >> 30)
		}
	}
	return 0 // unknown: no cap
}

// ---- `vm new` options --------------------------------------------------------------

type newOpts struct {
	features                      featureSet
	mounts                        []string // raw --mount specs, in order
	noMounts                      bool
	logins                        string // shared | own | none | dir
	persist                       string // explicit --persist directory
	agent                         string // "", "on", "off"
	autostart                     bool
	opToken                       string
	cpus, memory, disk, repo, ref string
}

// splitList makes `--profile k8s,vpn`, `--profile "k8s, vpn"` and two flags all equal.
func splitList(s string) []string { return strings.Fields(strings.ReplaceAll(s, ",", " ")) }

func parseNew(args []string) (*newOpts, error) {
	o := &newOpts{features: featureSet{}}
	for i := 0; i < len(args); i++ {
		a := args[i]
		val := func() (string, error) {
			if i+1 >= len(args) || args[i+1] == "" {
				return "", fmt.Errorf("%s needs a value", a)
			}
			i++
			return args[i], nil
		}
		var v string
		var err error
		switch a {
		case "--profile", "-p":
			if v, err = val(); err == nil {
				for _, p := range splitList(v) {
					if err = o.features.addProfile(p); err != nil {
						break
					}
				}
			}
		case "--features", "-f":
			if v, err = val(); err == nil {
				for _, f := range splitList(v) {
					if err = o.features.add(f); err != nil {
						break
					}
				}
			}
		case "--mount", "-m": // paths can contain commas, so this does NOT split
			if v, err = val(); err == nil {
				o.mounts = append(o.mounts, v)
			}
		case "--no-mounts":
			o.noMounts = true
		case "--logins":
			if v, err = val(); err == nil {
				if v != "shared" && v != "own" && v != "none" {
					err = fmt.Errorf("--logins: '%s' is not shared|own|none", v)
				}
				o.logins = v
			}
		case "--persist":
			if v, err = val(); err == nil {
				o.persist, o.logins = v, "dir"
			}
		case "--no-persist":
			o.logins = "none"
		case "--forward-agent":
			o.agent = "on"
		case "--no-forward-agent":
			o.agent = "off"
		case "--autostart":
			o.autostart = true
		case "--op-token":
			if v, err = val(); err == nil {
				// A reference only: the arguments are recorded for `vm rebuild`, and a
				// literal token must never end up in that file or on argv.
				if !strings.HasPrefix(v, "op://") {
					err = fmt.Errorf("--op-token takes a REFERENCE (op://vault/item/field), not the token itself")
				}
				o.opToken = v
			}
		case "--cpus":
			o.cpus, err = val()
		case "--memory":
			o.memory, err = val()
		case "--disk":
			o.disk, err = val()
		case "--repo":
			o.repo, err = val()
		case "--ref":
			o.ref, err = val()
		default:
			err = fmt.Errorf("unknown option '%s'", a)
		}
		if err != nil {
			return nil, err
		}
	}
	if len(o.features) == 0 {
		o.features["core"] = true // no flags at all -> the cheapest useful box
	}
	// An agent box is isolated unless told otherwise. What the two halves protect:
	//  - its own login store, so the gh token / 1Password service account an agent can
	//    read are ones minted for THAT box, and revoking them touches nothing else;
	//  - no forwarded SSH agent, because that hands the guest every key in the Mac's
	//    1Password agent: push to any repo you can push to, sign as you.
	isolated := o.features["ai"]
	if o.logins == "" {
		o.logins = map[bool]string{true: "own", false: "shared"}[isolated]
	}
	if o.agent == "" {
		o.agent = map[bool]string{true: "off", false: "on"}[isolated]
	}
	return o, nil
}

// normMount turns a "<dir>[:ro|:r|:w]" spec into limactl's "<abs path>[:w]" form.
// Lima wants an absolute host path; a bare `code` would otherwise be mounted as
// something else entirely depending on its cwd.
func normMount(spec, cwd, homeDir string) string {
	writable := true
	switch {
	case strings.HasSuffix(spec, ":ro"):
		spec, writable = strings.TrimSuffix(spec, ":ro"), false
	case strings.HasSuffix(spec, ":r"):
		spec, writable = strings.TrimSuffix(spec, ":r"), false
	case strings.HasSuffix(spec, ":w"):
		spec = strings.TrimSuffix(spec, ":w")
	}
	if spec == "" {
		return ""
	}
	switch {
	case spec == "~":
		spec = homeDir
	case strings.HasPrefix(spec, "~/"):
		spec = filepath.Join(homeDir, spec[2:])
	case !filepath.IsAbs(spec):
		spec = filepath.Join(cwd, spec)
	}
	spec = filepath.Clean(spec)
	if writable {
		return spec + ":w"
	}
	return spec
}

// addMount appends a normalised mount unless that location is already there (limactl
// rejects duplicates). It dies on a missing directory: Lima would only fail the mount
// at boot, leaving a VM that starts and then has no such directory.
func addMount(mounts []string, spec string) []string {
	cwd, _ := os.Getwd()
	m := normMount(spec, cwd, home())
	if m == "" {
		return mounts
	}
	path := strings.TrimSuffix(m, ":w")
	if !isDir(path) {
		die("--mount: no such directory '%s'", spec)
	}
	for _, e := range mounts {
		if strings.TrimSuffix(e, ":w") == path {
			return mounts
		}
	}
	return append(mounts, m)
}

// ---- paths and instances -----------------------------------------------------------

func limaDir() string {
	if v := os.Getenv("LIMA_HOME"); v != "" {
		return v
	}
	return filepath.Join(home(), ".lima")
}
func vmSSHConfig(name string) string { return filepath.Join(limaDir(), name, "ssh.config") }
func sharedStore() string            { return filepath.Join(dataDir(), "vm-logins") }

// A sibling of the shared store, never inside it: the mount is the boundary, and a
// directory under vm-logins/ would be readable from every VM that mounts that.
func ownStore(name string) string   { return filepath.Join(dataDir(), "vm-logins.d", name) }
func recordFile(name string) string { return filepath.Join(configDir(), "vms", name) }

// vmStatuses maps instance name -> Lima status ("Running", "Stopped", …).
func vmStatuses() map[string]string {
	res := map[string]string{}
	s, _ := out("limactl", "list", "--format", "{{.Name}} {{.Status}}")
	for _, l := range strings.Split(s, "\n") {
		if f := strings.Fields(l); len(f) == 2 {
			res[f[0]] = f[1]
		}
	}
	return res
}

// guestRun runs a command in the guest over Lima's own ssh config — the route `vm ssh`
// takes, and unlike `limactl shell` it does not try to cd into the host's cwd first.
// A pty only when we have one ourselves, so piped output stays free of CRs.
func guestRun(name, cmd string) error {
	t := "-T"
	if isTTY(os.Stdin) && isTTY(os.Stdout) {
		t = "-t"
	}
	return run("ssh", "-F", vmSSHConfig(name), t, "-o", "LogLevel=ERROR", "lima-"+name, cmd)
}

// pickVMs expands "[name…|--all]" into the RUNNING instances among them, returning the
// remaining flags separately. A stopped VM is skipped with a note, not started.
func pickVMs(args []string) (names, flags []string) {
	st := vmStatuses()
	all := false
	for _, a := range args {
		switch {
		case a == "--all" || a == "-a":
			all = true
		case strings.HasPrefix(a, "-"):
			flags = append(flags, a)
		case st[a] == "":
			die("no such VM '%s' (vm ls)", a)
		case st[a] != "Running":
			warn("'%s' is %s — skipped (vm start %s)", a, st[a], a)
		default:
			names = append(names, a)
		}
	}
	if all {
		names = nil
		for n, s := range st {
			if s == "Running" {
				names = append(names, n)
			}
		}
		sortStrings(names)
	}
	return
}

// Lima >= 2.2 has `autostart enable|disable`; before that the same thing was spelled
// `start-at-login --enabled=…`, which 2.2 deprecates. Both install a LaunchAgent.
func setAutostart(name string, on bool) error {
	if quiet("limactl", "autostart", "--help") {
		return run("limactl", "autostart", map[bool]string{true: "enable", false: "disable"}[on], name)
	}
	return run("limactl", "start-at-login", fmt.Sprintf("--enabled=%t", on), name)
}

// ---- commands ------------------------------------------------------------------------

func vmMain(args []string) {
	if isHelp(args) {
		fmt.Print(vmUsage)
		return
	}
	if !have("limactl") {
		die("limactl not found — install Lima on the host (brew install lima)")
	}
	cmd, args := args[0], args[1:]
	needName := func(usage string) string {
		if len(args) == 0 || strings.HasPrefix(args[0], "-") {
			die("usage: %s", usage)
		}
		return args[0]
	}
	switch cmd {
	case "new", "create":
		name := needName("vm new <name> [options]")
		vmNew(name, args[1:])
	case "rebuild":
		name := needName("vm rebuild <name> [-y] [extra 'vm new' options…]")
		vmRebuild(name, args[1:])
	case "resize":
		name := needName("vm resize <name> [--cpus N] [--memory GiB] [--disk GiB]")
		vmResize(name, args[1:])
	case "autostart":
		name := needName("vm autostart <name> [on|off]")
		mode := "on"
		if len(args) > 1 {
			mode = args[1]
		}
		if mode != "on" && mode != "off" {
			die("usage: vm autostart <name> [on|off]")
		}
		if vmStatuses()[name] == "" {
			die("no such VM '%s' (vm ls)", name)
		}
		if err := setAutostart(name, mode == "on"); err != nil {
			die("could not change autostart for '%s'", name)
		}
		fmt.Printf("==> vm: '%s' autostart %s\n", name, mode)
	case "update":
		vmUpdate(args)
	case "doctor":
		vmDoctor(args)
	case "ls", "list":
		execReplace(nil, "limactl", append([]string{"list"}, args...)...)
	case "shell", "sh":
		needName("vm shell <name> [command…]")
		execReplace(nil, "limactl", append([]string{"shell"}, args...)...)
	case "start":
		needName("vm start <name>")
		execReplace(nil, "limactl", append([]string{"start"}, args...)...)
	case "stop":
		needName("vm stop <name>")
		execReplace(nil, "limactl", append([]string{"stop"}, args...)...)
	case "rm", "delete":
		if len(args) == 0 {
			die("usage: vm rm <name>")
		}
		vmRemove(args)
	case "ssh":
		name := needName("vm ssh <name> [-t] [command…]")
		vmSSH(name, args[1:])
	case "proxy":
		vmProxy(args)
	default:
		die("unknown command '%s' (try: vm --help)", cmd)
	}
}

// seedGitIdentity copies this machine's git identity into the login store, once.
// Nothing else ever put one in a VM, so the first `git commit` in a fresh box died with
// "Author identity unknown". A separate fragment rather than the whole ~/.gitconfig,
// because that file points commit signing at /Applications/1Password.app.
func seedGitIdentity(store string) {
	ident := filepath.Join(store, ".config/git/identity")
	if exists(ident) || !have("git") {
		return
	}
	// --includes, because given --global git reads that file ALONE and skips its
	// includes — and this repo keeps the identity in an included fragment.
	name, _ := out("git", "config", "--global", "--includes", "user.name")
	email, _ := out("git", "config", "--global", "--includes", "user.email")
	if name == "" && email == "" {
		warn("no git identity on this machine — VMs will need 'git config --global user.email …'")
		return
	}
	b := "# Seeded by 'vm new' from the host's git identity, and kept in the login store.\n" +
		"# Edit here to change it for every VM on this store.\n[user]\n"
	if name != "" {
		b += "\tname = " + name + "\n"
	}
	if email != "" {
		b += "\temail = " + email + "\n"
	}
	if err := writeFileAtomic(ident, []byte(b), 0o644); err != nil {
		warn("could not write %s: %v", ident, err)
		return
	}
	fmt.Printf("    git identity: %s <%s> (from this machine)\n", name, email)
}

func vmNew(name string, args []string) {
	if strings.ContainsAny(name, "/ ") || strings.HasPrefix(name, ".") {
		die("'%s' is not a usable VM name", name)
	}
	o, err := parseNew(args)
	if err != nil {
		die("%v", err)
	}
	features := o.features.canonical()

	var mounts []string
	for _, m := range o.mounts {
		mounts = addMount(mounts, m)
	}
	// Mounts you always want: "<dir>[:ro]" per line, blank lines and # comments ignored.
	if !o.noMounts {
		if b, err := os.ReadFile(filepath.Join(configDir(), "vm-mounts")); err == nil {
			for _, l := range lines(string(b)) {
				mounts = addMount(mounts, l)
			}
		}
	}

	var store string
	switch o.logins {
	case "shared":
		store = sharedStore()
	case "own":
		store = ownStore(name)
	case "dir":
		cwd, _ := os.Getwd()
		store = strings.TrimSuffix(normMount(o.persist, cwd, home()), ":w")
	}
	fmt.Printf("==> vm: creating '%s' (features: %s)\n", name, features)
	if store != "" {
		// 0700: it ends up holding session tokens and API keys.
		if err := os.MkdirAll(store, 0o700); err != nil {
			die("could not create %s: %v", store, err)
		}
		_ = os.Chmod(store, 0o700)
		mounts = addMount(mounts, store+":w")
		seedGitIdentity(store)
	}

	// The service-account token for this box, fetched by the Mac's own (Touch ID) op and
	// dropped where `secrets` in the guest reads it. It lives in 1Password and in the
	// VM's store, and nowhere in between: not on argv, not in the record.
	if o.opToken != "" {
		if store == "" {
			die("--op-token needs a login store to put the token in (not --logins none)")
		}
		if !have("op") {
			die("--op-token: no 1Password CLI on this machine (brew install --cask 1password-cli)")
		}
		tok, err := out("op", "read", o.opToken)
		if err != nil || tok == "" {
			die("--op-token: could not read %s", o.opToken)
		}
		f := filepath.Join(store, ".config/dotenv/op-service-account-token")
		if err := writeFileAtomic(f, []byte(tok+"\n"), 0o600); err != nil {
			die("--op-token: %v", err)
		}
	}

	size := autoSize(o.features, runtime.NumCPU(), hostMemGiB())
	pick := func(flag string, auto int) string {
		if flag != "" {
			return flag
		}
		return strconv.Itoa(auto)
	}
	cpus, memory, disk := pick(o.cpus, size.cpus), pick(o.memory, size.mem), pick(o.disk, size.disk)

	// --param is rejected outright for keys the template does not declare, so a typo
	// here fails loudly at create time rather than silently doing nothing.
	la := []string{"start", "--tty=false", "--name=" + name, "--param", "Features=" + features}
	if o.repo != "" {
		la = append(la, "--param", "Repo="+o.repo)
	}
	if o.ref != "" {
		la = append(la, "--param", "Ref="+o.ref)
	}
	if store != "" { // Lima keeps the host path inside the guest, so this is also the guest path
		la = append(la, "--param", "PersistDir="+store)
	}
	la = append(la, "--cpus="+cpus, "--memory="+memory, "--disk="+disk)
	if o.agent == "off" {
		// The template forwards the agent; a bool cannot be a param, so turn it off
		// with a yq edit of the instance config instead.
		la = append(la, "--set", ".ssh.forwardAgent = false")
	}
	for _, m := range mounts {
		la = append(la, "--mount", m)
	}
	template := os.Getenv("VM_TEMPLATE")
	if template == "" {
		template = "dotenv" // ~/.lima/_templates/dotenv.yaml
	}
	la = append(la, "template://"+template)

	fmt.Printf("    size:   %s cpus, %s GiB memory, %s GiB disk ('vm resize %s' changes it later)\n", cpus, memory, disk, name)
	if len(mounts) > 0 {
		fmt.Printf("    mounts: %s\n", strings.Join(mounts, " "))
	} else {
		fmt.Println("    mounts: none (home is not shared — use --mount or ~/.config/dotenv/vm-mounts)")
	}
	switch o.logins {
	case "shared":
		fmt.Printf("    logins: shared with every other shared-login VM (%s)\n", store)
	case "own":
		fmt.Printf("    logins: this VM only (%s)\n", store)
	case "dir":
		fmt.Printf("    logins: %s\n", store)
	default:
		fmt.Println("    logins: not kept — they die with the VM")
	}
	if o.agent == "on" {
		fmt.Println("    ssh agent: the Mac's is forwarded (push and signing use your keys)")
	} else {
		fmt.Println("    ssh agent: not forwarded — this VM gets a key of its own (git-signing)")
	}

	// The readiness probe in the template is what makes a failed bootstrap fail here.
	if err := run("limactl", la...); err != nil {
		die("limactl could not create '%s'", name)
	}

	// Kept verbatim for `vm rebuild`: one argument per line.
	if err := writeFileAtomic(recordFile(name), []byte(strings.Join(args, "\n")+"\n"), 0o644); err != nil {
		warn("could not record how '%s' was created — 'vm rebuild' will not know: %v", name, err)
	}
	if o.autostart {
		if err := setAutostart(name, true); err != nil {
			warn("could not enable autostart — try: vm autostart %s", name)
		}
	}
	// Commit signing, done from here rather than in provisioning because only an ssh
	// session carries the forwarded agent. With an agent it picks your GitHub key out
	// of it; without one it makes this VM a key of its own and prints the public half
	// to register. Never fatal: the VM is built either way.
	fmt.Println()
	if err := guestRun(name, `exec "$HOME/.local/bin/git-signing" setup`); err != nil {
		warn("commit signing not set up — run 'git-signing setup' in the VM")
	}
	fmt.Printf("\n==> vm: '%s' ready — enter it with: vm shell %s\n", name, name)
}

// vmRebuild deletes the VM and recreates it with the options it was created with. What
// survives is what was designed to: the login store and anything on a --mount.
func vmRebuild(name string, extra []string) {
	yes := false
	if len(extra) > 0 && (extra[0] == "-y" || extra[0] == "--yes") {
		yes, extra = true, extra[1:]
	}
	b, err := os.ReadFile(recordFile(name))
	if err != nil {
		die("no record of how '%s' was created — it predates 'vm rebuild'. Recreate it once by hand: vm rm %s && vm new %s …", name, name, name)
	}
	var args []string
	for _, l := range strings.Split(string(b), "\n") {
		if l != "" {
			args = append(args, l)
		}
	}
	// Later options win in `vm new`, so extras override the recorded ones — and are
	// recorded in turn, since new writes the record from what it was handed.
	args = append(args, extra...)
	if _, err := parseNew(args); err != nil {
		die("%v", err) // before anything is deleted
	}
	fmt.Printf("==> vm: rebuild '%s' as: vm new %s %s\n", name, name, strings.Join(args, " "))
	if !yes {
		if !isTTY(os.Stdin) {
			die("refusing to delete '%s' with no terminal to confirm on — pass -y", name)
		}
		fmt.Print("    this DELETES the VM's disk (its login store and --mount dirs are kept). Continue? [y/N] ")
		ans, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if a := strings.TrimSpace(ans); a != "y" && a != "Y" && a != "yes" {
			die("aborted")
		}
	}
	if vmStatuses()[name] != "" {
		_ = exec.Command("limactl", "autostart", "disable", name).Run() // `new` re-enables it if recorded
		if err := run("limactl", "delete", "--force", name); err != nil {
			die("could not delete '%s'", name)
		}
	}
	vmNew(name, args)
}

// vmResize: cpus/memory/disk are baked into the instance yaml, which Lima only lets you
// edit while the instance is stopped. Disk can only GROW.
func vmResize(name string, flags []string) {
	if len(flags) == 0 {
		die("nothing to change (--cpus / --memory / --disk)")
	}
	wasRunning := vmStatuses()[name] == "Running"
	if wasRunning {
		fmt.Printf("==> vm: stopping '%s' to resize it\n", name)
		if err := run("limactl", "stop", name); err != nil {
			die("could not stop '%s'", name)
		}
	}
	if err := run("limactl", append([]string{"edit", name, "--tty=false"}, flags...)...); err != nil {
		die("limactl would not apply that to '%s'", name)
	}
	if wasRunning {
		fmt.Printf("==> vm: restarting '%s'\n", name)
		if err := run("limactl", "start", name); err != nil {
			die("could not restart '%s'", name)
		}
	}
	fmt.Printf("==> vm: '%s' resized\n", name)
}

func vmRemove(args []string) {
	var names []string
	for _, a := range args {
		if a != "" && !strings.HasPrefix(a, "-") {
			names = append(names, a)
		}
	}
	// Before the delete, while the instance still exists: a login item pointing at a VM
	// that is gone would fail at every login from then on.
	for _, n := range names {
		_ = exec.Command("limactl", "autostart", "disable", n).Run()
		_ = exec.Command("limactl", "start-at-login", "--enabled=false", n).Run()
	}
	if err := run("limactl", append([]string{"delete"}, args...)...); err != nil {
		os.Exit(1)
	}
	for _, n := range names {
		_ = os.Remove(recordFile(n))
		proxyAgentOff(n)
		if s := ownStore(n); isDir(s) {
			fmt.Printf("vm: kept the logins of '%s' in %s\n    a new VM of that name picks them up; delete the directory to forget them\n", n, s)
		}
	}
}

// vmSSH goes through Lima's per-instance ssh.config rather than guessing host/port:
// with ssh-over-vsock there may be no forwarded TCP port to target at all.
func vmSSH(name string, args []string) {
	cfg := vmSSHConfig(name)
	if !exists(cfg) {
		die("no ssh config for '%s' — is it running?", name)
	}
	sa := []string{"-F", cfg}
	// -t has to precede the hostname to reach ssh at all. Needed for full-screen TUIs
	// run as a one-shot command; not the default, because a tty mangles piped output.
	for len(args) > 0 && (args[0] == "-t" || args[0] == "-T") {
		sa, args = append(sa, args[0]), args[1:]
	}
	execReplace(nil, "ssh", append(append(sa, "lima-"+name), args...)...)
}

// vmUpdate fans `dotenv-maint update` out over the running VMs. A VM that predates
// that command gets a plain `chezmoi update`, which delivers it for next time.
func vmUpdate(args []string) {
	if len(args) == 0 {
		die("usage: vm update [name…|--all] [--system] [--clean]")
	}
	names, flags := pickVMs(args)
	for _, f := range flags {
		if f != "--system" && f != "--clean" {
			die("unknown option '%s' (vm update [name…|--all] [--system] [--clean])", f)
		}
	}
	if len(names) == 0 {
		die("no running VM to update")
	}
	var failed []string
	for _, n := range names {
		fmt.Printf("==> vm: updating '%s'\n", n)
		cmd := `if [ -x "$HOME/.local/bin/dotenv-maint" ]; then exec "$HOME/.local/bin/dotenv-maint" update ` +
			strings.Join(flags, " ") + `; else exec "$HOME/.local/bin/chezmoi" update; fi`
		if guestRun(n, cmd) != nil {
			failed = append(failed, n)
		}
	}
	if len(failed) > 0 {
		die("update failed in: %s", strings.Join(failed, " "))
	}
}

func vmDoctor(args []string) {
	if len(args) == 0 {
		args = []string{"--all"}
	}
	_ = run("limactl", "list")
	names, _ := pickVMs(args)
	for _, n := range names {
		fmt.Printf("\n==> %s\n", n)
		_ = guestRun(n, `if [ -x "$HOME/.local/bin/dotenv-maint" ]; then exec "$HOME/.local/bin/dotenv-maint" status; else echo "  no dotenv-maint here yet — run: vm update `+n+`"; fi`)
		if b, err := os.ReadFile(recordFile(n)); err == nil {
			fmt.Printf("  created with:  vm new %s %s\n", n, strings.Join(strings.Fields(string(b)), " "))
		} else {
			fmt.Println("  created with:  unknown (predates 'vm rebuild')")
		}
	}
}
