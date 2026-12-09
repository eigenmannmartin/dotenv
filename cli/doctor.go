package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"
)

// ---- check reporting, shared by `vm doctor` and `dotenv-maint doctor` ----------------

const exitFixable = 3 // problems left, and --fix would repair some

type checker struct {
	fix                bool
	bad, fixable, done int
}

func (c *checker) line(tag, what, msg string) { fmt.Printf("  %-5s %-9s %s\n", tag, what, msg) }
func (c *checker) ok(what, msg string)        { c.line("ok", what, msg) }
func (c *checker) warn(what, msg string)      { c.bad++; c.line("WARN", what, msg) }

// problem reports something a repair exists for, and runs the repair under --fix.
func (c *checker) problem(what, msg string, repair func() bool) {
	switch {
	case !c.fix:
		c.bad++
		c.fixable++
		c.line("WARN", what, msg+"  [fixable]")
	case repair():
		c.done++
		c.line("FIXED", what, msg)
	default:
		c.bad++
		c.line("FAIL", what, msg+" — repair failed")
	}
}

func (c *checker) summary() {
	switch {
	case c.bad == 0 && c.done == 0:
		fmt.Println("all good")
	case c.bad == 0:
		fmt.Printf("%d repaired, all good now\n", c.done)
	case c.fixable > 0:
		fmt.Printf("%d problem(s), %d fixable\n", c.bad, c.fixable)
	default:
		fmt.Printf("%d problem(s) need a hand (%d repaired)\n", c.bad, c.done)
	}
}

var (
	stdin       = bufio.NewReader(os.Stdin)
	interactive = func() bool { // a terminal, and not /dev/null (also a character device)
		si, err1 := os.Stdin.Stat()
		ni, err2 := os.Stat(os.DevNull)
		return isTTY(os.Stdin) && (err1 != nil || err2 != nil || !os.SameFile(si, ni))
	}
)

// ask returns the first letter of the answer, lower-cased: "yes" is y.
func ask(prompt string) string {
	fmt.Print(prompt)
	a, _ := stdin.ReadString('\n')
	if a = strings.ToLower(strings.TrimSpace(a)); a != "" {
		a = a[:1]
	}
	return a
}

// keepFile lists what the owner told `vm doctor --fix` to keep: not offered again.
func keepFile() string { return filepath.Join(configDir(), "doctor-keep") }

func kept() []string { b, _ := os.ReadFile(keepFile()); return lines(string(b)) }

// offer names what the Mac no longer needs. Under --fix in a terminal it asks first:
// all of it, each in turn (k keeps it for good), or not now. remove says where it went.
func (c *checker) offer(what, intro, hint string, items []string, remove func(string) (string, error)) {
	keep := kept()
	var todo []string
	for _, it := range items {
		if !contains(keep, it) {
			todo = append(todo, it)
		}
	}
	if len(todo) == 0 {
		return
	}
	if !c.fix || !interactive() {
		c.line("note", what, intro+": "+strings.Join(todo, " ")+" — "+hint)
		return
	}
	c.line("?", what, intro+": "+strings.Join(todo, " "))
	all := ask("            remove all of them? y = all, e = ask for each, enter = not now [y/e/N] ")
	if all != "y" && all != "e" {
		return
	}
	for _, it := range todo {
		if all == "e" {
			a := ask("            remove " + it + "? y, k = keep it for good, enter = not now [y/k/N] ")
			if a == "k" && os.MkdirAll(configDir(), 0o755) == nil {
				if f, err := os.OpenFile(keepFile(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
					fmt.Fprintln(f, it)
					f.Close()
				}
			}
			if a != "y" {
				continue
			}
		}
		if detail, err := remove(it); err == nil {
			c.done++
			c.line("FIXED", what, "removed "+it+detail)
		} else {
			c.line("note", what, it+" stays: "+err.Error())
		}
	}
}

// ---- what Lima knows ---------------------------------------------------------------

type limaVM struct {
	Name, Status, Dir string
	CPUs              int
	Memory, Disk      int64
}

func parseLimaList(s string) []limaVM {
	var res []limaVM
	for _, l := range strings.Split(s, "\n") {
		var v limaVM
		if json.Unmarshal([]byte(l), &v) == nil && v.Name != "" {
			res = append(res, v)
		}
	}
	sort.Slice(res, func(i, j int) bool { return res[i].Name < res[j].Name })
	return res
}

func limaVMs() ([]limaVM, error) {
	s, err := out("limactl", "list", "--json")
	return parseLimaList(s), err
}

// diskUsed is what the sparse disk image really occupies on the host.
func diskUsed(dir string) int64 {
	for _, f := range []string{"diffdisk", "disk"} {
		if fi, err := os.Stat(filepath.Join(dir, f)); err == nil {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok {
				return int64(st.Blocks) * 512
			}
		}
	}
	return -1
}

func gib(b int64) string {
	if b < 0 {
		return "?"
	}
	return fmt.Sprintf("%.0f", float64(b)/(1<<30))
}

func gib1(b int64) string {
	if b < 0 {
		return "?"
	}
	return fmt.Sprintf("%.1f", float64(b)/(1<<30))
}

func recordOpts(name string) *newOpts {
	b, err := os.ReadFile(recordFile(name))
	if err != nil {
		return nil
	}
	o, err := parseNew(lines(string(b)))
	if err != nil {
		return nil
	}
	return o
}

func launchAgent(label string) string {
	return filepath.Join(home(), "Library/LaunchAgents", label+".plist")
}

func tilde(p string) string {
	if h := home(); p == h || strings.HasPrefix(p, h+"/") {
		return "~" + p[len(h):]
	}
	return p
}

// ---- vm overview -------------------------------------------------------------------

func vmOverview() {
	vms, _ := limaVMs()
	running, cpus := 0, 0
	var mem int64
	for _, v := range vms {
		if v.Status == "Running" {
			running++
			cpus += v.CPUs
			mem += v.Memory
		}
	}
	hostMem := "?"
	if g := hostMemGiB(); g > 0 {
		hostMem = fmt.Sprintf("%d GiB (%d%% in use by VMs)", g, int(mem>>30)*100/g)
	}
	ver, _ := out("limactl", "--version")
	fmt.Printf("HOST   %d cpus, RAM %s, %s\n", runtime.NumCPU(), hostMem, strings.TrimPrefix(ver, "limactl version "))
	fmt.Printf("VMS    %d of %d running, holding %d cpus / %s GiB\n\n", running, len(vms), cpus, gib(mem))

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tSTATE\tCPU\tMEM\tDISK used/max\tFEATURES\tLOGINS\tSSH AGENT\tPROXY\tAUTOSTART")
	for _, v := range vms {
		feat, logins, agent := "?", "?", "?"
		if o := recordOpts(v.Name); o != nil {
			feat, logins, agent = o.features.canonical(), o.logins, o.agent
		}
		proxy := "-"
		if _, ok := proxyAlive(v.Name); ok {
			proxy = ":" + readFirstLine(proxyPortFile(v.Name))
		}
		if exists(proxyAgentPlist(v.Name)) {
			proxy += " (kept up)"
		}
		auto := "-"
		if exists(launchAgent("io.lima-vm.autostart." + v.Name)) {
			auto = "yes"
		}
		fmt.Fprintf(w, "%s\t%s\t%d\t%sG\t%s/%sG\t%s\t%s\t%s\t%s\t%s\n", v.Name, v.Status, v.CPUs,
			gib(v.Memory), gib1(diskUsed(v.Dir)), gib(v.Disk), feat, logins, agent, proxy, auto)
	}
	w.Flush()

	fmt.Println("\nCONFIG")
	row := func(k, v string) { fmt.Printf("  %-15s %s\n", k, v) }
	mounts := filepath.Join(configDir(), "vm-mounts")
	if b, err := os.ReadFile(mounts); err == nil {
		row("default mounts", strings.Join(lines(string(b)), "  ")+"   ("+tilde(mounts)+")")
	} else {
		row("default mounts", "none   ("+tilde(mounts)+")")
	}
	row("shared logins", tilde(sharedStore()))
	if own, _ := filepath.Glob(ownStore("*")); len(own) > 0 {
		for i := range own {
			own[i] = filepath.Base(own[i])
		}
		row("own logins", strings.Join(own, " ")+"   ("+tilde(ownStore(""))+")")
	}
	row("vm records", tilde(filepath.Dir(recordFile("x"))))
	row("lima", tilde(limaDir()))
}

// ---- vm doctor ---------------------------------------------------------------------

func vmDoctor(args []string) {
	c := &checker{}
	var names []string
	for _, a := range args {
		switch {
		case a == "--fix":
			c.fix = true
		case a == "--all" || a == "-a":
		case strings.HasPrefix(a, "-"):
			die("usage: vm doctor [name…] [--fix]")
		default:
			names = append(names, a)
		}
	}
	var sick []string
	fixable := false
	// A failed list reads as "no VMs", and then every record and proxy looks orphaned.
	vms, err := limaVMs()
	if err != nil {
		die("'limactl list' failed — nothing checked (run it to see why)")
	}
	byName := map[string]limaVM{}
	for _, v := range vms {
		byName[v.Name] = v
	}
	for _, n := range names {
		if _, ok := byName[n]; !ok {
			die("no such VM '%s' (vm ls)", n)
		}
	}

	fmt.Println("==> host")
	if tpl := filepath.Join(limaDir(), "_templates/dotenv.yaml"); exists(tpl) {
		c.ok("template", tilde(tpl))
		limaVersion(c, tpl)
	} else {
		c.warn("template", tilde(tpl)+" is missing — chezmoi apply")
	}
	if runtime.GOOS == "darwin" {
		hostBrew(c)
		hostGit(c)
		hostLeftovers(c)
	}
	var mem int64
	for _, v := range vms {
		if v.Status == "Running" {
			mem += v.Memory
		}
	}
	if g := int64(hostMemGiB()); g > 0 && mem>>30 > g*3/4 {
		c.warn("memory", fmt.Sprintf("running VMs hold %s of %d GiB — vm resize, or stop one", gib(mem), g))
	} else {
		c.ok("memory", gib(mem)+" GiB held by running VMs")
	}
	for _, s := range append([]string{sharedStore()}, globOr(ownStore("*"))...) {
		if fi, err := os.Stat(s); err == nil && fi.Mode().Perm()&0o077 != 0 {
			s := s
			c.problem("logins", tilde(s)+" is readable by others", func() bool { return os.Chmod(s, 0o700) == nil })
		}
	}
	for _, n := range proxyNames() {
		if _, ok := proxyAlive(n); !ok {
			n := n
			// The .port file stays: it is how `vm proxy ensure` returns on the same port.
			c.problem("proxy", "stale control socket for '"+n+"'", func() bool { return os.Remove(proxyCtl(n)) == nil })
		}
	}
	// No VM at all is also what a different LIMA_HOME looks like: then nothing is removed.
	gone := c.problem
	if len(vms) == 0 {
		gone = func(what, msg string, _ func() bool) {
			c.warn(what, msg+" (Lima lists no VM at all — remove by hand if that is right)")
		}
	}
	for _, p := range globOr(proxyAgentPlist("*")) {
		n := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), proxyAgentLabel("")), ".plist")
		if _, ok := byName[n]; !ok {
			gone("proxy", "kept up for '"+n+"', which no longer exists", func() bool { return proxyAgentOff(n) })
		}
	}
	for _, p := range globOr(recordFile("*")) {
		if _, ok := byName[filepath.Base(p)]; !ok {
			p := p
			gone("record", "'"+filepath.Base(p)+"' is recorded but no longer exists", func() bool { return os.Remove(p) == nil })
		}
	}
	for _, p := range globOr(opScopeFile("*")) {
		if _, ok := byName[filepath.Base(p)]; !ok {
			p := p
			gone("op scope", "'"+filepath.Base(p)+"' has a 1Password scope but no longer exists", func() bool { return os.Remove(p) == nil })
		}
	}

	for _, v := range vms {
		if len(names) > 0 && !contains(names, v.Name) {
			continue
		}
		fmt.Printf("==> %s\n", v.Name)
		if recordOpts(v.Name) == nil {
			c.line("note", "record", "none — 'vm rebuild' cannot recreate it")
		}
		if v.Status != "Running" {
			c.line("note", "state", v.Status+" — not checked inside (vm start "+v.Name+")")
			continue
		}
		flag := ""
		if c.fix {
			flag = " --fix"
		}
		if err := guestRun(v.Name, `m="$HOME/.local/bin/dotenv-maint"; [ -x "$m" ] || { echo "  WARN  tools     no dotenv-maint in this VM"; exit 1; }; exec "$m" doctor --quiet`+flag); err != nil {
			sick = append(sick, v.Name)
			var ee *exec.ExitError
			fixable = fixable || (errors.As(err, &ee) && ee.ExitCode() == exitFixable)
		}
	}
	fmt.Println()
	if len(sick) > 0 {
		fmt.Printf("problems left in: %s\n", strings.Join(sick, " "))
	}
	if c.bad > 0 || c.done > 0 || len(sick) == 0 {
		fmt.Print("host: ")
		c.summary()
	}
	if !c.fix && (c.fixable > 0 || fixable) {
		fmt.Println("'vm doctor --fix' repairs what is marked [fixable]")
	}
	if c.bad > 0 || len(sick) > 0 {
		os.Exit(1)
	}
}

var brewEntry = regexp.MustCompile(`(?m)^\+?(brew|cask|tap) "([^"]+)"`)

// hostBrew holds Homebrew against the Brewfile: what it lists and is not installed, and
// what an earlier commit listed, this one dropped and the Mac still has. The first is
// repaired; the second is only named, because what goes is the owner's call.
func hostBrew(c *checker) {
	repo := repoDir()
	brewfile := filepath.Join(repo, "Brewfile")
	now, err := os.ReadFile(brewfile)
	dir := map[string]string{}
	for kind, q := range map[string]string{"brew": "--cellar", "cask": "--caskroom", "tap": "--repository"} {
		dir[kind], _ = out("brew", q)
	}
	if repo == "" || err != nil || dir["brew"] == "" {
		c.warn("brew", "not checked — needs Homebrew (https://brew.sh) and the chezmoi checkout (install.sh)")
		return
	}
	has := func(kind, name string) bool {
		if kind == "tap" {
			return isDir(filepath.Join(dir[kind], "Library/Taps", strings.Replace(name, "/", "/homebrew-", 1)))
		}
		return isDir(filepath.Join(dir[kind], filepath.Base(name)))
	}
	past, _ := out("git", "-C", repo, "log", "--no-color", "--format=", "-p", "--", "Brewfile*")
	seen, kinds := map[string]bool{}, map[string]string{}
	var missing, old []string
	for _, m := range brewEntry.FindAllStringSubmatch(string(now)+"\n"+past, -1) {
		listed := m[0][0] != '+' // the Brewfile itself comes first; a line of the log has the +
		switch {
		case seen[m[2]]:
		case listed && !has(m[1], m[2]):
			missing = append(missing, m[2])
		case !listed && has(m[1], m[2]):
			old = append(old, m[2])
			kinds[m[2]] = m[1]
		}
		seen[m[2]] = true
	}
	sort.Slice(old, func(i, j int) bool { // taps last: brew untaps only once nothing of theirs is installed
		if ti, tj := kinds[old[i]] == "tap", kinds[old[j]] == "tap"; ti != tj {
			return tj
		}
		return old[i] < old[j]
	})
	if len(missing) > 0 {
		c.problem("brew", "missing: "+strings.Join(missing, " "), func() bool {
			return run("brew", "bundle", "--no-upgrade", "--file", brewfile) == nil
		})
	} else {
		c.ok("brew", "all of the Brewfile is installed")
	}
	// A tap goes only once nothing of it is left: brew untap would otherwise offer to
	// uninstall that too. One whose formula is kept for good is not offered.
	held := func(tap string) string {
		for _, o := range old {
			if kinds[o] != "tap" && strings.HasPrefix(o, tap+"/") && has(kinds[o], o) {
				return o
			}
		}
		return ""
	}
	var offered []string
	for _, n := range old {
		if kinds[n] != "tap" || !contains(kept(), held(n)) {
			offered = append(offered, n)
		}
	}
	c.offer("brew", "no longer in the Brewfile", "vm doctor --fix in a terminal offers to uninstall them", offered, func(name string) (string, error) {
		if h := held(name); kinds[name] == "tap" && h != "" {
			return "", fmt.Errorf("%s from it is still installed", h)
		}
		cmd := exec.Command("brew", append(map[string][]string{"brew": {"uninstall"}, "cask": {"uninstall", "--cask"}, "tap": {"untap"}}[kinds[name]], name)...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr // no stdin: brew asks nothing on our terminal
		// brew exits 0 for a pinned one, or one with versions left: what counts is what is installed.
		if err := cmd.Run(); err != nil || has(kinds[name], name) {
			return "", errors.New("brew said why above")
		}
		return "", nil
	})
}

var minLima = regexp.MustCompile(`(?m)^minimumLimaVersion:\s*"?([0-9.]+)`)

// limaVersion warns when Lima is older than the template asks for: Lima then refuses to
// create a VM from it. The Brewfile is bundled with --no-upgrade, so nothing else upgrades it.
func limaVersion(c *checker, tpl string) {
	b, _ := os.ReadFile(tpl)
	m := minLima.FindStringSubmatch(string(b))
	ver, _ := out("limactl", "--version")
	got := strings.TrimPrefix(ver, "limactl version ")
	if m == nil || !olderVersion(got, m[1]) {
		return
	}
	msg := fmt.Sprintf("Lima %s is older than the template needs (%s), so vm new fails — brew upgrade lima", got, m[1])
	if runtime.GOOS != "darwin" {
		c.warn("lima", msg)
		return
	}
	c.problem("lima", msg, func() bool { return run("brew", "upgrade", "lima") == nil })
}

// olderVersion compares dotted version numbers; anything after a number (2.1.4-rc1) is ignored.
func olderVersion(a, b string) bool {
	num := func(s string) []int {
		var n []int
		for _, f := range strings.Split(s, ".") {
			i := 0
			for _, r := range f {
				if r < '0' || r > '9' {
					break
				}
				i = i*10 + int(r-'0')
			}
			n = append(n, i)
		}
		return n
	}
	x, y := num(a), num(b)
	for i := 0; i < len(x) || i < len(y); i++ {
		var p, q int
		if i < len(x) {
			p = x[i]
		}
		if i < len(y) {
			q = y[i]
		}
		if p != q {
			return p < q
		}
	}
	return false
}

// hostGit warns about ~/.gitconfig entries that run a program which is not installed, such
// as the delta pager the old setup configured: git fails on them.
func hostGit(c *checker) {
	set, _ := out("git", "config", "--global", "--get-regexp", `^(core\.pager|interactive\.difffilter|filter\..*\.process|credential\..*\.helper)$`)
	seen := map[string]bool{}
	for _, l := range strings.Split(set, "\n") {
		key, val, _ := strings.Cut(l, " ")
		f := strings.Fields(strings.TrimPrefix(val, "!"))
		if seen[l] || len(f) == 0 || strings.ContainsAny(f[0], "=(){}$;|&'\"`") || // not a plain program: a shell snippet
			// a helper named without ! or a path is git-credential-<name>, found in git's own directory
			strings.HasPrefix(key, "credential.") && !strings.HasPrefix(val, "!") && !strings.Contains(f[0], "/") ||
			quiet("sh", "-c", `command -v "$1"`, "sh", f[0]) { // builtins count
			continue
		}
		seen[l] = true
		msg := fmt.Sprintf("~/.gitconfig: %s runs %s, which is not installed", key, f[0])
		fix := func() bool { return run("git", "config", "--global", "--fixed-value", "--unset-all", key, val) == nil }
		if sec := strings.TrimSuffix(key, ".process"); sec != key {
			// The whole driver: its clean and smudge run the same tool, and required makes them fatal.
			msg += " (the repair removes [filter \"" + strings.TrimPrefix(sec, "filter.") + "\"])"
			fix = func() bool { return run("git", "config", "--global", "--remove-section", sec) == nil }
		}
		c.problem("git", msg, fix)
	}
}

// hostLeftovers names what chezmoi ignores on the Mac and an earlier apply left there.
// --fix moves what you let it into a folder of its own, to delete once you are sure.
func hostLeftovers(c *checker) {
	ignored, _ := out("chezmoi", "ignored")
	var left []string
	for _, rel := range lines(ignored) {
		p := filepath.Join(home(), rel)
		// vm keeps its records in ~/.config/dotenv, and the git identity it seeds VMs from may be in ~/.config/git
		if _, err := os.Lstat(p); err == nil && rel != ".config/dotenv" && rel != ".config/git" && p != configDir() {
			left = append(left, tilde(p))
		}
	}
	aside := filepath.Join(stateDir(), "removed")
	c.offer("files", "no longer managed on the Mac", "vm doctor --fix in a terminal offers to move them aside", left, func(p string) (string, error) {
		src := filepath.Join(home(), strings.TrimPrefix(p, "~/"))
		dst := filepath.Join(aside, strings.TrimPrefix(p, "~/"))
		for i := 2; isSymlink(dst) || exists(dst); i++ {
			dst = fmt.Sprintf("%s.%d", filepath.Join(aside, strings.TrimPrefix(p, "~/")), i)
		}
		err := os.MkdirAll(filepath.Dir(dst), 0o700)
		if err == nil {
			err = os.Rename(src, dst)
		}
		return " → " + tilde(dst), err
	})
}

func globOr(pattern string) []string { m, _ := filepath.Glob(pattern); return m }

func contains(l []string, s string) bool {
	for _, e := range l {
		if e == s {
			return true
		}
	}
	return false
}

// ---- dotenv-maint doctor: the same, from inside a box ------------------------------

const diskFull = 85 // percent

// diskUse is df's arithmetic: blocks reserved for root count as neither used nor free.
func diskUse(path string) (pct int, freeGiB float64, ok bool) {
	var st syscall.Statfs_t
	if syscall.Statfs(path, &st) != nil {
		return 0, 0, false
	}
	used := st.Blocks - st.Bfree
	if used+st.Bavail == 0 {
		return 0, 0, false
	}
	pct = int((used*100 + used + st.Bavail - 1) / (used + st.Bavail)) // rounded up, as df does
	return pct, float64(st.Bavail) * float64(st.Bsize) / (1 << 30), true
}

func maintDoctor(fix, quietSummary bool) {
	c := &checker{fix: fix}
	self := func(args ...string) func() bool {
		return func() bool { return selfRun(false, args[0], args[1:]...) == nil }
	}

	if repo := repoDir(); repo == "" {
		c.warn("dotfiles", "no chezmoi source found")
	} else {
		rev, _ := out("git", "-C", repo, "log", "-1", "--format=%h %cs")
		n, err := "", fmt.Errorf("offline")
		if quiet("git", "-C", repo, "fetch", "--quiet") {
			n, err = out("git", "-C", repo, "rev-list", "--count", "HEAD..@{upstream}")
		}
		switch {
		case err != nil:
			c.ok("dotfiles", rev+" (could not check for updates)")
		case n == "0":
			c.ok("dotfiles", rev)
		default:
			c.problem("dotfiles", rev+", "+n+" commit(s) behind", func() bool {
				if selfRun(false, "dotenv-maint", "update") != nil {
					return false
				}
				left, err := out("git", "-C", repo, "rev-list", "--count", "HEAD..@{upstream}")
				return err == nil && left == "0" // update only warns when it cannot fast-forward
			})
		}
	}

	if pct, free, ok := diskUse("/"); ok {
		msg := fmt.Sprintf("%d%% used, %.1f GiB free", pct, free)
		if pct >= diskFull {
			c.problem("disk", msg, func() bool {
				maintClean()
				after, _, _ := diskUse("/")
				return after < diskFull
			})
		} else {
			c.ok("disk", msg)
		}
	}
	if have("apt") {
		s, _ := out("apt", "list", "--upgradable")
		if n := strings.Count(s, "/"); n > 0 {
			c.line("note", "packages", fmt.Sprintf("%d upgradable — dotenv-maint update --system", n))
		}
		if exists("/var/run/reboot-required") {
			c.warn("restart", "needed (kernel/libc update) — vm stop + vm start")
		}
	}
	if have("systemctl") {
		if s, err := out("systemctl", "--failed", "--no-legend", "--plain"); err == nil && s != "" {
			c.warn("services", fmt.Sprintf("%d failed unit(s) — systemctl --failed", len(lines(s))))
		}
	}

	h := home()
	store := readFirstLine(filepath.Join(configDir(), "persist-dir"))
	switch {
	case store == "":
		c.ok("logins", "local to this box")
	case !isDir(store):
		c.warn("logins", "store "+store+" is not mounted — vm stop + vm start")
	default:
		kind := "shared"
		if strings.Contains(store, "/vm-logins.d/") {
			kind = "this VM only"
		}
		var local []string
		for _, p := range persistPaths() {
			rel := strings.TrimSuffix(p, "/")
			src, dst := filepath.Join(h, rel), filepath.Join(store, rel)
			if exists(src) && !linksTo(src, dst) && !samePlace(src, dst) {
				local = append(local, rel)
			}
		}
		if len(local) > 0 {
			c.problem("logins", "not in the store yet: "+strings.Join(local, " "), self("dotenv-persist", "link"))
		} else {
			c.ok("logins", kind+" ("+store+")")
		}
	}
	if isSymlink(filepath.Join(h, ".config/op")) {
		c.problem("1password", "~/.config/op is a symlink, which op refuses", self("dotenv-persist", "unshare", ".config/op"))
	}

	if have("git") {
		if name, mail := gitGet("user.name"), gitGet("user.email"); mail == "" {
			c.warn("identity", "no git user.email — commits will fail")
		} else {
			c.ok("identity", name+" <"+mail+">")
		}
		key := gitGet("user.signingkey")
		broken := ""
		if key == "" || gitGet("commit.gpgsign") != "true" {
			broken = "off"
		} else if !strings.HasPrefix(key, "key::") && !exists(expandHome(key)) {
			broken = key + " does not exist"
		}
		// Only repair when the mode is not in doubt: a locked 1Password must not make
		// a box that signs with your key mint one of its own.
		switch {
		case broken != "" && len(agentKeys()) > 0:
			c.problem("signing", broken, self("git-signing", "setup", "--agent", "--force"))
		case broken != "" && store != "" && !isDir(store) && (strings.Contains(store, "/vm-logins.d/") || isLocalKey(key)):
			c.warn("signing", broken+" — its key is in the login store, which is not mounted")
		case broken != "" && strings.Contains(store, "/vm-logins.d/"):
			c.problem("signing", broken, self("git-signing", "setup", "--local", "--force"))
		case broken != "":
			c.warn("signing", broken+" — unlock 1Password, connect with 'vm ssh', then: git-signing setup")
		case unportable() != "":
			c.problem("signing", unportable()+" is an absolute path — a devcontainer gets a copy of ~/.gitconfig and fails to sign",
				func() bool { makePortable(); return unportable() == "" })
		default:
			c.ok("signing", showKey(key))
		}
		switch n := len(agentKeys()); {
		case authMode() == "https" && !ghHasToken():
			c.warn("git auth", "https, but gh is not logged in — gh auth login")
		case authMode() == "https":
			c.ok("git auth", "https with this box's own gh token")
		case n == 0:
			c.warn("git auth", "ssh, but no key in the agent — connect with 'vm ssh', unlock 1Password")
		default:
			c.ok("git auth", fmt.Sprintf("ssh, %d key(s) in the forwarded agent", n))
		}
	}

	if !quietSummary {
		c.summary()
		if c.fixable > 0 {
			fmt.Println("'dotenv-maint doctor --fix' repairs what is marked [fixable]")
		}
	}
	if c.fixable > 0 {
		os.Exit(exitFixable)
	}
	if c.bad > 0 {
		os.Exit(1)
	}
}
