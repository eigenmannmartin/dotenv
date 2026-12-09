package main

// op forwarding: a VM reads 1Password through the Mac's op (Touch ID there) and holds no
// token. Each VM may read only what its scope on the Mac lists — no scope, no forwarding —
// and requests are confirmed on the Mac. The VM reaches `vm op-serve <name>` through a
// socket that its ssh connection forwards.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"
)

const opGuestSock = "/tmp/dotenv-op.sock"

func opScopeFile(name string) string { return filepath.Join(configDir(), "op-scope", name) }
func opHostSock(name string) string  { return filepath.Join(stateDir(), "op-"+name+".sock") }

type opRequest struct {
	Refs []string `json:"refs"`
	For  string   `json:"for,omitempty"` // what asks in the VM, and where: shown in the dialog
	Dir  string   `json:"dir,omitempty"`
}

type opReply struct {
	Values []string `json:"values,omitempty"`
	Error  string   `json:"error,omitempty"`
}

// A ref is op://vault/item[/section]/field[?attribute=…]; a scope entry is a ref, or
// op://vault[/item[/section]]/* for everything below. Printable characters only, without
// quotes or backslashes, so the dialog shows a ref as it is: no line separators, bidi or
// zero-width characters that make it read as another.
var (
	opRefRe   = regexp.MustCompile(`^op://[^/"\\]+(/[^/"\\]+){2,3}$`)
	opScopeRe = regexp.MustCompile(`^op://[^/"\\*]+(/[^/"\\*]+){0,2}/\*$`)
)

func printable(s string) bool {
	return len(s) <= 256 && strings.IndexFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) < 0
}

func validRef(ref string) bool { return printable(ref) && opRefRe.MatchString(ref) }

// opScope is what <name> may read, and from which account (an account=… line).
func opScope(name string) (scope []string, account string) {
	b, err := os.ReadFile(opScopeFile(name))
	if err != nil {
		return nil, ""
	}
	for _, l := range lines(string(b)) {
		if a, ok := strings.CutPrefix(l, "account="); ok {
			account = a
		} else {
			scope = append(scope, l)
		}
	}
	return scope, account
}

func inScope(ref string, scope []string) bool {
	if !validRef(ref) {
		return false
	}
	for _, p := range scope {
		if p == ref || strings.HasSuffix(p, "/*") && strings.HasPrefix(ref, strings.TrimSuffix(p, "*")) {
			return true
		}
	}
	return false
}

// vmOp shows or sets what <name> may read through the Mac's 1Password.
func vmOp(name string, args []string) {
	switch {
	case len(args) == 0:
		if s, a := opScope(name); len(s) > 0 {
			if a != "" {
				fmt.Println("account=" + a)
			}
			fmt.Println(strings.Join(s, "\n"))
		} else {
			fmt.Printf("'%s' reads nothing through this Mac's 1Password — vm op %s 'op://Vault/*' …\n", name, name)
		}
		return
	case len(args) == 1 && args[0] == "off":
		_ = os.Remove(opScopeFile(name))
		fmt.Printf("==> vm: '%s' reads nothing through this Mac's 1Password\n", name)
		return
	}
	st, ok := vmStatuses()[name]
	if !ok {
		die("no VM named '%s' (vm ls)", name)
	}
	for _, p := range args {
		if !validRef(p) && !(printable(p) && opScopeRe.MatchString(p)) {
			die("'%s' is neither an op:// ref nor op://vault[/item]/*", p)
		}
	}
	if o := recordOpts(name); o != nil && (o.agent == "off" || o.logins == "own") {
		warn("'%s' is isolated — anything running in it can ask for what this scope allows", name)
	}
	scope := strings.Join(args, "\n") + "\n"
	from := ""
	if a := os.Getenv("OP_ACCOUNT"); a != "" {
		scope, from = "account="+a+"\n"+scope, " from "+a
	}
	if err := writeFileAtomic(opScopeFile(name), []byte(scope), 0o600); err != nil {
		die("%v", err)
	}
	fmt.Printf("==> vm: '%s' may ask for %s%s — confirmed on this Mac\n", name, strings.Join(args, " "), from)
	if st == "Running" {
		// The ssh connection to the VM may predate the scope, or its socket in the VM may
		// be gone: drop the forward, and this command's own connection sets it up again.
		_ = quiet("ssh", sshArgs(name, "-O", "cancel", "lima-"+name)...)
		// A VM from before the template had it: without this its sshd refuses the forward
		// while a socket from a dropped connection is still there.
		_ = guestRun(name, `f=/etc/ssh/sshd_config.d/dotenv.conf; [ -e $f ] || { echo 'StreamLocalBindUnlink yes' | sudo tee $f >/dev/null && sudo systemctl reload ssh; }`)
	}
	fmt.Println("    in the VM: secrets get NAME | secrets read op://… | direnv use_op")
}

// opEnsure starts the helper for <name> when it has a scope and the helper is not up.
func opEnsure(name string) bool {
	sock := opHostSock(name)
	if s, _ := opScope(name); len(s) == 0 || len(sock) > 86 {
		return false
	}
	up := func() bool {
		c, err := net.Dial("unix", sock)
		if err == nil {
			c.Close()
		}
		return err == nil
	}
	if up() {
		return true
	}
	self, err := selfPath()
	if err != nil {
		return false
	}
	c := exec.Command(self, "vm", "op-serve", name)
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if c.Start() != nil {
		return false
	}
	_ = c.Process.Release()
	for i := 0; i < 20 && !up(); i++ {
		time.Sleep(50 * time.Millisecond)
	}
	return true
}

// opHelper is `vm op-serve <name>`: it answers one VM until that VM's scope is removed.
type opHelper struct {
	name    string
	turn    chan struct{}        // one request, and so one dialog, at a time
	waiting atomic.Int32         // requests queued for their turn
	granted map[string]time.Time // "Allow these for 10 minutes": ref → until
	under   string               // the scope those grants were given under
}

func opServe(name string) {
	sock := opHostSock(name)
	_ = os.MkdirAll(filepath.Dir(sock), 0o700)
	// One helper per VM: another started at the same moment leaves it to this one.
	lock, err := os.OpenFile(sock+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil || syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return
	}
	defer lock.Close()
	_ = os.Remove(sock)
	l, err := net.Listen("unix", sock)
	if err != nil {
		die("%v", err)
	}
	_ = os.Chmod(sock, 0o600)
	go func() {
		for range time.Tick(time.Minute) {
			if s, _ := opScope(name); len(s) == 0 {
				_ = os.Remove(sock)
				os.Exit(0)
			}
		}
	}()
	h := &opHelper{name: name, turn: make(chan struct{}, 1), granted: map[string]time.Time{}}
	for {
		c, err := l.Accept()
		if err != nil {
			os.Exit(1)
		}
		go func(c net.Conn) {
			defer c.Close()
			_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
			var req opRequest
			rep := opReply{Error: "bad request"}
			if json.NewDecoder(io.LimitReader(c, 64<<10)).Decode(&req) == nil {
				rep = h.serve(req, func() bool { return !hungUp(c) })
			}
			_ = c.SetWriteDeadline(time.Now().Add(10 * time.Second))
			_ = json.NewEncoder(c).Encode(rep)
		}(c)
	}
}

// hungUp: the requester went away (it sends nothing after its request).
func hungUp(c net.Conn) bool {
	_ = c.SetReadDeadline(time.Now().Add(time.Millisecond))
	n, err := c.Read(make([]byte, 1))
	var ne net.Error
	return n == 0 && !(errors.As(err, &ne) && ne.Timeout())
}

func (h *opHelper) serve(req opRequest, there func() bool) opReply {
	if h.waiting.Add(1) > 4 {
		h.waiting.Add(-1)
		return opReply{Error: "too many requests waiting on the Mac"}
	}
	select {
	case h.turn <- struct{}{}:
		h.waiting.Add(-1)
		defer func() { <-h.turn }()
	case <-time.After(2 * time.Minute):
		h.waiting.Add(-1)
		return opReply{Error: "the Mac is still busy with an earlier request"}
	}
	if !there() {
		return opReply{}
	}
	return h.answer(req, there)
}

func (h *opHelper) answer(req opRequest, there func() bool) opReply {
	refs := req.Refs
	scope, account := opScope(h.name)
	switch {
	case len(scope) == 0:
		return opReply{Error: fmt.Sprintf("'%s' has no 1Password scope on the Mac (vm op %s …)", h.name, h.name)}
	case len(refs) == 0: // secrets check
		return opReply{}
	case len(refs) > 64:
		return opReply{Error: "ask for at most 64 refs at once"}
	}
	for _, r := range refs {
		if !inScope(r, scope) {
			return opReply{Error: fmt.Sprintf("%s is outside the scope of '%s' (on the Mac: vm op %s)", r, h.name, h.name)}
		}
	}
	if realOp() == "" {
		return opReply{Error: "no 1Password CLI on the Mac (brew install --cask 1password-cli)"}
	}
	// A grant holds for the refs it was given for, under the scope it was given under.
	if under := account + "\n" + strings.Join(scope, "\n"); under != h.under {
		h.granted, h.under = map[string]time.Time{}, under
	}
	now := time.Now().Round(0) // the wall clock: time asleep counts
	for _, r := range refs {
		if !now.Before(h.granted[r]) {
			ok, ttl := opApprove(h.name, account, req)
			if !ok {
				return opReply{Error: "denied on the Mac"}
			}
			for _, r := range refs {
				h.granted[r] = now.Add(ttl)
			}
			break
		}
	}
	if !there() {
		return opReply{}
	}
	return opReadAll(account, refs)
}

// opApprove asks on the Mac; Deny is the default, and no answer in a minute is a no.
// The dialog: an alert that takes the keyboard — Return allows once, ⌘Return for 10
// minutes, Esc denies, Tab moves between the buttons (with Keyboard navigation on).
const opAlertJS = `ObjC.import('AppKit')
function run(argv) {
	const app = $.NSApplication.sharedApplication
	app.setActivationPolicy(1)
	const a = $.NSAlert.alloc.init
	a.messageText = argv[0]
	a.informativeText = argv[1]
	const key = $.NSImage.imageWithSystemSymbolNameAccessibilityDescription('key.fill', 'op')
	if (!key.isNil()) a.icon = key
	a.addButtonWithTitle('Allow once')
	const ten = a.addButtonWithTitle('Allow for 10 minutes')
	ten.keyEquivalent = '\r'
	ten.keyEquivalentModifierMask = 1 << 20
	a.addButtonWithTitle('Deny').keyEquivalent = '\x1b'
	a.window.level = 3
	app.activateIgnoringOtherApps(true)
	return ['Allow once', 'Allow for 10 minutes', 'Deny'][a.runModal - 1000]
}`

// Where the alert cannot run (an older macOS), the plain dialog with the same choices.
const opDialogAS = `on run argv
	activate
	display dialog (item 2 of argv) with title (item 1 of argv) buttons {"Deny", "Allow for 10 minutes", "Allow once"} default button "Allow once" cancel button "Deny" giving up after 80
end run`

func opApprove(name, account string, req opRequest) (bool, time.Duration) {
	shown := func(s string) string { // the VM's own words: one printable line
		if r := []rune(s); len(r) > 160 {
			s = string(r[:160]) + "…"
		}
		if !printable(s) {
			return "(unprintable)"
		}
		return s
	}
	what := "a secret"
	if len(req.Refs) > 1 {
		what = fmt.Sprintf("%d secrets", len(req.Refs))
	}
	title := fmt.Sprintf("op · %s wants %s", name, what)
	info := ""
	if req.For != "" {
		info += "via " + shown(req.For) + "\n"
	}
	if req.Dir != "" {
		info += "in " + shown(req.Dir) + "\n"
	}
	info += "\n" + strings.Join(req.Refs, "\n")
	if account != "" {
		info += "\n\nfrom " + account
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "osascript", "-l", "JavaScript", "-e", opAlertJS, title, info).Output()
	if err != nil && ctx.Err() == nil {
		b, _ = exec.CommandContext(ctx, "osascript", "-e", opDialogAS, title, info).Output()
	}
	switch s := string(b); {
	case ctx.Err() != nil:
	case strings.Contains(s, "Allow once"):
		return true, 0
	case strings.Contains(s, "Allow for 10 minutes"):
		return true, 10 * time.Minute
	}
	return false, 0
}

// opReadAll reads every ref with one op call, so at most one Touch ID prompt: op run puts
// them in the environment of `vm op-dump`, which prints them back.
func opReadAll(account string, refs []string) opReply {
	self, err := selfPath()
	if err != nil {
		return opReply{Error: err.Error()}
	}
	f, err := os.CreateTemp(stateDir(), "op-refs-")
	if err != nil {
		return opReply{Error: err.Error()}
	}
	defer os.Remove(f.Name())
	for i, r := range refs {
		fmt.Fprintf(f, "DOTENV_OP_%d=%s\n", i, r)
	}
	f.Close()
	a := []string{"run", "--no-masking", "--env-file=" + f.Name()}
	if account != "" {
		a = append(a, "--account", account)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, realOp(), append(a, "--", self, "vm", "op-dump", strconv.Itoa(len(refs)))...)
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "OP_ACCOUNT=") {
			cmd.Env = append(cmd.Env, e)
		}
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	var vals []string
	if err != nil || json.Unmarshal(b, &vals) != nil || len(vals) != len(refs) {
		msg := "op on the Mac failed"
		if l := strings.TrimSpace(strings.SplitN(stderr.String(), "\n", 2)[0]); l != "" {
			msg += ": " + l
		}
		return opReply{Error: msg}
	}
	return opReply{Values: vals}
}

// opDump runs under op run (opReadAll).
func opDump(n string) {
	k, _ := strconv.Atoi(n)
	vals := make([]string, k)
	for i := range vals {
		vals[i] = os.Getenv(fmt.Sprintf("DOTENV_OP_%d", i))
	}
	_ = json.NewEncoder(os.Stdout).Encode(vals)
}

// opFor is the command that asks, for the Mac's dialog.
var opFor string

// opSockMine: in a VM, the socket its ssh connection made for this user. One that another
// user put at that path (/tmp is shared) is not to be trusted.
func opSockMine() bool {
	fi, err := os.Lstat(opGuestSock)
	if runtime.GOOS != "linux" || err != nil || fi.Mode()&os.ModeSocket == 0 {
		return false
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Getuid() {
		warn("%s belongs to another user — not using it", opGuestSock)
		return false
	}
	return true
}

// opForwarded reads refs through the Mac, in a VM whose ssh connection forwards the helper.
// No refs: only check that the Mac answers.
func opForwarded(refs ...string) ([]string, error) {
	what := os.Getenv("DOTENV_OP_FOR") // use_op: the .envrc
	if what == "" {
		what = opFor
	}
	dir, _ := os.Getwd()
	c, err := net.DialTimeout("unix", opGuestSock, 2*time.Second)
	if err != nil {
		return nil, errors.New("the Mac's 1Password is not forwarded here — on the Mac: vm op <name> …")
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(6 * time.Minute))
	if err := json.NewEncoder(c).Encode(opRequest{Refs: refs, For: what, Dir: tilde(dir)}); err != nil {
		return nil, err
	}
	var r opReply
	if err := json.NewDecoder(c).Decode(&r); err != nil {
		return nil, errors.New("no answer from the Mac — on the Mac, vm op <name> shows the scope and forwards it again")
	}
	if r.Error != "" {
		return nil, errors.New(r.Error)
	}
	if len(r.Values) != len(refs) {
		return nil, errors.New("a short answer from the Mac")
	}
	return r.Values, nil
}
