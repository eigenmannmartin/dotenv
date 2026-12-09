package main

// op forwarding: a VM reads 1Password through the Mac's op (Touch ID there) and holds no
// token. Each VM may read only what its scope on the Mac lists — no scope, no forwarding —
// and every request is confirmed on the Mac. The VM reaches `vm op-serve <name>` through a
// socket that its ssh connection forwards.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

const opGuestSock = "/tmp/dotenv-op.sock"

func opScopeFile(name string) string { return filepath.Join(configDir(), "op-scope", name) }
func opHostSock(name string) string  { return filepath.Join(stateDir(), "op-"+name+".sock") }

type opRequest struct {
	Refs []string `json:"refs"`
}

type opReply struct {
	Values []string `json:"values,omitempty"`
	Error  string   `json:"error,omitempty"`
}

// A ref, op://vault/item[/section]/field[?attribute=…]: no quotes, backslashes or
// control characters, so it can go into the dialog as it is.
var opRefRe = regexp.MustCompile(`^op://[^/"\\\x00-\x1f\x7f]+(/[^/"\\\x00-\x1f\x7f]+){2,3}$`)

func opScope(name string) []string {
	b, err := os.ReadFile(opScopeFile(name))
	if err != nil {
		return nil
	}
	return lines(string(b))
}

// inScope: each pattern is a ref, or a prefix that ends in *.
func inScope(ref string, scope []string) bool {
	if !opRefRe.MatchString(ref) {
		return false
	}
	for _, p := range scope {
		if p == ref || strings.HasSuffix(p, "*") && strings.HasPrefix(ref, strings.TrimSuffix(p, "*")) {
			return true
		}
	}
	return false
}

// vmOp shows or sets what <name> may read through the Mac's 1Password.
func vmOp(name string, args []string) {
	switch {
	case len(args) == 0:
		if s := opScope(name); len(s) > 0 {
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
	for _, p := range args {
		if !strings.HasPrefix(p, "op://") || strings.ContainsAny(p, "\"\\\n") {
			die("'%s' is not an op:// ref, nor a prefix ending in *", p)
		}
	}
	if o := recordOpts(name); o != nil && (o.agent == "off" || o.logins == "own") {
		warn("'%s' is isolated — anything running in it can ask for what this scope allows", name)
	}
	if err := writeFileAtomic(opScopeFile(name), []byte(strings.Join(args, "\n")+"\n"), 0o600); err != nil {
		die("%v", err)
	}
	fmt.Printf("==> vm: '%s' may ask for %s — each request is confirmed on this Mac\n", name, strings.Join(args, " "))
	// A VM from before the template had it: without this its sshd refuses the forward
	// while a socket from a dropped connection is still there.
	if vmStatuses()[name] == "Running" {
		_ = guestRun(name, `f=/etc/ssh/sshd_config.d/dotenv.conf; [ -e $f ] || { echo 'StreamLocalBindUnlink yes' | sudo tee $f >/dev/null && sudo systemctl reload ssh; }`)
	}
	fmt.Printf("    in the VM: secrets get NAME | secrets read op://… | direnv use_op (from the next 'vm ssh %s')\n", name)
}

// opEnsure starts the helper for <name> when it has a scope and the helper is not up.
func opEnsure(name string) bool {
	if len(opScope(name)) == 0 || len(opHostSock(name)) > 86 {
		return false
	}
	if c, err := net.Dial("unix", opHostSock(name)); err == nil {
		c.Close()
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
	for i := 0; i < 20 && !isSocket(opHostSock(name)); i++ {
		time.Sleep(50 * time.Millisecond)
	}
	return true
}

// opServe answers one VM until its scope is removed (vm op <name> off, vm rm).
func opServe(name string) {
	sock := opHostSock(name)
	_ = os.MkdirAll(filepath.Dir(sock), 0o700)
	_ = os.Remove(sock)
	l, err := net.Listen("unix", sock)
	if err != nil {
		die("%v", err)
	}
	_ = os.Chmod(sock, 0o600)
	go func() {
		for range time.Tick(time.Minute) {
			if !exists(opScopeFile(name)) {
				_ = os.Remove(sock)
				os.Exit(0)
			}
		}
	}()
	var mu sync.Mutex
	var until time.Time // "Allow for 10 minutes"
	for {
		c, err := l.Accept()
		if err != nil {
			os.Exit(1)
		}
		go func(c net.Conn) {
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(3 * time.Minute))
			var req opRequest
			var rep opReply
			if err := json.NewDecoder(io.LimitReader(c, 64<<10)).Decode(&req); err != nil {
				rep.Error = "bad request"
			} else {
				mu.Lock() // one dialog at a time
				rep = opAnswer(name, req.Refs, &until)
				mu.Unlock()
			}
			_ = json.NewEncoder(c).Encode(rep)
		}(c)
	}
}

func opAnswer(name string, refs []string, until *time.Time) opReply {
	if len(refs) == 0 || len(refs) > 64 {
		return opReply{Error: "ask for 1 to 64 refs"}
	}
	scope := opScope(name)
	for _, r := range refs {
		if !inScope(r, scope) {
			return opReply{Error: fmt.Sprintf("%s is outside the scope of '%s' (on the Mac: vm op %s)", r, name, name)}
		}
	}
	if !have("op") {
		return opReply{Error: "no 1Password CLI on the Mac (brew install --cask 1password-cli)"}
	}
	if time.Now().After(*until) {
		ok, ttl := opApprove(name, refs)
		if !ok {
			return opReply{Error: "denied on the Mac"}
		}
		*until = time.Now().Add(ttl)
	}
	vals := make([]string, len(refs))
	for i, r := range refs {
		b, err := exec.Command("op", "read", "--no-newline", r).Output()
		if err != nil {
			return opReply{Error: "op read " + r + " failed on the Mac"}
		}
		vals[i] = string(b)
	}
	return opReply{Values: vals}
}

// opApprove asks on the Mac; Deny is the default, and no answer in a minute is a no.
func opApprove(name string, refs []string) (bool, time.Duration) {
	q := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace
	script := `display dialog "VM '` + q(name) + `' asks for:\n\n` + q(strings.Join(refs, "\n")) +
		`" with title "1Password for a VM" buttons {"Deny", "Allow for 10 minutes", "Allow once"}` +
		` default button "Deny" cancel button "Deny" giving up after 60 with icon caution`
	b, err := exec.Command("osascript", "-e", script).Output()
	switch s := string(b); {
	case err != nil || strings.Contains(s, "gave up:true"):
		return false, 0
	case strings.Contains(s, "button returned:Allow once"):
		return true, 0
	case strings.Contains(s, "button returned:Allow for 10 minutes"):
		return true, 10 * time.Minute
	}
	return false, 0
}

// opForwarded reads refs through the Mac, in a VM whose ssh connection forwards the helper.
func opForwarded(refs ...string) ([]string, error) {
	c, err := net.DialTimeout("unix", opGuestSock, 2*time.Second)
	if err != nil {
		return nil, errors.New("the Mac's 1Password is not forwarded here — on the Mac: vm op <name> …, then vm ssh <name>")
	}
	defer c.Close()
	if err := json.NewEncoder(c).Encode(opRequest{Refs: refs}); err != nil {
		return nil, err
	}
	var r opReply
	if err := json.NewDecoder(c).Decode(&r); err != nil {
		return nil, errors.New("no answer from the Mac's helper — any vm command for this VM on the Mac restarts it (vm ssh <name>)")
	}
	if r.Error != "" {
		return nil, errors.New(r.Error)
	}
	if len(r.Values) != len(refs) {
		return nil, errors.New("a short answer from the Mac")
	}
	return r.Values, nil
}
