package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
)

const dxUsage = `dx — run a command inside the current repo's devcontainer. The agent (or you) stays
outside; git/build/test run in the container, and commits made there are signed and
pushed with whatever THIS box signs and pushes with:

  VM, forwarded agent   the 1Password agent on the Mac — the socket Lima forwarded
  VM, isolated (ai)     the VM's own key, through a local agent, + its own gh token

In every case the container gets a socket, never a key.

  dx git commit -m "msg"     signed. With 1Password that is a popup on the Mac — run
                             it in the FOREGROUND, or nobody is there to approve it
  dx git push
  dx npm test                or any project dependency available in the container
  dx --rebuild [cmd…]        recreate the container (after an agent-socket change)

Brings the container up on first use. Repos need a .devcontainer/ (copy dotenv's).
`

// dxAgentSock picks the agent socket to mount: a local agent holding the box's own key
// if that is what it signs with, else the forwarded one — even when that has no keys
// right now (1Password locked); a local agent would be empty for good.
func dxAgentSock() string {
	if isLocalKey(gitGet("user.signingkey")) {
		if s, err := selfOut("git-signing", "agent"); err == nil && isSocket(s) {
			return s
		}
	}
	if fwd := os.Getenv("SSH_AUTH_SOCK"); isSocket(fwd) {
		return fwd
	}
	return ""
}

func dxMain(args []string) {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Print(dxUsage)
		return
	}
	rebuild := false
	if len(args) > 0 && args[0] == "--rebuild" {
		rebuild, args = true, args[1:]
	}
	root, err := out("git", "rev-parse", "--show-toplevel")
	if err != nil || root == "" {
		die("not inside a git repo")
	}
	if !exists(root + "/.devcontainer") {
		die("no .devcontainer/ in %s — copy dotenv's as a template", root)
	}
	if !have("devcontainer") {
		die("devcontainer CLI missing (npm i -g @devcontainers/cli)")
	}

	sock := dxAgentSock()
	if sock != "" {
		os.Setenv("DEVCONTAINER_SSH_SOCK", sock)
	}
	// What devcontainer.json hands on to the container, for setup.sh: how this box
	// reaches GitHub, which agent key it signs with, who commits, and the git-signing
	// to do it with.
	os.Setenv("DEVCONTAINER_GIT_AUTH", authMode())
	os.Setenv("DEVCONTAINER_GIT_NAME", gitGet("user.name"))
	os.Setenv("DEVCONTAINER_GIT_EMAIL", gitGet("user.email"))
	if b := keyBlob(gitGet("user.signingkey")); b != "" {
		os.Setenv("DEVCONTAINER_SIGNING_KEY", b)
	}
	if self, err := selfPath(); err == nil {
		os.Setenv("DEVCONTAINER_DOTENV_TOOLS", self)
	}

	ids, _ := out("docker", "ps", "-q", "-f", "label=devcontainer.local_folder="+root)
	running, _, _ := strings.Cut(ids, "\n")

	// A forwarded agent's socket path is new for every ssh connection, but the container
	// keeps the one it was created with — which stops existing when that connection ends.
	// Signing and push then fail with "agent refused" for no visible reason, so say it.
	if running != "" && !rebuild {
		src, _ := out("docker", "inspect", "-f",
			`{{range .Mounts}}{{if eq .Destination "/ssh-agent"}}{{.Source}}{{end}}{{end}}`, running)
		if src != "" && src != sock && !isSocket(src) {
			how := "Recreate it with: dx --rebuild"
			if sock == "" {
				how = "This pane has no live one either — recreate it from a new pane with: dx --rebuild"
			}
			warn("this container was created under an earlier login — its SSH agent socket is gone,\n" +
				"    so signing and push will fail in it. " + how)
		}
	}

	up := []string{"up", "--workspace-folder", root}
	switch {
	case rebuild:
		warn("recreating the devcontainer for %s …", root)
		up = append(up, "--remove-existing-container")
	case running == "":
		warn("starting devcontainer for %s …", root)
	default:
		up = nil
	}
	if up != nil {
		if sock == "" { // docker will not create a container whose bind source is missing
			die("no SSH agent to give the container: SSH_AUTH_SOCK is not a live socket in this shell (an old tmux pane?) — open a new one, or run 'git-signing setup'")
		}
		c := exec.Command("devcontainer", up...)
		c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stderr, os.Stderr // our stdout is the command's
		if c.Run() != nil {
			die("devcontainer up failed (a container from an earlier login may point at an agent socket that is gone: dx --rebuild)")
		}
	}
	if len(args) == 0 {
		return
	}

	// This box's gh token, for this one command: gh and HTTPS git in the container use
	// it without it being written anywhere inside. Through the environment and
	// devcontainer.json's remoteEnv, not our argv — tmux-resurrect saves what a pane runs.
	if have("gh") {
		if tok, err := out("gh", "auth", "token"); err == nil && tok != "" {
			os.Setenv("DEVCONTAINER_GH_TOKEN", tok)
			if b, err := os.ReadFile(root + "/.devcontainer/devcontainer.json"); err == nil &&
				!strings.Contains(string(b), "DEVCONTAINER_GH_TOKEN") && authMode() == "https" {
				warn("this repo's devcontainer.json does not hand this box's gh token on, so push has none\n" +
					"    in the container — add: \"remoteEnv\": { \"GH_TOKEN\": \"${localEnv:DEVCONTAINER_GH_TOKEN}\" }")
			}
		}
	}
	execReplace(nil, "devcontainer", append([]string{"exec", "--workspace-folder", root, "--"}, args...)...)
}
