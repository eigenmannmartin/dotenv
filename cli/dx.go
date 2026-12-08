package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

const dxUsage = `dx — run a command inside the current repo's devcontainer. The agent (or you) stays
outside; git/build/test run in the container, and commits made there are signed and
pushed with whatever THIS box signs and pushes with:

  Mac (OrbStack)        the 1Password agent, via the engine's magic socket
  VM, forwarded agent   the same agent, one hop further — the socket Lima forwarded
  VM, isolated (ai)     the VM's own key, through a local agent, + its own gh token

In every case the container gets a socket, never a key.

  dx git commit -m "msg"     signed. With 1Password that is a popup on the Mac — run
                             it in the FOREGROUND, or nobody is there to approve it
  dx git push
  dx npm test                or any project dependency available in the container
  dx --rebuild [cmd…]        recreate the container (after an agent-socket change)

Brings the container up on first use. Repos need a .devcontainer/ (copy dotenv's).
`

const magicAgentSock = "/run/host-services/ssh-auth.sock"

// dxAgentSock decides where the container should find an SSH agent. OrbStack / Docker
// Desktop expose the Mac's agent at a fixed magic path ("" = devcontainer.json's
// default); a dockerd inside a Lima VM has no such path, but the agent socket forwarded
// into that VM is an ordinary file it CAN mount. An isolated VM has neither, and docker
// refuses to start a container whose bind source does not exist — so there we run a
// private agent holding the VM's own key at a fixed path.
func dxAgentSock() string {
	if isSocket(magicAgentSock) {
		return ""
	}
	fwd := os.Getenv("SSH_AUTH_SOCK")
	if isSocket(fwd) && len(agentKeys()) > 0 {
		return fwd
	}
	if s, err := selfOut("git-signing", "agent"); err == nil && isSocket(s) {
		return s
	}
	if isSocket(fwd) {
		return fwd // an agent with no keys: still mountable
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
	// How the container should reach GitHub — the same way this box does. setup.sh
	// reads it (as DOTENV_GIT_AUTH) when the container is created.
	os.Setenv("DEVCONTAINER_GIT_AUTH", authMode())

	ids, _ := out("docker", "ps", "-q", "-f", "label=devcontainer.local_folder="+root)
	running, _, _ := strings.Cut(ids, "\n")

	// A forwarded agent's socket path is new for every ssh session, but the container
	// keeps the one it was created with — which stops existing when that session ends.
	// Signing and push then fail with "agent refused" for no visible reason, so say it.
	if running != "" && !rebuild && sock != "" {
		src, _ := out("docker", "inspect", "-f",
			`{{range .Mounts}}{{if eq .Destination "/ssh-agent"}}{{.Source}}{{end}}{{end}}`, running)
		if src != "" && src != sock && !isSocket(src) {
			warn("this container was created under an earlier login — its SSH agent socket is gone,\n" +
				"    so signing and push will fail in it. Recreate it with: dx --rebuild")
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
		c := exec.Command("devcontainer", up...)
		c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stderr, os.Stderr // our stdout is the command's
		if c.Run() != nil {
			die("devcontainer up failed")
		}
	}
	if len(args) == 0 {
		return
	}

	// In a VM, the VM's gh token for this one command: `gh` and HTTPS git in the
	// container use it without it being written anywhere inside. Not on the Mac — there
	// the token is YOUR account's, and the container gets nothing but the agent socket.
	ea := []string{"exec", "--workspace-folder", root}
	if runtime.GOOS == "linux" && have("gh") {
		if tok, err := out("gh", "auth", "token"); err == nil && tok != "" {
			ea = append(ea, "--remote-env", "GH_TOKEN="+tok)
		}
	}
	execReplace(nil, "devcontainer", append(append(ea, "--"), args...)...)
}
