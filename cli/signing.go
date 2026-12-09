package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const signingUsage = `git-signing — SSH commit signing and git auth for this box.

  git-signing setup [--force]       pick the mode below and wire it
  git-signing setup --agent [PAT]   sign through the SSH agent, with the key matching PAT
  git-signing setup --local         sign with a key of this box's own
  git-signing auth [--ssh|--https]  how git reaches GitHub (setup runs this too)
  git-signing status
  git-signing agent                 (for dx) a local agent holding this box's key

  forwarded agent   sign and push over SSH with your 1Password key; the approval prompt
                    is on the Mac and no key enters the VM.
  no agent          an isolated VM (ai): its own key, ~/.ssh/id_ed25519_vm, kept in the
                    VM's login store — register the .pub on GitHub once. Push is HTTPS
                    with the box's gh token; git@github.com: remotes are rewritten.

PAT defaults to $DOTENV_SIGNING_KEY, then "github", matched against the agent's key
names (the 1Password item title). A devcontainer gets an agent socket from dx, never a key.
`

const (
	insteadKey = "url.https://github.com/.insteadOf"
	credKey    = "credential.https://github.com.helper"
)

func sshDir() string       { return filepath.Join(home(), ".ssh") }
func localKeyPath() string { return filepath.Join(sshDir(), "id_ed25519_vm") }

// ~/.gitconfig is copied into devcontainers (VS Code does it on every attach) under
// another user and home. So what we write there names no path of this box: the agent
// key as a key:: literal, our files ~/-relative — git expands both itself.
const (
	localKeyConf = "~/.ssh/id_ed25519_vm"
	signersConf  = "~/.ssh/allowed_signers"
)

// expandHome resolves a ~/ config path the way git does, for checks of our own.
func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home(), p[2:])
	}
	return p
}

// isLocalKey: user.signingkey names this box's own key (either spelling).
func isLocalKey(v string) bool { return v != "" && expandHome(v) == localKeyPath() }

// literalKey turns a public key line into the key:: form of user.signingkey.
func literalKey(pubLine string) string {
	f := strings.Fields(pubLine)
	if len(f) < 2 {
		return ""
	}
	return "key::" + f[0] + " " + f[1]
}

// keyBlob is the base64 blob of a user.signingkey value: from a key:: literal, or read
// from a .pub file. "" for a private key path or anything unreadable.
func keyBlob(v string) string {
	if strings.HasPrefix(v, "key::") {
		if f := strings.Fields(v[5:]); len(f) >= 2 {
			return f[1]
		}
		return ""
	}
	if strings.HasSuffix(v, ".pub") {
		if f := strings.Fields(readFirstLine(expandHome(v))); len(f) >= 2 {
			return f[1]
		}
	}
	return ""
}

// showKey shortens a key:: literal for display (an RSA one is ~700 characters).
func showKey(v string) string {
	if f := strings.Fields(strings.TrimPrefix(v, "key::")); strings.HasPrefix(v, "key::") && len(f) >= 2 {
		return fmt.Sprintf("key::%s %.16s… (through the agent)", f[0], f[1])
	}
	return v
}

// unportable names the settings of ours that hold an absolute path ("" when none).
func unportable() string {
	var bad []string
	if k := gitGet("user.signingkey"); filepath.IsAbs(k) {
		bad = append(bad, "user.signingkey")
	}
	if filepath.IsAbs(gitGet("gpg.ssh.allowedSignersFile")) {
		bad = append(bad, "gpg.ssh.allowedSignersFile")
	}
	return strings.Join(bad, ", ")
}

// makePortable rewrites what earlier versions wrote as absolute paths: a .pub becomes
// the key:: literal, this box's key and allowed_signers their ~/ spelling. A path that
// is not ours, or a .pub that is gone, stays (doctor reports it).
func makePortable() {
	k := gitGet("user.signingkey")
	switch {
	case isLocalKey(k) && k != localKeyConf:
		gitSet("user.signingkey", localKeyConf)
	case filepath.IsAbs(k) && strings.HasSuffix(k, ".pub"):
		if lit := literalKey(readFirstLine(k)); lit != "" {
			gitSet("user.signingkey", lit)
		}
	}
	if a := gitGet("gpg.ssh.allowedSignersFile"); a != signersConf && expandHome(a) == expandHome(signersConf) {
		gitSet("gpg.ssh.allowedSignersFile", signersConf)
	}
}

func gitSet(args ...string) {
	_ = exec.Command("git", append([]string{"config", "--global"}, args...)...).Run()
}

// gitGet reads the global config WITH includes: handed --global, git reads
// ~/.gitconfig alone, and the identity in a VM lives in an included file.
func gitGet(key string) string {
	v, _ := out("git", "config", "--global", "--includes", "--get", key)
	return v
}

var keyLine = regexp.MustCompile(`^(ssh-|ecdsa-|sk-)`)

// agentKeys returns the public key lines the SSH agent offers (none if no agent).
func agentKeys() []string {
	s, _ := out("ssh-add", "-L")
	var res []string
	for _, l := range strings.Split(s, "\n") {
		if keyLine.MatchString(l) {
			res = append(res, l)
		}
	}
	return res
}

// pickKey chooses the agent key whose name contains pat (case-insensitive) or which pat
// is (its blob, or a pasted "type blob [name]"), or the only key there is. ok is false
// when several keys are offered and none matches.
func pickKey(keys []string, pat string) (string, bool) {
	pf := strings.Fields(pat)
	for _, k := range keys {
		f := strings.Fields(k)
		if len(f) < 2 {
			continue
		}
		if f[1] == pat || (len(pf) >= 2 && pf[0] == f[0] && pf[1] == f[1]) ||
			strings.Contains(strings.ToLower(strings.Join(f[2:], " ")), strings.ToLower(pat)) {
			return k, true
		}
	}
	if len(keys) == 1 {
		return keys[0], true
	}
	return "", false
}

// trustKey makes our own signatures verifiable locally (git log --show-signature).
// Appends, never rewrites: the file may hold other people's keys.
func trustKey(pubLine string) {
	email := gitGet("user.email")
	f := strings.Fields(pubLine)
	if email == "" || len(f) < 2 {
		return
	}
	blob := f[0] + " " + f[1]
	signers := expandHome(signersConf)
	b, _ := os.ReadFile(signers)
	if !strings.Contains(string(b), blob) {
		fh, err := os.OpenFile(signers, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			fmt.Fprintf(fh, "%s %s\n", email, blob)
			fh.Close()
		}
	}
	if a := gitGet("gpg.ssh.allowedSignersFile"); a == "" || expandHome(a) == signers {
		gitSet("gpg.ssh.allowedSignersFile", signersConf)
	}
}

func setupAgent(pat string) {
	keys := agentKeys()
	if len(keys) == 0 {
		die("no keys in the SSH agent (SSH_AUTH_SOCK=%s) — unlock 1Password on the Mac, or use --local", os.Getenv("SSH_AUTH_SOCK"))
	}
	key, ok := pickKey(keys, pat)
	if !ok {
		warn("no agent key matches '%s'. The agent offers:", pat)
		for _, k := range keys {
			f := strings.Fields(k)
			fmt.Fprintf(os.Stderr, "  %s %s\n", f[0], strings.Join(f[2:], " "))
		}
		die("pick one with: git-signing setup --agent <part of its name>")
	}
	gitSet("gpg.format", "ssh")
	// The key itself, not a file holding it: signing goes to whatever agent is there,
	// and a devcontainer that got a copy of ~/.gitconfig (and an agent) signs too.
	gitSet("user.signingkey", literalKey(key))
	// What earlier versions pointed user.signingkey at; nothing reads it any more.
	_ = os.Remove(filepath.Join(sshDir(), "signing_key.pub"))
	// An inherited op-ssh-sign setting would point git at a Mac-only program.
	gitSet("--unset", "gpg.ssh.program")
	trustKey(key)
	f := strings.Fields(key)
	fmt.Printf("==> git-signing: signing through the SSH agent with: %s %.16s… %s\n", f[0], f[1], strings.Join(f[2:], " "))
}

func setupLocal() {
	key := localKeyPath()
	host, _ := os.Hostname()
	host, _, _ = strings.Cut(host, ".")
	fresh := false
	// Link the login store FIRST. A rebuilt VM whose store already holds this box's key
	// must find it here — generating before linking would mint a second key and then
	// promote it over the one GitHub already trusts, because it is the newer file.
	if err := selfRun(true, "dotenv-persist", "link"); err != nil && !exists(key) {
		die("the login store is not available, and it may already hold this box's key — not making a second one (dotenv-persist status)")
	}
	// link also exits 0 when another pass holds its lock, having linked nothing.
	if store := readFirstLine(filepath.Join(configDir(), "persist-dir")); store != "" && contains(persistPaths(), ".ssh/id_ed25519_vm") {
		kept := filepath.Join(store, ".ssh/id_ed25519_vm")
		for i := 0; i < 20 && !exists(key) && exists(kept); i++ {
			time.Sleep(250 * time.Millisecond)
			_ = selfRun(true, "dotenv-persist", "link")
		}
		if !exists(key) && exists(kept) {
			die("the login store holds this box's key, but it is not linked here (another dotenv-persist running?) — run 'dotenv-persist', then try again")
		}
	}
	if !exists(key) {
		// exists() follows links, so this is also the "dotenv-persist left a link to a
		// key that does not exist yet" case; ssh-keygen must not write through that.
		_ = os.Remove(key)
		_ = os.Remove(key + ".pub")
		if run("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", host, "-f", key) != nil {
			die("ssh-keygen could not create %s", key)
		}
		fresh = true
	}
	// Reused from the store by a rebuilt VM: the private half is what was kept, so
	// derive the public one rather than trust a stale or missing copy.
	if fi, err := os.Stat(key + ".pub"); err != nil || fi.Size() == 0 {
		pub, err := out("ssh-keygen", "-y", "-f", key)
		if err != nil {
			die("could not read %s", key)
		}
		_ = os.Remove(key + ".pub")
		_ = os.WriteFile(key+".pub", []byte(pub+"\n"), 0o644)
	}
	// And again, to capture a key just made: a VM deleted before the next shell start
	// would otherwise take a key GitHub already trusts with it.
	_ = selfRun(true, "dotenv-persist", "link")
	b, _ := os.ReadFile(key + ".pub")
	pub := strings.TrimSpace(string(b))
	gitSet("gpg.format", "ssh")
	// The PRIVATE key path, not the .pub: given a public key git's signer looks for the
	// private half in an agent, and this mode exists precisely because there is none.
	gitSet("user.signingkey", localKeyConf)
	gitSet("--unset", "gpg.ssh.program")
	trustKey(pub)
	if fresh {
		fmt.Println("==> git-signing: made this box a signing key of its own")
	} else {
		fmt.Printf("==> git-signing: signing with this box's own key (%s)\n", key)
	}
	fmt.Printf(`
    %s

    For 'Verified' on GitHub, add it there once as a SIGNING key:
      gh ssh-key add %s.pub --type signing --title "%s"
    (or github.com > Settings > SSH and GPG keys > New SSH key > Key type: Signing Key).
`, pub, key, host)
	if readFirstLine(filepath.Join(configDir(), "persist-dir")) != "" {
		fmt.Println("    It is kept in this VM's login store, so a rebuild reuses it.")
	}
}

// ---- auth ----------------------------------------------------------------------------

// authMode is "https" when SSH-style GitHub remotes are rewritten to HTTPS. That
// rewrite is also the marker of the mode — nothing else to keep in sync.
func authMode() string {
	v, _ := out("git", "config", "--global", "--get-all", insteadKey)
	for _, l := range strings.Split(v, "\n") {
		if l == "git@github.com:" {
			return "https"
		}
	}
	return "ssh"
}

func ghHasToken() bool {
	if os.Getenv("GH_TOKEN") != "" || os.Getenv("GITHUB_TOKEN") != "" {
		return true
	}
	return have("gh") && quiet("gh", "auth", "token")
}

func doAuth(mode string) {
	if mode == "" {
		// DOTENV_GIT_AUTH is how a devcontainer is told what the box around it uses; it
		// has an agent socket either way, so the agent test alone would always say ssh.
		mode = os.Getenv("DOTENV_GIT_AUTH")
		switch {
		case mode == "ssh" || mode == "https":
		case gitGet("user.signingkey") != "":
			mode = authMode() // set up already: an agent that is empty right now changes nothing
		default:
			mode = map[bool]string{true: "ssh", false: "https"}[len(agentKeys()) > 0]
		}
	}
	// Only the two rewrites we add — any other insteadOf of yours stays.
	gitSet("--unset-all", insteadKey, `^(git@github\.com:|ssh://git@github\.com/)$`)
	if mode == "ssh" {
		// First contact with github.com would otherwise stop on a host-key question,
		// which an unattended push cannot answer.
		_ = os.MkdirAll(sshDir(), 0o700)
		kh := filepath.Join(sshDir(), "known_hosts")
		b, _ := os.ReadFile(kh)
		if !strings.Contains("\n"+string(b), "\ngithub.com ") && have("ssh-keyscan") {
			if scan, err := out("ssh-keyscan", "-t", "ed25519,rsa", "github.com"); err == nil && scan != "" {
				if fh, err := os.OpenFile(kh, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
					fmt.Fprintln(fh, scan)
					fh.Close()
				}
			}
		}
		fmt.Println("==> git-signing: git reaches GitHub over SSH, through the agent")
		return
	}
	gitSet("--add", insteadKey, "git@github.com:")
	gitSet("--add", insteadKey, "ssh://git@github.com/")
	gh, err := exec.LookPath("gh")
	if err != nil {
		warn("no gh here — install it (dev profile) or push will ask for a password")
		return
	}
	// What `gh auth setup-git` writes, minus its insistence on being logged in first:
	// the helper is consulted at push time, so it may be wired before the login — and
	// inside a devcontainer the token only ever arrives per command, from dx.
	gitSet("--unset-all", credKey)
	gitSet("--add", credKey, "")
	gitSet("--add", credKey, "!"+gh+" auth git-credential")
	if ghHasToken() {
		fmt.Println("==> git-signing: git reaches GitHub over HTTPS with this box's gh token")
		return
	}
	if os.Getenv("DOTENV_GIT_AUTH") != "" { // a devcontainer: nothing to log in to here
		fmt.Println("==> git-signing: git reaches GitHub over HTTPS — dx passes the box's gh token per command")
		return
	}
	fmt.Print(`==> git-signing: git will reach GitHub over HTTPS — log gh in to finish:
      gh auth login          (or: secrets login gh)
    Give this box a token of its own — a fine-grained one, limited to the
    repositories it works on — rather than one another machine also holds.
`)
}

// localAgent runs a private ssh-agent at a FIXED path, holding this box's own key, for
// a box with no forwarded agent. dx bind-mounts the socket into a devcontainer: the
// container can then sign with the key without the key ever being in it.
func localAgent() string {
	if !have("ssh-agent") {
		die("ssh-agent is not installed")
	}
	_ = os.MkdirAll(stateDir(), 0o700)
	sock := filepath.Join(stateDir(), "agent.sock")
	env := []string{"SSH_AUTH_SOCK=" + sock}
	rc := exitCode(env, "ssh-add", "-l") // 0 has keys, 1 none, 2 nothing listening
	if rc != 0 && rc != 1 {
		_ = os.Remove(sock) // never started, or lost to a reboot
		if !quiet("ssh-agent", "-a", sock) {
			die("could not start an ssh-agent at %s", sock)
		}
		rc = 1
	}
	if rc == 1 && exists(localKeyPath()) {
		c := exec.Command("ssh-add", "-q", localKeyPath())
		c.Env = append(os.Environ(), env...)
		_ = c.Run()
	}
	return sock
}

func signingMain(args []string) {
	if isHelp(args) {
		fmt.Print(signingUsage)
		return
	}
	if !have("git") {
		die("git is not installed")
	}
	switch args[0] {
	case "setup":
		mode, force := "", false
		pat := os.Getenv("DOTENV_SIGNING_KEY")
		if pat == "" {
			pat = "github"
		}
		rest := args[1:]
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--agent":
				mode = "agent"
				if i+1 < len(rest) && !strings.HasPrefix(rest[i+1], "-") {
					i++
					pat = rest[i]
				}
			case "--local":
				mode = "local"
			case "--force":
				force = true
			default:
				die("unknown option '%s' (setup [--agent [PATTERN] | --local] [--force])", rest[i])
			}
		}
		if !have("ssh-keygen") {
			die("ssh-keygen is not installed")
		}
		if cur := gitGet("user.signingkey"); mode == "" && !force && cur != "" {
			if unportable() != "" {
				makePortable()
				cur = gitGet("user.signingkey")
			}
			fmt.Printf("==> git-signing: already set up (%s) — 'git-signing setup --force' to redo\n", showKey(cur))
			return
		}
		_ = os.MkdirAll(sshDir(), 0o700)
		if mode == "" {
			mode = map[bool]string{true: "agent", false: "local"}[len(agentKeys()) > 0]
		}
		if mode == "agent" {
			setupAgent(pat)
		} else {
			setupLocal()
		}
		gitSet("commit.gpgsign", "true")
		gitSet("tag.gpgsign", "true")
		if gitGet("user.email") == "" {
			warn("note — no git identity here yet (user.email); commits fail until there is one")
		}
		// Auth follows signing: a box that signs through the agent pushes through it,
		// and one with its own key pushes with its own token.
		switch {
		case os.Getenv("DOTENV_GIT_AUTH") != "":
			doAuth("")
		case mode == "agent":
			doAuth("ssh")
		default:
			doAuth("https")
		}

	case "auth":
		switch {
		case len(args) == 1:
			doAuth("")
		case args[1] == "--ssh":
			doAuth("ssh")
		case args[1] == "--https":
			doAuth("https")
		default:
			die("unknown option '%s' (auth [--ssh|--https])", args[1])
		}

	case "agent":
		fmt.Println(localAgent()) // the socket path and nothing else

	case "status":
		key := gitGet("user.signingkey")
		or := func(v, def string) string {
			if v == "" {
				return def
			}
			return v
		}
		fmt.Printf("format:   %s\n", gitGet("gpg.format"))
		fmt.Printf("key:      %s\n", or(showKey(key), "none"))
		fmt.Printf("signer:   %s\n", or(gitGet("gpg.ssh.program"), "ssh-keygen (git default)"))
		fmt.Printf("commits:  %s\n", or(gitGet("commit.gpgsign"), "false"))
		fmt.Printf("identity: %s <%s>\n", gitGet("user.name"), gitGet("user.email"))
		if authMode() == "https" {
			if ghHasToken() {
				fmt.Println("auth:     https, gh token")
			} else {
				fmt.Println("auth:     https — but gh is not logged in (gh auth login)")
			}
		} else {
			fmt.Printf("auth:     ssh, %d key(s) in the agent\n", len(agentKeys()))
		}
		if key != "" && !strings.HasPrefix(key, "key::") && !exists(expandHome(key)) {
			fmt.Printf("          (!) %s does not exist — run: git-signing setup --force\n", key)
		}
		if u := unportable(); u != "" {
			fmt.Printf("          (!) %s: an absolute path, wrong in a devcontainer — run: git-signing setup\n", u)
		}

	default:
		die("unknown command '%s' (setup|auth|status|agent)", args[0])
	}
}
