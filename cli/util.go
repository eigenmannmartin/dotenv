package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// tool is the command we were started as; it prefixes every error message.
var tool = "dotenv-tools"

func die(format string, a ...any) {
	fmt.Fprintf(os.Stderr, tool+": "+format+"\n", a...)
	os.Exit(1)
}

func warn(format string, a ...any) { fmt.Fprintf(os.Stderr, tool+": "+format+"\n", a...) }

func isHelp(args []string) bool {
	return len(args) == 0 || args[0] == "-h" || args[0] == "--help"
}

func have(name string) bool { _, err := exec.LookPath(name); return err == nil }

// out runs a command and returns its trimmed stdout; stderr is discarded.
func out(name string, args ...string) (string, error) {
	b, err := exec.Command(name, args...).Output()
	return strings.TrimSpace(string(b)), err
}

// run runs a command attached to our own stdin/stdout/stderr.
func run(name string, args ...string) error { return runEnv(nil, name, args...) }

// shQuote makes s one word for a POSIX shell.
func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// runEnv is run with extra NAME=value pairs in the child's environment.
func runEnv(env []string, name string, args ...string) error {
	c := exec.Command(name, args...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	c.Env = append(os.Environ(), env...)
	return c.Run()
}

// quiet runs a command with no output at all and reports only whether it succeeded.
func quiet(name string, args ...string) bool { return exec.Command(name, args...).Run() == nil }

// exitCode runs a command silently and returns its exit status (-1 if it never ran).
func exitCode(env []string, name string, args ...string) int {
	c := exec.Command(name, args...)
	c.Env = append(os.Environ(), env...)
	err := c.Run()
	if err == nil {
		return 0
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode()
	}
	return -1
}

// execReplace replaces this process, so the command owns the terminal and its exit
// status is ours. Used wherever the bash scripts used `exec`.
func execReplace(env []string, name string, args ...string) {
	path, err := exec.LookPath(name)
	if err != nil {
		die("%s not found", name)
	}
	err = syscall.Exec(path, append([]string{name}, args...), mergeEnv(os.Environ(), env))
	die("could not run %s: %v", name, err)
}

// mergeEnv is base with the names in extra replaced. execve passes a name given twice on
// as it is, and a Go program such as op reads the first; ours has to win, as with exec.Cmd.
func mergeEnv(base, extra []string) []string {
	res := make([]string, 0, len(base)+len(extra))
	for _, b := range base {
		name, _, _ := strings.Cut(b, "=")
		replaced := false
		for _, e := range extra {
			replaced = replaced || strings.HasPrefix(e, name+"=")
		}
		if !replaced {
			res = append(res, b)
		}
	}
	return append(res, extra...)
}

// selfPath is the real binary. On macOS os.Executable is the symlink we were started
// through (vm), and that would read the tool name we put in front as a subcommand.
func selfPath() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(p)
}

// selfRun runs another of our own commands as a subprocess — for the places where one
// tool uses another best-effort and must survive it failing.
func selfRun(silent bool, name string, args ...string) error {
	self, err := selfPath()
	if err != nil {
		return err
	}
	c := exec.Command(self, append([]string{name}, args...)...)
	if !silent {
		c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	}
	return c.Run()
}

func selfOut(name string, args ...string) (string, error) {
	self, err := selfPath()
	if err != nil {
		return "", err
	}
	return out(self, append([]string{name}, args...)...)
}

func home() string {
	h, err := os.UserHomeDir()
	if err != nil {
		die("no home directory: %v", err)
	}
	return h
}

func xdg(env, def string) string {
	if v := os.Getenv(env); v != "" {
		return v
	}
	return filepath.Join(home(), def)
}

func configDir() string { return filepath.Join(xdg("XDG_CONFIG_HOME", ".config"), "dotenv") }
func stateDir() string  { return filepath.Join(xdg("XDG_STATE_HOME", ".local/state"), "dotenv") }
func dataDir() string   { return filepath.Join(xdg("XDG_DATA_HOME", ".local/share"), "dotenv") }

// exists follows symlinks: a dangling link does not exist.
func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func isDir(p string) bool { fi, err := os.Stat(p); return err == nil && fi.IsDir() }

func isSymlink(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode()&os.ModeSymlink != 0
}

func isSocket(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode()&os.ModeSocket != 0
}

func isTTY(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// lines returns the non-empty lines of s with comments (#…) and whitespace stripped.
func lines(s string) []string {
	var res []string
	for _, l := range strings.Split(s, "\n") {
		if i := strings.Index(l, "#"); i >= 0 {
			l = l[:i]
		}
		if l = strings.TrimSpace(l); l != "" {
			res = append(res, l)
		}
	}
	return res
}

// readFirstLine returns the first line of a file, trimmed, or "".
func readFirstLine(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	s, _, _ := strings.Cut(string(b), "\n")
	return strings.TrimSpace(s)
}

// writeFileAtomic writes next to the target and renames over it, so a reader never
// sees half a file and a symlink at the target is replaced rather than written through.
// The temp file is created exclusively, so a link planted under its name is not followed.
func writeFileAtomic(p string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(p)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, p)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

// writeBelow is writeFileAtomic for a file under a directory someone else can write to
// (a login store is mounted writable into its VMs): it refuses to reach the file
// through a symlink, which could point anywhere on this machine.
func writeBelow(root, rel string, data []byte, mode os.FileMode) error {
	if err := checkBelow(root, rel); err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(root, rel), data, mode)
}

// checkBelow is what writeBelow would refuse, without writing.
func checkBelow(root, rel string) error {
	cur := root
	for _, part := range strings.Split(filepath.Dir(rel), string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		switch {
		case os.IsNotExist(err):
			return nil // not there yet, and neither is anything below it
		case err != nil:
			return err
		case fi.Mode()&os.ModeSymlink != 0:
			return fmt.Errorf("%s is a symlink — not writing through it", cur)
		case !fi.IsDir():
			return fmt.Errorf("%s is not a directory", cur)
		}
	}
	if p := filepath.Join(root, rel); isDir(p) && !isSymlink(p) {
		return fmt.Errorf("%s is a directory", p)
	}
	return nil
}
