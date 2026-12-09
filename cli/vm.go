package main

import (
	"bufio"
	"fmt"
	"hash/crc32"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const vmUsage = `vm — purpose-built Lima VMs from this dotfiles repo. Runs on the Mac.

  vm                                    overview: host resources, every VM, config
  vm new <name> [--profile P[,P…]] [--mount DIR[:ro]]… [--cpus N] [--memory GiB] [--disk GiB]
                [--logins shared|own|none] [--forward-agent|--no-forward-agent]
                [--autostart] [--op-token op://…]
  vm ssh <name>                         its tmux, opened in its mount (starts it if needed)
  vm ssh <name> [-t] cmd… | shell <name> | ls | start|stop|rm <name>
  vm resize <name> [--cpus N] [--memory GiB] [--disk GiB]      disk can only grow
  vm rebuild <name> [new options…]      delete + recreate as it was made
  vm autostart <name> [on|off]          start at Mac login
  vm update [name…|--all] [--system] [--clean]   dotfiles; apt upgrade; free disk
  vm doctor [name…] [--fix]             check host + running VMs, repair what is safe to
  vm op <name> [op://ref|op://vault/*…|off]   what it may read from this Mac's 1Password,
                                        each request confirmed here (default: nothing)

  vm proxy <name> [port]                SOCKS5 on :1080 through that VM (its VPN)
  vm proxy open <name> [url]            …and a Chrome window that uses it
  vm proxy autostart <name> [port] | autostart off <name> | status | stop [name]

Profiles: dev (editor, k8s, docker) | ai (dev + coding agents, isolated) | vpn (a lean proxy box,
set up to reconnect and proxy by itself). No profile: the shell alone, 2 cpu/2 GiB/20 GiB;
dev and ai 4/8/80. Capped to this Mac.

The Mac's home is NOT shared: --mount what a VM needs; ~/.config/dotenv/vm-mounts lists
the directories every VM gets.

Logins live in a directory on the Mac and survive a rebuild. An ai VM is isolated by
default: a login store of its own and no forwarded SSH agent, so an agent never holds
your gh token or your keys. Everything else shares one store and gets the agent.
`

// ---- features and sizes ----------------------------------------------------------

// Order matters: canonical() emits in this order, so two equivalent invocations freeze
// the same DOTENV_FEATURES. $known in home/.chezmoi.toml.tmpl is this list plus the retired
// devlite, k8s, docker and op, which older Macs and records still send.
var knownFeatures = []string{"core", "dev", "vpn", "ai"}

// dev is the editor, k8s and docker; ai adds the agents to it; vpn is a lean proxy box.
// The other names are retired, kept so old records still rebuild.
var profiles = map[string][]string{
	"dev": {"dev"}, "vpn": {"vpn"}, "ai": {"dev", "ai"},
	"min": {}, "op": {}, "devlite": {"dev"}, "k8s": {"dev"}, "docker": {"dev"}, "full": knownFeatures,
}

type vmSize struct{ cpus, mem, disk int }

// Lima defaults to 4/4/100 for everything; a VM gets the max per column over its
// features. Disks are sparse but cannot shrink, so these start small.
var sizes = map[string]vmSize{
	"core": {2, 2, 20}, "vpn": {2, 2, 20},
	"dev": {4, 8, 80}, "ai": {4, 8, 80},
}

type featureSet map[string]bool

func (f featureSet) addProfile(name string) error {
	feats, ok := profiles[name]
	if !ok {
		return fmt.Errorf("unknown profile '%s' (dev|ai|vpn)", name)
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
	mountAt                       []int  // where in the arguments each mount's value is
	logins                        string // shared | own | none
	agent                         string // "", "on", "off"
	autostart                     bool
	opToken                       string
	cpus, memory, disk, repo, ref string
}

// splitList makes `--profile ai,vpn`, `--profile "ai, vpn"` and two flags all equal.
func splitList(s string) []string { return strings.Fields(strings.ReplaceAll(s, ",", " ")) }

func parseNew(args []string) (*newOpts, error) {
	o := &newOpts{features: featureSet{}, repo: dotfilesRepo}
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
		case "--mount", "-m": // paths can contain commas, so this does NOT split
			if v, err = val(); err == nil {
				o.mounts, o.mountAt = append(o.mounts, v), append(o.mountAt, i)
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
		case "--cpus", "--memory", "--disk":
			if v, err = val(); err == nil {
				err = sizeErr(a, v)
				*map[string]*string{"--cpus": &o.cpus, "--memory": &o.memory, "--disk": &o.disk}[a] = v
			}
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
	o.features["core"] = true
	// An agent box is isolated unless told otherwise: its own login store, and no
	// forwarded SSH agent (which would offer the guest every key in 1Password).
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

// sizeErr checks a --cpus/--memory/--disk value. limactl would too, but only once the VM
// has been stopped (resize) or deleted (rebuild) for it.
func sizeErr(flag, v string) error {
	if flag == "--cpus" {
		// Itoa: limactl reads 08 as broken octal.
		if n, err := strconv.Atoi(v); err != nil || n < 1 || strconv.Itoa(n) != v {
			return fmt.Errorf("--cpus: '%s' is not a number of CPUs", v)
		}
		return nil
	}
	if f, err := strconv.ParseFloat(v, 32); err != nil || !(f > 0) || math.IsInf(f, 0) {
		return fmt.Errorf("%s: '%s' is not a size in GiB (a plain number)", flag, v)
	}
	return nil
}

// addMount adds a normalised mount; a later spec for the same directory replaces the
// earlier one (limactl rejects duplicates). It dies on a missing directory: Lima would
// only fail the mount at boot, leaving a VM that starts and then has no such directory.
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
	for i, e := range mounts {
		if strings.TrimSuffix(e, ":w") == path {
			mounts[i] = m
			return mounts
		}
	}
	return append(mounts, m)
}

// recordArgs is what `vm rebuild` replays: the arguments as given, but with the mounts
// absolute — a rebuild runs from wherever you happen to be, not where the VM was made.
func recordArgs(args []string, mountAt []int, cwd, homeDir string) []string {
	rec := append([]string(nil), args...)
	for _, i := range mountAt {
		if m := normMount(rec[i], cwd, homeDir); m != "" {
			if !strings.HasSuffix(m, ":w") {
				m += ":ro"
			}
			rec[i] = m
		}
	}
	return rec
}

// csvQuote: limactl's --mount is a pflag StringSlice, which reads each value as a CSV
// line — unquoted, a comma in a path would make two mounts of it.
func csvQuote(s string) string {
	if !strings.ContainsAny(s, `,"`) {
		return s
	}
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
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

// sshArgs reaches a guest through Lima's ssh config (with ssh-over-vsock there may be no
// TCP port to guess), but over a shared connection of our own. Lima's forwards the SSH
// agent of whatever started the VM, which after an autostart at login is launchd's and
// not this shell's 1Password agent. Ours, one per VM and agent, is opened by the first vm
// command and stays while the VM runs, so the agent socket that tmux panes and
// devcontainers in the guest hold on to survives a detach.
func sshArgs(name string, more ...string) []string {
	ctl := filepath.Join(stateDir(), fmt.Sprintf("ssh-%s-%08x.sock", name, crc32.ChecksumIEEE([]byte(os.Getenv("SSH_AUTH_SOCK")))))
	// A unix socket path ends at 104 bytes, and ssh binds under a name 17 longer.
	if len(ctl) > 86 || os.MkdirAll(stateDir(), 0o700) != nil {
		ctl = "none"
	}
	// -S takes the path as it is, except that ssh expands a % in it.
	a := []string{"-F", vmSSHConfig(name), "-o", "ControlMaster=auto", "-o", "ControlPersist=yes", "-S", strings.ReplaceAll(ctl, "%", "%%")}
	if opEnsure(name) {
		// The VM's way to the Mac's 1Password (opfwd.go); a forward that fails must not
		// cost the session, and the first -o wins over sshKeepalive's.
		a = append(a, "-o", "ExitOnForwardFailure=no", "-R", opGuestSock+":"+strings.ReplaceAll(opHostSock(name), "%", "%%"))
	}
	return append(append(a, sshKeepalive...), more...)
}

// guestRun runs a command in the guest; unlike `limactl shell` it does not try to cd
// into the host's cwd first. A pty only when we have one ourselves, so piped output
// stays free of CRs.
func guestRun(name, cmd string) error {
	t := "-T"
	if isTTY(os.Stdin) && isTTY(os.Stdout) {
		t = "-t"
	}
	return run("ssh", sshArgs(name, t, "-o", "LogLevel=ERROR", "lima-"+name, cmd)...)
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
	if len(args) > 0 && isHelp(args) {
		fmt.Print(vmUsage)
		return
	}
	if !have("limactl") {
		die("limactl not found — install Lima on the host (brew install lima)")
	}
	if len(args) == 0 {
		args = []string{"overview"}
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
		vmNew(name, args[1:], nil)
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
	case "overview", "status":
		vmOverview()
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
	case "ssh", "attach", "a":
		name := needName("vm ssh <name> [-t] [command…]")
		vmSSH(name, args[1:])
	case "proxy":
		vmProxy(args)
	case "op":
		name := needName("vm op <name> [op://ref|op://vault/*…|off]")
		vmOp(name, args[1:])
	case "op-serve":
		opServe(needName("vm op-serve <name>"))
	case "op-dump":
		opDump(needName("vm op-dump <n>"))
	default:
		die("unknown command '%s' (try: vm --help)", cmd)
	}
}

// seedGitIdentity copies the host's git identity into the login store, once.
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
	if err := writeBelow(store, ".config/git/identity", []byte(b), 0o644); err != nil {
		warn("git identity not seeded: %v", err)
		return
	}
	fmt.Printf("    git identity: %s <%s> (from this machine)\n", name, email)
}

const opTokenRel = ".config/dotenv/op-service-account-token"

// vmNew creates a VM. What we can refuse ourselves is refused before `replacing`, which
// is where `vm rebuild` deletes the old one.
func vmNew(name string, args []string, replacing func()) {
	if strings.ContainsAny(name, "/ ") || strings.HasPrefix(name, ".") {
		die("'%s' is not a usable VM name", name)
	}
	o, err := parseNew(args)
	if err != nil {
		die("%v", err)
	}
	features := o.features.canonical()

	// Mounts you always want: "<dir>[:ro]" per line, blank lines and # comments ignored.
	// They come first, so a --mount of the same directory decides how it is mounted.
	var mounts []string
	if !o.noMounts {
		if b, err := os.ReadFile(filepath.Join(configDir(), "vm-mounts")); err == nil {
			for _, l := range lines(string(b)) {
				mounts = addMount(mounts, l)
			}
		}
	}
	for _, m := range o.mounts {
		mounts = addMount(mounts, m)
	}

	var store string
	switch o.logins {
	case "shared":
		store = sharedStore()
	case "own":
		store = ownStore(name)
	}
	fmt.Printf("==> vm: creating '%s' (features: %s)\n", name, features)
	if store != "" {
		// 0700: it ends up holding session tokens and API keys.
		if err := os.MkdirAll(store, 0o700); err != nil {
			die("could not create %s: %v", store, err)
		}
		_ = os.Chmod(store, 0o700)
		mounts = addMount(mounts, store+":w")
	}

	// The service-account token for this box, fetched by the Mac's own (Touch ID) op and
	// dropped where `secrets` in the guest reads it. It lives in 1Password and in the
	// VM's store, and nowhere in between: not on argv, not in the record.
	var opToken string
	if o.opToken != "" {
		if store == "" {
			die("--op-token needs a login store to put the token in (not --logins none)")
		}
		if !have("op") {
			die("--op-token: no 1Password CLI on this machine (brew install --cask 1password-cli)")
		}
		if err := checkBelow(store, opTokenRel); err != nil {
			die("--op-token: %v", err)
		}
		if opToken, err = out("op", "read", o.opToken); err != nil || opToken == "" {
			die("--op-token: could not read %s", o.opToken)
		}
	}

	if replacing != nil {
		replacing()
	} else {
		_ = os.Remove(opScopeFile(name)) // a VM of this name deleted outside vm left it
	}
	if s, _ := opScope(name); len(s) > 0 && (o.agent == "off" || o.logins == "own") {
		warn("'%s' keeps its 1Password scope though it is now isolated — vm op %s off ends it", name, name)
	}
	if store != "" {
		seedGitIdentity(store)
	}
	if opToken != "" {
		if err := writeBelow(store, opTokenRel, []byte(opToken+"\n"), 0o600); err != nil {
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

	la := []string{"start", "--tty=false", "--name=" + name, "--cpus=" + cpus, "--memory=" + memory, "--disk=" + disk}
	if o.agent == "off" {
		// The template forwards the agent; a bool cannot be a param, so turn it off
		// with a yq edit of the instance config instead.
		la = append(la, "--set", ".ssh.forwardAgent = false")
	}
	for _, m := range mounts {
		la = append(la, "--mount", csvQuote(m))
	}
	template := os.Getenv("VM_TEMPLATE")
	if template == "" {
		template = "dotenv" // ~/.lima/_templates/dotenv.yaml
	}
	la = append(la, "template://"+template)

	if o.ref == "" {
		o.ref = hostRef()
	}
	fmt.Printf("    size:   %s cpus, %s GiB memory, %s GiB disk ('vm resize %s' changes it later)\n", cpus, memory, disk, name)
	fmt.Printf("    branch: %s\n", o.ref)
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
	default:
		fmt.Println("    logins: not kept — they die with the VM")
	}
	if o.agent == "on" {
		fmt.Println("    ssh agent: the Mac's is forwarded (push and signing use your keys)")
	} else {
		fmt.Println("    ssh agent: not forwarded — this VM gets a key of its own (git-signing)")
	}

	if err := run("limactl", la...); err != nil {
		die("limactl could not create '%s'", name)
	}

	// Kept for `vm rebuild`: one argument per line.
	cwd, _ := os.Getwd()
	rec := recordArgs(args, o.mountAt, cwd, home())
	if err := writeFileAtomic(recordFile(name), []byte(strings.Join(rec, "\n")+"\n"), 0o644); err != nil {
		warn("could not record how '%s' was created — 'vm rebuild' will not know: %v", name, err)
	}
	if o.autostart {
		if err := setAutostart(name, true); err != nil {
			warn("could not enable autostart — try: vm autostart %s", name)
		}
	}
	// The dotfiles install runs from here and not as a Lima provision script: Lima waits
	// ten minutes for those and shows nothing meanwhile. Over a connection of its own,
	// because the install adds groups (docker) that a session on an older one lacks.
	fmt.Printf("\n==> vm: installing the dotfiles in '%s' (%s)\n", name, features)
	env := "REPO=" + shQuote(o.repo) + " REF=" + shQuote(o.ref) + " STORE=" + shQuote(store) + " DOTENV_FEATURES=" + shQuote(features)
	sa := append([]string{"-F", vmSSHConfig(name), "-o", "ControlPath=none", "-T"}, sshKeepalive...)
	if run("ssh", append(sa, "lima-"+name, env+" bash -c "+shQuote(guestInstall))...) != nil {
		die("the install in '%s' failed — when the cause is fixed: vm rebuild %s", name, name)
	}

	// --op-token means op is used here; anywhere else secrets installs it on first use.
	if o.opToken != "" && guestRun(name, `exec "$HOME/.local/bin/secrets" install`) != nil {
		warn("the 1Password CLI is not installed yet — secrets installs it on first use")
	}

	// Only an ssh session carries the forwarded agent, so signing is set up from here —
	// in the mode this VM was made for: an agent that happens to be empty right now must
	// not make a normal VM mint a key of its own.
	fmt.Println()
	mode := map[bool]string{true: "--agent", false: "--local"}[o.agent == "on"]
	if err := guestRun(name, `exec "$HOME/.local/bin/git-signing" setup `+mode); err != nil {
		warn("commit signing not set up — run 'git-signing setup %s' in the VM", mode)
	}
	if o.features["vpn"] {
		vpnSetup(name, o.autostart)
	}
	fmt.Printf("\n==> vm: '%s' ready — enter it with: vm ssh %s\n", name, name)
}

// vpnSetup makes a vpn VM keep itself connected and proxied: the tunnel resumes at boot
// and heals itself (cisco-vpn's service), the VM starts at Mac login and its proxy is
// kept up. Only the first VPN login is left to do.
func vpnSetup(name string, autostarted bool) {
	fmt.Println()
	if guestRun(name, `"$HOME/.local/bin/cisco-vpn" install-service >/dev/null`) == nil {
		fmt.Println("==> vm: the VPN resumes at boot and heals itself (cisco-vpn's service)")
	} else {
		warn("the VPN service is not installed — in the VM: cisco-vpn install-service")
	}
	if runtime.GOOS == "darwin" {
		if !autostarted && setAutostart(name, true) != nil {
			warn("could not enable autostart — try: vm autostart %s", name)
		}
		// Each autostarted proxy takes port 1080 unless told otherwise: one VM gets it.
		other := false
		for _, p := range globOr(proxyAgentPlist("*")) {
			other = other || p != proxyAgentPlist(name)
		}
		switch {
		case other:
			fmt.Printf("    another VM's proxy already starts with this Mac — keep this one up on a port of its own: vm proxy autostart %s 1081\n", name)
		case selfRun(true, "vm", "proxy", "autostart", name) != nil:
			warn("the proxy is not kept up — try: vm proxy autostart %s", name)
		}
	}
	fmt.Printf("    log in to the VPN once: vm ssh %s, then cisco-vpn sso <gateway> -b\n"+
		"    then browse through it: vm proxy open %s\n", name, name)
}

const dotfilesRepo = "https://github.com/eigenmannmartin/dotenv.git"

// hostRef is the branch this Mac's checkout is on: a VM gets the dotfiles its `vm` came from.
func hostRef() string {
	if d := repoDir(); d != "" {
		if b, _ := out("git", "-C", d, "symbolic-ref", "--short", "-q", "HEAD"); b != "" {
			return b
		}
	}
	return "main"
}

// guestInstall runs in a new VM: fetch this repo and apply it. $STORE is the login
// store's path, the same in the guest as on the Mac, for dotenv-persist.
const guestInstall = `set -eu
src="$HOME/.local/share/dotenv"
[ -d "$src/.git" ] || git clone --branch "$REF" "$REPO" "$src"
mkdir -p "$HOME/.config/dotenv"
[ -z "$STORE" ] || printf '%s\n' "$STORE" >"$HOME/.config/dotenv/persist-dir"
exec "$src/install.sh"`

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
	// Records are written with absolute mounts; one from before that would now mean
	// whatever directory the rebuild runs in.
	if o, err := parseNew(args); err == nil {
		for _, spec := range o.mounts {
			if m := normMount(spec, "", home()); m != "" && !filepath.IsAbs(m) {
				die("the record of '%s' has a relative mount (%s) — make it a full path in %s", name, spec, recordFile(name))
			}
		}
	}
	// Later options win in `vm new`, so extras override the recorded ones — and are
	// recorded in turn, since new writes the record from what it was handed.
	args = append(args, extra...)
	if _, err := parseNew(args); err != nil {
		die("%v", err) // before asking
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
	vmNew(name, args, func() {
		if vmStatuses()[name] != "" && run("limactl", "delete", "--force", name) != nil {
			die("could not delete '%s'", name)
		}
	})
}

// vmResize: cpus/memory/disk are baked into the instance yaml, which Lima only lets you
// edit while the instance is stopped. Disk can only GROW.
func vmResize(name string, flags []string) {
	const usage = "vm resize <name> [--cpus N] [--memory GiB] [--disk GiB]"
	if len(flags) == 0 {
		die("nothing to change — %s", usage)
	}
	for i := 0; i < len(flags); i++ { // a typo must not cost a stop and a start
		f, v, inline := strings.Cut(flags[i], "=")
		if f != "--cpus" && f != "--memory" && f != "--disk" {
			die("unknown option '%s' — %s", flags[i], usage)
		}
		if !inline {
			if i++; i >= len(flags) {
				die("%s needs a value", f)
			}
			v = flags[i]
		}
		if err := sizeErr(f, v); err != nil {
			die("%v", err)
		}
	}
	status := vmStatuses()[name]
	if status == "" {
		die("no such VM '%s' (vm ls)", name)
	}
	wasRunning := status == "Running"
	if wasRunning {
		fmt.Printf("==> vm: stopping '%s' to resize it\n", name)
		if err := run("limactl", "stop", name); err != nil {
			die("could not stop '%s'", name)
		}
	}
	if err := run("limactl", append([]string{"edit", name, "--tty=false"}, flags...)...); err != nil {
		if wasRunning {
			warn("limactl would not apply that to '%s' — starting it again unchanged", name)
			_ = run("limactl", "start", name)
			os.Exit(1)
		}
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
	// limactl removes the VM's autostart entry itself, once the delete has succeeded.
	if err := run("limactl", append([]string{"delete"}, args...)...); err != nil {
		os.Exit(1)
	}
	for _, n := range names {
		_ = os.Remove(recordFile(n))
		_ = os.Remove(opScopeFile(n))
		proxyAgentOff(n)
		if s := ownStore(n); isDir(s) {
			fmt.Printf("vm: kept the logins of '%s' in %s\n    a new VM of that name picks them up; delete the directory to forget them\n", n, s)
		}
	}
}

func vmSSH(name string, args []string) {
	if len(args) == 0 && isTTY(os.Stdin) && isTTY(os.Stdout) {
		vmAttach(name)
	}
	if !exists(vmSSHConfig(name)) {
		die("no ssh config for '%s' — is it running?", name)
	}
	sa := sshArgs(name)
	// -t has to precede the hostname to reach ssh at all. Needed for full-screen TUIs
	// run as a one-shot command; not the default, because a tty mangles piped output.
	for len(args) > 0 && (args[0] == "-t" || args[0] == "-T") {
		sa, args = append(sa, args[0]), args[1:]
	}
	execReplace(nil, "ssh", append(append(sa, "lima-"+name), args...)...)
}

// vmAttach is the way into a VM's terminal: start it if needed, then its tmux session —
// which restores the saved layout when tmux first starts after a boot, and otherwise
// starts in the VM's mount.
func vmAttach(name string) {
	switch vmStatuses()[name] {
	case "":
		die("no such VM '%s' (vm ls)", name)
	case "Running":
	default:
		if run("limactl", "start", name) != nil {
			die("could not start '%s'", name)
		}
	}
	cmd := "exec tmux new-session -A -s main"
	if d := workDir(name); d != "" {
		cmd = "cd " + shQuote(d) + " 2>/dev/null; " + cmd
	}
	execReplace(nil, "ssh", sshArgs(name, "-t", "lima-"+name, cmd)...)
}

// workDir is the VM's first own --mount, else the first of vm-mounts: a mount keeps its
// Mac path in the guest.
func workDir(name string) string {
	o := recordOpts(name)
	if o == nil {
		o = &newOpts{}
	}
	ms := o.mounts
	if b, err := os.ReadFile(filepath.Join(configDir(), "vm-mounts")); err == nil && !o.noMounts {
		ms = append(ms, lines(string(b))...)
	}
	for _, m := range ms {
		if d := strings.TrimSuffix(normMount(m, "", home()), ":w"); filepath.IsAbs(d) {
			return d
		}
	}
	return ""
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
