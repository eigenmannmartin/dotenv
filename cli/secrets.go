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

const secretsUsage = `secrets — pull values out of 1Password into env vars and login prompts.

The map lives in ~/.config/dotenv/secrets.env: plain NAME=op://vault/item/field lines,
no secret values, safe to read. Refs are resolved at the moment you need them, so
nothing is written to disk or left in your shell.

  secrets run -- terraform apply     run a command with every ref exported
  secrets shell                      a subshell with them exported
  secrets get GH_TOKEN               print one value (careful: that is stdout)
  secrets export                     eval-able 'export …' lines
  secrets login atuin|gh|all         drive a tool's login with them
  secrets token                      paste this box's service-account token (hidden)
  secrets ls | secrets check | secrets install

Auth in a headless VM: op cannot use Touch ID or the desktop app there, so use a
1Password service account. Its token goes in ~/.config/dotenv/op-service-account-token
(0600) — 'secrets token' puts it there without it touching argv or shell history, and
'vm new --op-token op://…' on the Mac does the same from 1Password itself. The file is
kept in the VM's login store: one paste for all shared-login VMs, one PER VM for an
isolated (ai) box — give each of those its own service account.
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
	if have("op") {
		v, _ := out("op", "--version")
		fmt.Printf("==> secrets: %s already installed\n", v)
		return
	}
	var err error
	switch {
	case runtime.GOOS == "darwin":
		if !have("brew") {
			die("install Homebrew first, or grab the CLI from 1password.com/downloads/command-line")
		}
		err = run("brew", "install", "--cask", "1password-cli")
	case have("apt-get"):
		err = run("sh", "-c", installOpLinux)
	default:
		die("no apt-get — install op from 1password.com/downloads/command-line")
	}
	if err != nil {
		die("installing the 1Password CLI failed")
	}
	v, _ := out("op", "--version")
	fmt.Printf("==> secrets: %s installed\n", v)
}

// needOp makes sure op exists and hands it the service-account token — in OUR
// environment only, from where it reaches op and nothing in your shell.
func needOp() {
	if !have("op") {
		fmt.Println("==> secrets: op missing — installing")
		installOp()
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
		os.Setenv("OP_SERVICE_ACCOUNT_TOKEN", tok)
	} else {
		warn("%s is empty — falling back to interactive op auth", opTokenFile())
	}
}

// tryRead resolves a ref, treating "not in your vault" as a soft miss.
func tryRead(ref string) string { v, _ := out("op", "read", ref); return v }

func loginAtuin(refs []secretRef) {
	if !have("atuin") {
		fmt.Println("  atuin not installed — skipped")
		return
	}
	var vals [3]string
	for i, n := range []string{"ATUIN_USERNAME", "ATUIN_PASSWORD", "ATUIN_KEY"} {
		ref := refFor(refs, n)
		if ref == "" {
			die("atuin: no %s ref in %s", n, refsFile())
		}
		if vals[i] = tryRead(ref); vals[i] == "" {
			die("atuin: 1Password returned nothing for %s", ref)
		}
	}
	// The session file is what "logged in" actually means, and it is the artifact
	// dotenv-persist keeps.
	data := os.Getenv("ATUIN_DATA_DIR")
	if data == "" {
		data = filepath.Join(home(), ".local/share/atuin")
	}
	if fi, err := os.Stat(filepath.Join(data, "session")); err == nil && fi.Size() > 0 {
		fmt.Println("  atuin already logged in — syncing")
	} else if run("atuin", "login", "-u", vals[0], "-p", vals[1], "-k", vals[2]) != nil {
		// -p puts the password on argv for the duration of the call; atuin reads it
		// from the tty otherwise, which cannot be piped. One command, in your own VM.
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
		if run("op", "whoami") != nil {
			die("saved, but 1Password rejected it — check the token and run 'secrets token' again")
		}

	case "check":
		needOp()
		if os.Getenv("OP_SERVICE_ACCOUNT_TOKEN") != "" {
			fmt.Println("auth:  service account token")
		} else {
			fmt.Printf("auth:  user account (op will prompt; 'secrets token' avoids that)\n")
		}
		if run("op", "whoami") != nil {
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
		execReplace(nil, "op", "read", ref)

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
		execReplace(nil, "op", append([]string{"run", "--env-file=" + refsFile(), "--"}, cmd...)...)

	case "shell":
		needOp()
		refs := needRefs()
		sh := os.Getenv("SHELL")
		if sh == "" {
			sh = "/bin/sh"
		}
		fmt.Printf("==> secrets: subshell with %d refs exported (exit to drop them)\n", len(refs))
		execReplace(nil, "op", "run", "--env-file="+refsFile(), "--", sh)

	case "export":
		// For `eval "$(secrets export)"`. Values land in your interactive environment
		// and get inherited by everything you start from it — prefer `secrets run`.
		needOp()
		warn("values will stay in this shell's environment; prefer 'secrets run'")
		for _, r := range needRefs() {
			v, err := out("op", "read", r.ref)
			if err != nil {
				die("could not read %s", r.ref)
			}
			fmt.Printf("export %s='%s'\n", r.name, strings.ReplaceAll(v, "'", `'\''`))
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
