package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

const secretsUsage = `secrets — 1Password values as env vars and logins, resolved when needed and never
written to disk. The map is ~/.config/dotenv/secrets.env: NAME=op://vault/item/field.

  secrets run -- terraform apply     run a command with every ref exported
  secrets shell                      a subshell with them exported
  secrets get GH_TOKEN               print one value
  secrets read op://vault/item/field print the value of any ref
  secrets export                     eval-able 'export …' lines
  secrets login atuin|gh|all         drive a tool's login with them
  secrets token                      paste this box's service-account token (hidden)
  secrets ls | secrets check | secrets install

In a VM, op is either the Mac's — 'vm op <name> op://Vault/*' on the Mac lets it read
that, each request confirmed there — or a service-account token in
~/.config/dotenv/op-service-account-token ('vm new --op-token op://…' fills it). The
op command follows suit: op read/run/inject work either way (op --help).
`

func refsFile() string    { return filepath.Join(configDir(), "secrets.env") }
func opTokenFile() string { return filepath.Join(configDir(), "op-service-account-token") }

type secretRef struct{ name, ref string }

var refLine = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)=(op://.*)$`)

// parseRefs keeps the NAME=op://… lines only; comments and blanks are dropped.
func parseRefs(content string) []secretRef {
	var res []secretRef
	for _, l := range strings.Split(content, "\n") {
		if m := refLine.FindStringSubmatch(strings.TrimRight(l, "\r")); m != nil {
			res = append(res, secretRef{m[1], m[2]})
		}
	}
	return res
}

func needRefs() []secretRef {
	b, err := os.ReadFile(refsFile())
	if err != nil {
		die("no %s — write NAME=op://vault/item/field lines there", refsFile())
	}
	refs := parseRefs(string(b))
	if len(refs) == 0 {
		die("no active refs in %s (every line commented out?)", refsFile())
	}
	return refs
}

func refFor(refs []secretRef, name string) string {
	for _, r := range refs {
		if r.name == name {
			return r.ref
		}
	}
	return ""
}

// The signed apt repo rather than a pinned zip: op refuses to talk to the service when
// it falls too far behind the server, so it needs to update with the system.
const installOpLinux = `set -eu
sudo=""; [ "$(id -u)" -ne 0 ] && sudo="sudo"
case "$(uname -m)" in
  x86_64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) echo "unsupported arch $(uname -m)" >&2; exit 1 ;;
esac
$sudo install -d -m 0755 /usr/share/keyrings
curl -sSf https://downloads.1password.com/linux/keys/1password.asc \
  | $sudo gpg --dearmor --yes --output /usr/share/keyrings/1password-archive-keyring.gpg
printf 'deb [arch=%s signed-by=/usr/share/keyrings/1password-archive-keyring.gpg] https://downloads.1password.com/linux/debian/%s stable main\n' \
  "$arch" "$arch" | $sudo tee /etc/apt/sources.list.d/1password.list >/dev/null
$sudo apt-get update -qq
$sudo env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq 1password-cli
`

func installOp() {
	if realOp() != "" {
		v, _ := out(realOp(), "--version")
		fmt.Printf("==> secrets: %s already installed\n", v)
		return
	}
	var err error
	switch {
	case have("apt-get"):
		err = run("sh", "-c", installOpLinux)
	default:
		die("no apt-get — install op from 1password.com/downloads/command-line")
	}
	if err != nil {
		die("installing the 1Password CLI failed")
	}
	v, _ := out(realOp(), "--version")
	fmt.Printf("==> secrets: %s installed\n", v)
}

// opEnv is the service-account token, for op alone: not in our own environment, so
// gh, atuin and whatever `secrets run` starts do not inherit it.
var opEnv []string

func opOut(args ...string) (string, error) {
	c := exec.Command(realOp(), args...)
	c.Env = append(os.Environ(), opEnv...)
	b, err := c.Output()
	return strings.TrimSpace(string(b)), err
}

// opRun is `op run` around a command, which must not see op's own token either.
func opRun(cmd ...string) {
	a := []string{"run", "--env-file=" + refsFile(), "--"}
	if len(opEnv) > 0 {
		a = append(a, "env", "-u", "OP_SERVICE_ACCOUNT_TOKEN")
	}
	execReplace(opEnv, realOp(), append(a, cmd...)...)
}

// forwarded: no token here, and the Mac's op answers instead (opfwd.go).
var forwarded bool

// needOp makes sure op exists and finds the service-account token for it.
func needOp() {
	if os.Getenv("OP_SERVICE_ACCOUNT_TOKEN") == "" && !exists(opTokenFile()) && opSockMine() {
		forwarded = true
		return
	}
	if realOp() == "" && runtime.GOOS == "linux" && os.Getenv("OP_SERVICE_ACCOUNT_TOKEN") == "" && !exists(opTokenFile()) {
		die("no 1Password here — on the Mac, vm op <name> 'op://Vault/*' forwards its 1Password; or 'secrets token' for a service account")
	}
	if realOp() == "" {
		// On stderr: the first call may be a $(secrets read …) whose stdout is the value.
		stdout := os.Stdout
		os.Stdout = os.Stderr
		fmt.Println("==> secrets: op missing — installing")
		installOp()
		os.Stdout = stdout
	}
	// op aborts with a cryptic message here. Older VMs may still carry this link from
	// when the config directory was shared; say what to do instead.
	if isSymlink(filepath.Join(xdg("XDG_CONFIG_HOME", ".config"), "op")) {
		die("~/.config/op is a symlink and op refuses to use it — run: dotenv-persist unshare .config/op")
	}
	if os.Getenv("OP_SERVICE_ACCOUNT_TOKEN") != "" {
		return
	}
	b, err := os.ReadFile(opTokenFile())
	if err != nil {
		return
	}
	if tok := strings.Join(strings.Fields(string(b)), ""); tok != "" {
		opEnv = []string{"OP_SERVICE_ACCOUNT_TOKEN=" + tok}
	} else {
		warn("%s is empty — falling back to interactive op auth", opTokenFile())
	}
}

// readRefs resolves refs in one go: through the Mac, one confirmation for all of them.
func readRefs(refs ...string) ([]string, error) {
	if forwarded {
		return opForwarded(refs...)
	}
	vals := make([]string, len(refs))
	for i, r := range refs {
		v, err := opOut("read", r)
		if err != nil {
			return nil, fmt.Errorf("could not read %s", r)
		}
		vals[i] = v
	}
	return vals, nil
}

// tryRead resolves a ref, treating "not in your vault" as a soft miss.
func tryRead(ref string) string {
	v, _ := readRefs(ref)
	if len(v) == 0 {
		return ""
	}
	return v[0]
}

// withRefs runs a command with every ref exported: op run, or through the Mac.
func withRefs(refs []secretRef, cmd ...string) {
	if !forwarded {
		opRun(cmd...)
	}
	r := make([]string, len(refs))
	for i, x := range refs {
		r[i] = x.ref
	}
	vals, err := readRefs(r...)
	if err != nil {
		die("%v", err)
	}
	env := make([]string, len(refs))
	for i, x := range refs {
		env[i] = x.name + "=" + vals[i]
	}
	execReplace(env, cmd[0], cmd[1:]...)
}

func loginAtuin(refs []secretRef) {
	if !have("atuin") {
		fmt.Println("  atuin not installed — skipped")
		return
	}
	var want []string
	for _, n := range []string{"ATUIN_USERNAME", "ATUIN_PASSWORD", "ATUIN_KEY"} {
		ref := refFor(refs, n)
		if ref == "" {
			die("atuin: no %s ref in %s", n, refsFile())
		}
		want = append(want, ref)
	}
	vals, err := readRefs(want...)
	if err != nil {
		die("atuin: %v", err)
	}
	// -p puts the password on argv for the duration of the call; atuin reads it from
	// the tty otherwise, which cannot be piped. Logged in already: atuin says so, exit 0.
	if run("atuin", "login", "-u", vals[0], "-p", vals[1], "-k", vals[2]) != nil {
		die("atuin login failed")
	}
	_ = run("atuin", "sync")
	fmt.Println("  atuin: ok")
}

func loginGh(refs []secretRef) {
	if !have("gh") {
		fmt.Println("  gh not installed — skipped")
		return
	}
	ref := refFor(refs, "GH_TOKEN")
	if ref == "" {
		die("gh: no GH_TOKEN ref in %s", refsFile())
	}
	tok := tryRead(ref)
	if tok == "" {
		die("gh: 1Password returned nothing for %s", ref)
	}
	// --with-token reads stdin, so the token never reaches argv or the environment.
	c := exec.Command("gh", "auth", "login", "--with-token")
	c.Stdin, c.Stdout, c.Stderr = strings.NewReader(tok), os.Stdout, os.Stderr
	if c.Run() != nil {
		die("gh auth login failed")
	}
	_ = run("gh", "auth", "setup-git")
	// On a box with no SSH agent this is also what makes SSH-style remotes work: they
	// get rewritten to HTTPS, where the token just stored answers for them.
	_ = selfRun(true, "git-signing", "auth")
	fmt.Println("  gh: ok")
}

// readToken reads from the terminal with echo off, or from a pipe (`op read … | secrets
// token`) — never from an argument, which `ps` and shell history would both see.
func readToken() string {
	if isTTY(os.Stdin) {
		fmt.Fprint(os.Stderr, "1Password service-account token (input hidden): ")
		stty := func(arg string) {
			c := exec.Command("stty", arg)
			c.Stdin = os.Stdin
			_ = c.Run()
		}
		stty("-echo")
		defer func() { stty("echo"); fmt.Fprintln(os.Stderr) }()
	}
	l, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.Join(strings.Fields(l), "")
}

func secretsMain(args []string) {
	opFor = strings.TrimSpace("secrets " + strings.Join(args, " "))
	if isHelp(args) {
		fmt.Print(secretsUsage)
		return
	}
	switch args[0] {
	case "install":
		installOp()

	case "token":
		tok := readToken()
		if tok == "" {
			die("no token given — nothing changed")
		}
		if !strings.HasPrefix(tok, "ops_") {
			warn("that does not look like a service-account token (they start with ops_) — saving it anyway")
		}
		// Renamed over the target, so a dotenv-persist symlink is replaced by a real 0600
		// file — which the link pass below captures like any other rotated credential.
		if err := writeFileAtomic(opTokenFile(), []byte(tok+"\n"), 0o600); err != nil {
			die("%v", err)
		}
		_ = selfRun(true, "dotenv-persist", "link")
		fmt.Printf("==> secrets: token saved to %s\n", opTokenFile())
		needOp()
		if runEnv(opEnv, realOp(), "whoami") != nil {
			die("saved, but 1Password rejected it — check the token and run 'secrets token' again")
		}

	case "check":
		needOp()
		switch {
		case forwarded:
			fmt.Println("auth:  the Mac's 1Password, forwarded ('vm op' on the Mac sets what this VM may read)")
			if _, err := opForwarded(); err != nil {
				die("%v", err)
			}
		case len(opEnv) > 0 || os.Getenv("OP_SERVICE_ACCOUNT_TOKEN") != "":
			fmt.Println("auth:  service account token")
		default:
			fmt.Printf("auth:  user account (op will prompt; 'secrets token' avoids that)\n")
		}
		if !forwarded && runEnv(opEnv, realOp(), "whoami") != nil {
			die("op is not authenticated")
		}
		if b, err := os.ReadFile(refsFile()); err == nil {
			fmt.Printf("refs:  %d in %s\n", len(parseRefs(string(b))), refsFile())
		} else {
			fmt.Printf("refs:  none (%s missing)\n", refsFile())
		}

	case "ls", "list":
		for _, r := range needRefs() {
			fmt.Printf("%s -> %s\n", r.name, r.ref)
		}

	case "get":
		if len(args) < 2 {
			die("usage: secrets get <NAME>")
		}
		needOp()
		ref := refFor(needRefs(), args[1])
		if ref == "" {
			die("no ref named '%s' in %s", args[1], refsFile())
		}
		printRefs(ref)

	case "read":
		if len(args) != 2 || !strings.HasPrefix(args[1], "op://") {
			die("usage: secrets read op://vault/item/field")
		}
		needOp()
		printRefs(args[1])

	case "run":
		needOp()
		needRefs()
		cmd := args[1:]
		if len(cmd) > 0 && cmd[0] == "--" {
			cmd = cmd[1:]
		}
		if len(cmd) == 0 {
			die("usage: secrets run -- <command> [args…]")
		}
		withRefs(needRefs(), cmd...)

	case "shell":
		needOp()
		refs := needRefs()
		sh := os.Getenv("SHELL")
		if sh == "" {
			sh = "/bin/sh"
		}
		fmt.Printf("==> secrets: subshell with %d refs exported (exit to drop them)\n", len(refs))
		withRefs(refs, sh)

	case "export":
		// For `eval "$(secrets export)"`. Values land in your interactive environment
		// and get inherited by everything you start from it — prefer `secrets run`.
		// With NAME=op://… pairs (direnv's use_op): those, read in one go.
		var refs []secretRef
		for _, p := range args[1:] {
			n, r, _ := strings.Cut(p, "=")
			switch {
			case n == "OP_ACCOUNT":
				os.Setenv(n, r)
				fmt.Printf("export OP_ACCOUNT='%s'\n", strings.ReplaceAll(r, "'", `'\''`))
			case refLine.MatchString(p):
				refs = append(refs, secretRef{name: n, ref: r})
			default:
				die("'%s' is not NAME=op://…", p)
			}
		}
		needOp()
		if len(args) == 1 {
			warn("values will stay in this shell's environment; prefer 'secrets run'")
			refs = needRefs()
		}
		r := make([]string, len(refs))
		for i, x := range refs {
			r[i] = x.ref
		}
		vals, err := readRefs(r...)
		if err != nil {
			die("%v", err)
		}
		for i, x := range refs {
			fmt.Printf("export %s='%s'\n", x.name, strings.ReplaceAll(vals[i], "'", `'\''`))
		}

	case "login":
		needOp()
		refs := needRefs()
		target := "all"
		if len(args) > 1 {
			target = args[1]
		}
		switch target {
		case "atuin":
			loginAtuin(refs)
		case "gh":
			loginGh(refs)
		case "all":
			loginAtuin(refs)
			loginGh(refs)
		default:
			die("unknown target '%s' (atuin|gh|all)", target)
		}
		// Fold the fresh credential files into the store, so this happens once.
		_ = selfRun(true, "dotenv-persist", "link")

	default:
		die("unknown command '%s' (try: secrets --help)", args[0])
	}
}

func printRefs(ref string) {
	v, err := readRefs(ref)
	if err != nil {
		die("%v", err)
	}
	fmt.Println(v[0])
}
