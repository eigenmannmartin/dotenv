package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const maintUsage = `dotenv-maint — keep a box current. Runs in the box itself; 'vm update' / 'vm doctor'
on the Mac fan this out over every running VM.

  dotenv-maint update               pull the dotfiles and apply them (installs whatever
                                    a feature gained since this box was built)
  dotenv-maint update --system      …and upgrade the system packages (apt)
  dotenv-maint update --clean       …and free disk afterwards
  dotenv-maint clean                just the disk: apt caches, old journals, dangling
                                    docker layers, then hand freed blocks back to the Mac
  dotenv-maint status               dotfiles, disk, updates, logins, signing

Security updates need none of this: Ubuntu's cloud images run unattended-upgrades on
their own. 'status' says when a kernel update is waiting on a restart.
`

// sudo prefixes a command with sudo when we are not root and sudo exists.
func sudo(args ...string) *exec.Cmd {
	if os.Getuid() != 0 && have("sudo") {
		args = append([]string{"sudo"}, args...)
	}
	c := exec.Command(args[0], args[1:]...)
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	return c
}

// repoDir is the checkout chezmoi applies from. `chezmoi source-path` is <repo>/home
// (.chezmoiroot), so the working tree is what git says encloses it.
func repoDir() string {
	src, err := out("chezmoi", "source-path")
	if err != nil || src == "" {
		return ""
	}
	top, _ := out("git", "-C", src, "rev-parse", "--show-toplevel")
	return top
}

func maintDotfiles() {
	if !have("chezmoi") {
		die("chezmoi is not installed — bootstrap this box with install.sh first")
	}
	if repo := repoDir(); repo != "" {
		before, _ := out("git", "-C", repo, "rev-parse", "--short", "HEAD")
		// --ff-only: a checkout with local commits or edits is someone's work in
		// progress. Say so and apply what is there, rather than merge into it.
		if quiet("git", "-C", repo, "pull", "--ff-only", "--quiet") {
			after, _ := out("git", "-C", repo, "rev-parse", "--short", "HEAD")
			if before == after {
				fmt.Printf("==> dotfiles: already current (%s)\n", after)
			} else {
				fmt.Printf("==> dotfiles: %s -> %s\n", before, after)
			}
		} else {
			warn("could not fast-forward %s (offline, or local changes) — applying it as it is", repo)
		}
	}
	// Same rule as install.sh: --force only where chezmoi could not have asked anyway.
	args := []string{"apply"}
	if tty, err := os.Open("/dev/tty"); err != nil {
		args = append(args, "--force")
	} else {
		tty.Close()
	}
	if run("chezmoi", args...) != nil {
		die("chezmoi apply failed")
	}
}

func maintSystem() {
	if !have("apt-get") {
		fmt.Println("==> system: no apt here — on the Mac this is 'brew upgrade'")
		return
	}
	fmt.Println("==> system: apt upgrade")
	if sudo("apt-get", "update", "-qq").Run() != nil {
		die("apt-get update failed")
	}
	if sudo("env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "-y", "-qq",
		"-o", "Dpkg::Options::=--force-confdef", "-o", "Dpkg::Options::=--force-confold",
		"upgrade", "--with-new-pkgs").Run() != nil {
		die("apt-get upgrade failed")
	}
}

func freeKiB(path string) int64 {
	var st syscall.Statfs_t
	if syscall.Statfs(path, &st) != nil {
		return 0
	}
	return int64(st.Bavail) * int64(st.Bsize) / 1024
}

func maintClean() {
	before := freeKiB("/")
	if have("apt-get") {
		_ = sudo("env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "-y", "-qq", "autoremove", "--purge").Run()
		_ = sudo("apt-get", "clean").Run()
	}
	silent := func(c *exec.Cmd) { c.Stdout, c.Stderr = nil, nil; _ = c.Run() }
	if have("journalctl") {
		silent(sudo("journalctl", "--vacuum-time=14d"))
	}
	// Dangling images, stopped containers, unused networks and build cache. Not --all
	// and not --volumes: tagged images and volumes are things you may still want.
	if have("docker") && quiet("docker", "info") {
		silent(exec.Command("docker", "system", "prune", "-f"))
	}
	// A VM's disk is a sparse file on the Mac that only ever grows. Deleting files in
	// the guest does not shrink it; discarding the freed blocks does.
	if have("fstrim") {
		silent(sudo("fstrim", "-a"))
	}
	after := freeKiB("/")
	fmt.Printf("==> clean: freed %d MiB, %d GiB free on /\n", (after-before)/1024, after/1048576)
}

func maintStatus() {
	row := func(k, v string) { fmt.Printf("  %-13s %s\n", k, v) }
	host, _ := os.Hostname()
	row("host:", host)
	if repo := repoDir(); repo != "" {
		v, _ := out("git", "-C", repo, "log", "-1", "--format=%h %cs %s")
		if len(v) > 70 {
			v = v[:70]
		}
		behind := "could not check for updates"
		if quiet("git", "-C", repo, "fetch", "--quiet") {
			if n, err := out("git", "-C", repo, "rev-list", "--count", "HEAD..@{upstream}"); err == nil {
				behind = "current"
				if n != "0" {
					behind = n + " behind — dotenv-maint update"
				}
			}
		}
		row("dotfiles:", v+" ("+behind+")")
	} else {
		row("dotfiles:", "no chezmoi source found")
	}
	var st syscall.Statfs_t
	if syscall.Statfs("/", &st) == nil && st.Blocks > 0 {
		gib := func(blocks uint64) float64 { return float64(blocks) * float64(st.Bsize) / (1 << 30) }
		row("disk /:", fmt.Sprintf("%.1f GiB free of %.1f GiB", gib(st.Bavail), gib(st.Blocks)))
	}
	if have("apt") {
		s, _ := out("apt", "list", "--upgradable")
		if n := strings.Count(s, "/"); n == 0 {
			row("packages:", "up to date (as of the last apt update)")
		} else {
			row("packages:", strconv.Itoa(n)+" upgradable — dotenv-maint update --system")
		}
		if exists("/var/run/reboot-required") {
			row("restart:", "NEEDED (kernel/libc update) — vm stop + vm start from the Mac")
		}
	}
	if store := readFirstLine(filepath.Join(configDir(), "persist-dir")); store == "" {
		row("logins:", "local to this box")
	} else if strings.Contains(store, "/vm-logins.d/") {
		row("logins:", "this VM only ("+store+")")
	} else {
		row("logins:", "shared with other VMs ("+store+")")
	}
	if n := len(agentKeys()); n > 0 {
		row("ssh agent:", fmt.Sprintf("forwarded, %d key(s)", n))
	} else {
		row("ssh agent:", "none")
	}
	if key := gitGet("user.signingkey"); key != "" && gitGet("commit.gpgsign") == "true" {
		row("signing:", "on ("+key+")")
	} else {
		row("signing:", "off — git-signing setup")
	}
}

func maintMain(args []string) {
	if isHelp(args) {
		fmt.Print(maintUsage)
		return
	}
	// ~/.local/bin is where chezmoi lives on a box bootstrapped by install.sh, and a
	// command run over ssh does not necessarily have it on PATH.
	os.Setenv("PATH", filepath.Join(home(), ".local/bin")+":"+os.Getenv("PATH"))
	switch args[0] {
	case "update":
		system, clean := false, false
		for _, a := range args[1:] {
			switch a {
			case "--system":
				system = true
			case "--clean":
				clean = true
			default:
				die("unknown option '%s' (update [--system] [--clean])", a)
			}
		}
		maintDotfiles()
		if system {
			maintSystem()
		}
		if clean {
			maintClean()
		}
		if exists("/var/run/reboot-required") {
			fmt.Println("==> a restart is needed to finish (vm stop + vm start from the Mac)")
		}
	case "clean":
		maintClean()
	case "status":
		maintStatus()
	default:
		die("unknown command '%s' (update|clean|status)", args[0])
	}
}
