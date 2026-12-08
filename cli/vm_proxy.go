package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// vm proxy — browse the VM's network (including whatever its VPN reaches) from the Mac.
// An SSH dynamic forward makes the VM a SOCKS5 proxy; with SOCKS5 the browser hands
// over the HOSTNAME, so DNS resolves in the VM too — the point for split-horizon names.
//
// Backgrounding rides on ssh's own ControlMaster rather than a pid file: -M puts a
// control socket on disk, and `-O check` / `-O exit` query and stop that exact
// connection. No pid to go stale, no risk of signalling an unrelated ssh.

const proxyUsage = "usage: vm proxy <name> [port] [--foreground] | ensure <name> [port] [--quiet] | open <name> [url] | autostart <name> [port] | autostart off <name> | status | stop [name]"

func sortStrings(s []string) { sort.Strings(s) }

func proxyCtl(name string) string      { return filepath.Join(stateDir(), "proxy-"+name+".sock") }
func proxyPortFile(name string) string { return filepath.Join(stateDir(), "proxy-"+name+".port") }

// proxyAlive reports whether the master for <name> answers, with ssh's own
// "Master running (pid=N)" line.
func proxyAlive(name string) (string, bool) {
	if !isSocket(proxyCtl(name)) {
		return "", false
	}
	b, err := exec.Command("ssh", "-F", vmSSHConfig(name), "-S", proxyCtl(name), "-O", "check", "lima-"+name).CombinedOutput()
	return strings.TrimSpace(string(b)), err == nil
}

// proxyNames lists every VM we have a control socket for.
func proxyNames() []string {
	var res []string
	m, _ := filepath.Glob(filepath.Join(stateDir(), "proxy-*.sock"))
	for _, p := range m {
		res = append(res, strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "proxy-"), ".sock"))
	}
	return res
}

// A Mac sleep tends to leave the master WEDGED rather than dead: the socket looks fine,
// nothing flows. ServerAlive turns wedged into dead within a minute, which status and
// ensure can see and replace. ExitOnForwardFailure makes a failed -D bind fail the
// command instead of leaving a proxyless master behind.
var sshKeepalive = []string{"-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=4", "-o", "ExitOnForwardFailure=yes"}

func vmProxy(args []string) {
	if isHelp(args) {
		die("%s", proxyUsage)
	}
	switch args[0] {
	case "status":
		found := false
		for _, n := range proxyNames() {
			if msg, ok := proxyAlive(n); ok {
				found = true
				port := readFirstLine(proxyPortFile(n))
				if port == "" {
					port = "?"
				}
				fmt.Printf("%-12s 127.0.0.1:%-6s %s\n", n, port, msg)
			} else {
				// The VM was stopped or the ssh died; the socket file outlives both. The
				// .port file stays — it is ensure's memory of where the proxy last ran.
				_ = os.Remove(proxyCtl(n))
			}
		}
		if !found {
			fmt.Println("vm: no proxies running")
			os.Exit(1)
		}
	case "stop":
		names := args[1:]
		if len(names) == 0 {
			names = proxyNames()
		}
		if len(names) == 0 {
			fmt.Println("vm: no proxies running")
		}
		for _, n := range names {
			if _, ok := proxyAlive(n); ok {
				if quiet("ssh", "-F", vmSSHConfig(n), "-S", proxyCtl(n), "-O", "exit", "lima-"+n) {
					fmt.Printf("==> vm: proxy for '%s' stopped\n", n)
				}
			} else {
				fmt.Printf("vm: no proxy running for '%s'\n", n)
			}
			_ = os.Remove(proxyCtl(n))
			_ = os.Remove(proxyPortFile(n))
		}
	case "open":
		proxyOpen(args[1:])
	case "autostart":
		proxyAutostart(args[1:])
	case "ensure":
		if len(args) < 2 || strings.HasPrefix(args[1], "-") {
			die("usage: vm proxy ensure <name> [port] [--quiet]")
		}
		proxyStart(args[1], args[2:], true)
	default:
		proxyStart(args[0], args[1:], false)
	}
}

// proxyStart starts the proxy. With ensure it is idempotent — alive is a silent
// success, dead is replaced, on the port it last ran on.
func proxyStart(name string, args []string, ensure bool) {
	var reqPort string
	foreground, silent := false, false
	for _, a := range args {
		switch {
		case a == "--foreground":
			foreground = true
		case a == "--quiet" || a == "-q":
			silent = true // for the LaunchAgent: no output when there was nothing to do
		case a != "" && strings.Trim(a, "0123456789") == "":
			reqPort = a
		default:
			die("unknown option '%s' (vm proxy <name> [port] [--foreground])", a)
		}
	}
	if ensure && foreground {
		die("ensure runs in the background")
	}
	port := reqPort
	if port == "" && ensure {
		port = readFirstLine(proxyPortFile(name)) // back where the browser expects it
	}
	if port == "" {
		port = "1080"
	}
	cfg := vmSSHConfig(name)
	// The minutely LaunchAgent run against a VM that is simply switched off: not an
	// error, and not worth a log line every sixty seconds until it is back.
	if silent && vmStatuses()[name] != "Running" {
		return
	}
	if !exists(cfg) {
		die("no ssh config for '%s' — is it running?", name)
	}
	forward := []string{"-N", "-D", "127.0.0.1:" + port, "lima-" + name}

	if foreground {
		fmt.Printf("==> vm: SOCKS5 proxy for '%s' on 127.0.0.1:%s (Ctrl-C to stop)\n", name, port)
		execReplace(nil, "ssh", append(append([]string{"-F", cfg}, sshKeepalive...), forward...)...)
	}
	if _, ok := proxyAlive(name); ok {
		cur := readFirstLine(proxyPortFile(name))
		if !ensure {
			die("a proxy for '%s' is already running (vm proxy status)", name)
		}
		// "ensure on :9090" while it runs on :1080 must not succeed — the caller would
		// then point a browser at a port nothing listens on.
		if reqPort != "" && reqPort != cur {
			die("proxy for '%s' is already up on 127.0.0.1:%s, not :%s — vm proxy stop %s first", name, cur, reqPort, name)
		}
		if !silent {
			fmt.Printf("==> vm: proxy for '%s' already up (127.0.0.1:%s)\n", name, cur)
		}
		return
	}
	// A unix socket path is capped at ~104 bytes, and ssh fails confusingly past it.
	if len(proxyCtl(name)) > 100 {
		die("control socket path too long — set XDG_STATE_HOME to something shorter")
	}
	if err := os.MkdirAll(stateDir(), 0o700); err != nil {
		die("%v", err)
	}
	_ = os.Remove(proxyCtl(name)) // left behind by a previous ssh that died
	// -f backgrounds only after authentication (and, with ExitOnForwardFailure, after
	// the -D bind), so a failure to bind or to reach the VM still surfaces here.
	sa := append([]string{"-F", cfg}, sshKeepalive...)
	sa = append(sa, "-M", "-S", proxyCtl(name), "-f")
	if run("ssh", append(sa, forward...)...) != nil {
		die("could not start the proxy (port %s already in use?)", port)
	}
	if _, ok := proxyAlive(name); !ok {
		die("proxy did not come up — try --foreground to see why")
	}
	_ = os.WriteFile(proxyPortFile(name), []byte(port+"\n"), 0o644)
	fmt.Printf("==> vm: SOCKS5 proxy for '%s' on 127.0.0.1:%s (vm proxy stop %s)\n", name, port, name)
	if ensure {
		return // a restart already has a browser pointed at it — skip the how-to
	}
	fmt.Printf(`
    Point something at it:
      Chrome   vm proxy open %[1]s
      Firefox  Settings > Network > Manual, SOCKS v5, 127.0.0.1:%[2]s, "Proxy DNS" on
      curl     curl -x socks5h://127.0.0.1:%[2]s https://intranet.example.com

`, name, port)
}

// proxyOpen: make sure the proxy is up, then a Chrome window that uses it. The profile
// directory is kept (state dir, not /tmp), so intranet logins survive between sessions
// — and it is separate from your normal profile, so only this window rides the VPN.
func proxyOpen(args []string) {
	if len(args) == 0 {
		die("usage: vm proxy open <name> [url…]")
	}
	name := args[0]
	if runtime.GOOS != "darwin" {
		die("vm proxy open drives Chrome on macOS — elsewhere point a browser at the port yourself")
	}
	if selfRun(false, "vm", "proxy", "ensure", name) != nil {
		os.Exit(1)
	}
	port := readFirstLine(proxyPortFile(name))
	oa := []string{"-na", "Google Chrome", "--args",
		"--user-data-dir=" + filepath.Join(stateDir(), "chrome-"+name),
		"--proxy-server=socks5://127.0.0.1:" + port}
	execReplace(nil, "open", append(oa, args[1:]...)...)
}

// Our own LaunchAgent, for the proxy (Lima's autostart only covers the VM itself).
func proxyAgentLabel(name string) string { return "dotenv.vm-proxy." + name }
func proxyAgentPlist(name string) string {
	return filepath.Join(home(), "Library/LaunchAgents", proxyAgentLabel(name)+".plist")
}

// proxyAgentOff removes the LaunchAgent; false when there was none.
func proxyAgentOff(name string) bool {
	plist := proxyAgentPlist(name)
	if !exists(plist) {
		return false
	}
	_ = exec.Command("launchctl", "bootout", fmt.Sprintf("gui/%d/%s", os.Getuid(), proxyAgentLabel(name))).Run()
	_ = os.Remove(plist)
	return true
}

// proxyAgentXML is the LaunchAgent: `vm proxy ensure` at login and once a minute after.
// The interval is the half that matters — ensure is a no-op while the proxy is alive
// and replaces it once ServerAlive has turned a wedged one into a dead one, so after a
// sleep the proxy is back before you have noticed it was gone.
func proxyAgentXML(self, name, port, limaHome, logFile string) string {
	args := []string{self, "vm", "proxy", "ensure", name}
	if port != "" {
		args = append(args, port)
	}
	args = append(args, "--quiet")
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
`)
	fmt.Fprintf(&b, "  <key>Label</key><string>%s</string>\n  <key>ProgramArguments</key><array>\n", proxyAgentLabel(name))
	for _, a := range args {
		fmt.Fprintf(&b, "    <string>%s</string>\n", a)
	}
	// launchd starts jobs with a bare PATH — no Homebrew — and we need limactl.
	b.WriteString("  </array>\n  <key>EnvironmentVariables</key><dict>\n" +
		"    <key>PATH</key><string>/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>\n")
	if limaHome != "" {
		fmt.Fprintf(&b, "    <key>LIMA_HOME</key><string>%s</string>\n", limaHome)
	}
	fmt.Fprintf(&b, "  </dict>\n  <key>RunAtLoad</key><true/>\n  <key>StartInterval</key><integer>60</integer>\n"+
		"  <key>StandardErrorPath</key><string>%s</string>\n</dict></plist>\n", logFile)
	return b.String()
}

func proxyAutostart(args []string) {
	if runtime.GOOS != "darwin" {
		die("vm proxy autostart uses launchd — macOS only")
	}
	if len(args) == 0 {
		die("usage: vm proxy autostart <name> [port] | vm proxy autostart off <name>")
	}
	if args[0] == "off" {
		if len(args) < 2 {
			die("usage: vm proxy autostart off <name>")
		}
		if proxyAgentOff(args[1]) {
			fmt.Printf("==> vm: proxy autostart for '%s' off (the proxy itself keeps running — vm proxy stop %s)\n", args[1], args[1])
		} else {
			fmt.Printf("vm: no proxy autostart for '%s'\n", args[1])
		}
		return
	}
	name, port := args[0], ""
	if len(args) > 1 {
		port = args[1]
		if strings.Trim(port, "0123456789") != "" {
			die("usage: vm proxy autostart <name> [port]")
		}
	}
	if vmStatuses()[name] == "" {
		die("no such VM '%s' (vm ls)", name)
	}
	self, err := os.Executable()
	if err != nil {
		die("%v", err)
	}
	logFile := filepath.Join(stateDir(), "proxy-"+name+".log")
	_ = os.MkdirAll(stateDir(), 0o700)
	proxyAgentOff(name)
	plist := proxyAgentPlist(name)
	if err := writeFileAtomic(plist, []byte(proxyAgentXML(self, name, port, os.Getenv("LIMA_HOME"), logFile)), 0o644); err != nil {
		die("%v", err)
	}
	if run("launchctl", "bootstrap", fmt.Sprintf("gui/%d", os.Getuid()), plist) != nil {
		die("launchctl would not load %s", plist)
	}
	fmt.Printf("==> vm: proxy for '%s' now starts at login and is re-checked every minute\n"+
		"    (pair it with 'vm autostart %s' so the VM is there to proxy through;\n"+
		"     'vm proxy autostart off %s' undoes this, errors land in %s)\n", name, name, name, logFile)
}
