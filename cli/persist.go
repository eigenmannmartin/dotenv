package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const persistUsage = `dotenv-persist — keep logins (and tmux state) across VM rebuilds, by symlinking them
into the login store 'vm new' mounts from the Mac (path in ~/.config/dotenv/persist-dir).

  dotenv-persist              link everything (idempotent; ~/.zshrc runs it per shell)
  dotenv-persist status       what is kept, local, or not there yet
  dotenv-persist add PATH     also keep $HOME/PATH
  dotenv-persist unshare PATH stop keeping it and put the real file back
  dotenv-persist project DIR  keep a directory of the current repo (e.g. .backlog)

A tool that rewrites its credential by rename() replaces the symlink with a file; the
next run captures it again. The newer copy wins, the other is kept as .dotenv-bak.
`

// Relative to $HOME; a trailing / links the whole directory. Credential FILES only:
// op refuses a symlinked config dir, and SQLite (atuin history.db) corrupts on a mount.
var defaultPersistPaths = []string{
	".local/share/atuin/key",
	".local/share/atuin/session",
	".config/gh/hosts.yml",
	".config/git/identity",
	".config/dotenv/op-service-account-token",
	".runai/authentication.json",
	".runai/config.json",
	".config/argocd/config",
	".ssh/id_ed25519_vm",
	".ssh/id_ed25519_vm.pub",
}

// Used to be shared; `link` removes links to the store. Claude Code is per VM.
var retiredPersistPaths = []string{".claude/.credentials.json", ".claude.json", ".claude/projects/"}

func persistListFile() string { return filepath.Join(configDir(), "persist-paths") }

// materialiseList writes the defaults out as the list, once: a change to one path would
// otherwise drop or keep all the others.
func materialiseList() {
	if exists(persistListFile()) {
		return
	}
	head := "# Files kept in the login store by dotenv-persist, relative to $HOME.\n# A trailing / means link the whole directory.\n"
	_ = writeFileAtomic(persistListFile(), []byte(head+strings.Join(defaultPersistPaths, "\n")+"\n"), 0o644)
}

func persistPaths() []string {
	if b, err := os.ReadFile(persistListFile()); err == nil {
		return lines(string(b))
	}
	return defaultPersistPaths
}

func safeRel(rel string) bool {
	return rel != "" && !strings.HasPrefix(rel, "/") && !strings.Contains(rel, "..")
}

func linksTo(link, target string) bool {
	t, err := os.Readlink(link)
	return err == nil && t == target
}

// samePlace: a directory above is itself kept (`add DIR/`), so src and dst are one file.
func samePlace(src, dst string) bool {
	a, err := filepath.EvalSymlinks(filepath.Dir(src))
	if err != nil {
		return false
	}
	b, err := filepath.EvalSymlinks(filepath.Dir(dst))
	return err == nil && a == b
}

func mtime(p string) time.Time {
	if fi, err := os.Stat(p); err == nil {
		return fi.ModTime()
	}
	return time.Time{}
}

// move is rename that also works across filesystems — which is the normal case here,
// since the store is a mount.
func move(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	if err := run("mv", "--", src, dst); err != nil {
		return fmt.Errorf("could not move %s to %s", src, dst)
	}
	return nil
}

// linkOne replaces $HOME/rel with a symlink into the store, capturing a real file that
// is there first.
func linkOne(homeDir, store, entry string) {
	isDirEntry := strings.HasSuffix(entry, "/")
	rel := strings.TrimSuffix(entry, "/")
	if !safeRel(rel) {
		warn("skipping unsafe path '%s'", entry)
		return
	}
	src, dst := filepath.Join(homeDir, rel), filepath.Join(store, rel)
	if linksTo(src, dst) {
		return
	}
	_ = os.MkdirAll(filepath.Dir(dst), 0o755)
	_ = os.MkdirAll(filepath.Dir(src), 0o755)
	if samePlace(src, dst) { // linking would make the stored file a symlink to itself
		return
	}

	if _, err := os.Lstat(src); err == nil && !isSymlink(src) {
		var err error
		switch {
		case !exists(dst):
			err = move(src, dst) // first login: capture it
			fmt.Printf("  captured %s\n", rel)
		case !isDirEntry && mtime(src).After(mtime(dst)):
			// This VM has the newer credential — the normal case when a tool rotated it
			// by rename() and clobbered our symlink. Promote it, or we would quietly
			// restore the token the login just replaced.
			if err = move(dst, dst+".dotenv-bak"); err == nil {
				err = move(src, dst)
			}
			fmt.Printf("  captured newer %s (previous copy: %s.dotenv-bak)\n", rel, rel)
		default:
			// The stored copy is newer (or it is a directory, which cannot be merged).
			// Never throw the local one away silently.
			err = move(src, src+".dotenv-bak")
			fmt.Printf("  local %s kept as %s.dotenv-bak (stored copy is newer)\n", rel, rel)
		}
		if err != nil {
			warn("%v — %s left as it is", err, rel)
			return
		}
	} else {
		_ = os.Remove(src) // dangling or stale symlink
	}
	// A dangling symlink is intentional when neither side exists yet: the tool's first
	// write follows the link and lands in the store.
	if isDirEntry && !exists(dst) {
		_ = os.MkdirAll(dst, 0o755)
	}
	if err := os.Symlink(dst, src); err != nil {
		warn("could not link %s: %v", rel, err)
	}
}

func retireOne(homeDir, store, entry string) {
	rel := strings.TrimSuffix(entry, "/")
	src := filepath.Join(homeDir, rel)
	if linksTo(src, filepath.Join(store, rel)) {
		_ = os.Remove(src)
		fmt.Printf("  unshared %s (now VM-local; log in again on this VM)\n", rel)
	}
	removeFromList(rel)
}

// removeFromList drops rel (with or without a trailing /) from a materialised list.
// linkTmuxState keeps tmux-resurrect's saves in the store, so the terminal layout of a
// VM survives its rebuild. Per hostname: VMs sharing a store must not restore each
// other's sessions.
func linkTmuxState(homeDir, store, host string) {
	link := filepath.Join(homeDir, ".local/share/tmux/resurrect")
	target := filepath.Join(store, "tmux", host)
	if host == "" || linksTo(link, target) {
		return
	}
	if os.MkdirAll(target, 0o700) != nil || os.MkdirAll(filepath.Dir(link), 0o755) != nil {
		return
	}
	entries, _ := os.ReadDir(link)
	for _, e := range entries { // saves made before the link existed
		if dst := filepath.Join(target, e.Name()); !exists(dst) && !isSymlink(dst) {
			_ = move(filepath.Join(link, e.Name()), dst)
		}
	}
	if os.RemoveAll(link) == nil {
		_ = os.Symlink(target, link)
	}
}

func removeFromList(rel string) {
	b, err := os.ReadFile(persistListFile())
	if err != nil {
		return
	}
	var keep []string
	changed := false
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if t := strings.TrimSpace(l); t == rel || t == rel+"/" {
			changed = true
			continue
		}
		keep = append(keep, l)
	}
	if changed {
		_ = writeFileAtomic(persistListFile(), []byte(strings.Join(keep, "\n")+"\n"), 0o644)
	}
}

func persistMain(args []string) {
	cmd := "link"
	if len(args) > 0 {
		cmd = args[0]
	}
	if cmd == "-h" || cmd == "--help" {
		fmt.Print(persistUsage)
		return
	}
	dirFile := filepath.Join(configDir(), "persist-dir")
	store := readFirstLine(dirFile)
	if store == "" {
		// A plain Mac / devcontainer: nothing to do, not an error.
		if cmd == "status" {
			fmt.Printf("not kept — no %s (VM created with --logins none?)\n", dirFile)
		}
		return
	}
	if !isDir(store) {
		die("login store '%s' is not mounted — is the VM's mount up?", store)
	}
	arg := func(usage string) string {
		if len(args) < 2 {
			die("usage: dotenv-persist %s", usage)
		}
		rel := strings.TrimSuffix(args[1], "/")
		if !safeRel(rel) {
			die("'%s' must be a relative path and must not contain '..'", args[1])
		}
		return rel
	}
	h := home()

	switch cmd {
	case "link":
		// Shell starts overlap (tmux restore): the loser exits, a stale lock is taken over.
		lock := filepath.Join(configDir(), ".persist-lock")
		if fi, err := os.Stat(lock); err == nil && time.Since(fi.ModTime()) > time.Minute {
			_ = os.Remove(lock)
		}
		if os.Mkdir(lock, 0o755) != nil {
			return
		}
		defer os.Remove(lock)
		fmt.Printf("==> dotenv-persist: keeping logins in %s\n", store)
		for _, p := range retiredPersistPaths {
			retireOne(h, store, p)
		}
		for _, p := range persistPaths() {
			linkOne(h, store, p)
		}
		host, _ := os.Hostname()
		linkTmuxState(h, store, host)

	case "status":
		if strings.Contains(store, "/vm-logins.d/") {
			fmt.Printf("store: %s (this VM only)\n", store)
		} else {
			fmt.Printf("store: %s (shared with every VM that mounts it)\n", store)
		}
		fmt.Printf("%-46s %s\n", "PATH", "STATE")
		for _, p := range persistPaths() {
			rel := strings.TrimSuffix(p, "/")
			src, dst := filepath.Join(h, rel), filepath.Join(store, rel)
			state := "absent"
			switch {
			case (linksTo(src, dst) || samePlace(src, dst)) && exists(src):
				state = "kept"
			case linksTo(src, dst) || samePlace(src, dst):
				state = "kept (not created yet)"
			case exists(src):
				state = "LOCAL — run: dotenv-persist"
			}
			fmt.Printf("%-46s %s\n", rel, state)
		}

	case "add":
		arg("add <path relative to $HOME>")
		entry := args[1]
		materialiseList()
		found := false
		for _, p := range persistPaths() {
			found = found || p == entry
		}
		if !found {
			f, err := os.OpenFile(persistListFile(), os.O_APPEND|os.O_WRONLY, 0o644)
			if err != nil {
				die("%v", err)
			}
			fmt.Fprintln(f, entry)
			f.Close()
		}
		linkOne(h, store, entry)
		fmt.Printf("==> added %s to %s\n", entry, persistListFile())

	case "unshare":
		// For paths a tool turns out to reject as a symlink, and for anything you would
		// rather keep VM-local. The stored copy is moved back so nothing is lost.
		rel := arg("unshare <path relative to $HOME>")
		src, dst := filepath.Join(h, rel), filepath.Join(store, rel)
		if !isSymlink(src) {
			die("%s is not a kept symlink", rel)
		}
		_ = os.Remove(src)
		if exists(dst) {
			if err := move(dst, src); err != nil {
				die("%v", err)
			}
			fmt.Printf("==> moved %s out of the store and back into $HOME\n", rel)
		} else {
			fmt.Printf("==> removed the %s link (the store had nothing behind it)\n", rel)
		}
		if contains(defaultPersistPaths, rel) {
			materialiseList() // or the next link would put a default path straight back
		}
		removeFromList(rel)

	case "project":
		// Per-PROJECT state: move a directory out of the repo into the store and symlink
		// it back. Only needed when the repo lives INSIDE the VM — one on a `vm --mount`
		// is already on the Mac's disk.
		rel := arg("project <dir relative to the repo root>")
		root, err := out("git", "rev-parse", "--show-toplevel")
		if err != nil || root == "" {
			root, _ = os.Getwd()
		}
		src := filepath.Join(root, rel)
		dst := filepath.Join(store, "projects", filepath.Base(root), rel)
		if isSymlink(src) {
			t, _ := os.Readlink(src)
			fmt.Printf("==> %s is already kept (-> %s)\n", rel, t)
			return
		}
		if !exists(src) {
			die("no %s in %s", rel, root)
		}
		if exists(dst) {
			die("%s already exists — move or remove it first", dst)
		}
		_ = os.MkdirAll(filepath.Dir(dst), 0o755)
		if err := move(src, dst); err != nil {
			die("%v", err)
		}
		if err := os.Symlink(dst, src); err != nil {
			die("%v", err)
		}
		fmt.Printf("==> %s now lives in %s\n    it survives 'vm rm'; remember to gitignore %s if it should stay out of the repo\n", rel, dst, rel)

	default:
		die("unknown command '%s' (link|status|add|unshare|project)", cmd)
	}
}
