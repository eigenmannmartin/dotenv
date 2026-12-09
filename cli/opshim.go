package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

const opShimUsage = `op — in this VM, the Mac's 1Password (on the Mac: vm op <name> 'op://Vault/*'),
each read confirmed there. Served here:

  op read [-n] [-o file [-f] [--file-mode 0600]] op://vault/item/field
  op run [--env-file file]… [--no-masking] -- cmd…   op:// refs in the environment and env files
  op inject [-i in] [-o out [-f] [--file-mode 0600]]  {{ op://… }} and op://… in a template
  op whoami | op signin                              does the Mac answer

Output is not masked. With a service-account token here ('secrets token'), op is the
real 1Password CLI, every command of it.
`

// realOp is the 1Password CLI itself: the first op on PATH that is not this binary. Only
// absolute directories: an op found through "" or "." would be looked up again by name.
func realOp() string {
	self, _ := os.Executable()
	self, _ = filepath.EvalSymlinks(self)
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		if !filepath.IsAbs(d) {
			continue
		}
		p := filepath.Join(d, "op")
		if r, err := filepath.EvalSymlinks(p); err == nil && r != self {
			if fi, err := os.Stat(r); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
				return p
			}
		}
	}
	return ""
}

// op's global flags, and whether each takes a value; they may stand anywhere before --.
var opGlobals = map[string]bool{"--account": true, "--config": true, "--encoding": true, "--format": true,
	"--session": true, "--cache": false, "--debug": false, "--iso-timestamps": false, "--no-color": false}

func opMain(args []string) {
	opFor = strings.TrimSpace("op " + strings.Join(args, " "))
	cmd, rest, dash := "", []string{}, len(args)
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			dash = i
			rest = append(rest, args[i:]...)
			break
		}
		if takes, ok := opGlobals[strings.SplitN(a, "=", 2)[0]]; ok {
			if takes && !strings.Contains(a, "=") {
				i++
			}
		} else if cmd == "" && !strings.HasPrefix(a, "-") {
			cmd = a
		} else {
			rest = append(rest, a)
		}
	}
	if os.Getenv("OP_SERVICE_ACCOUNT_TOKEN") != "" || exists(opTokenFile()) || !opSockMine() {
		needOp() // installs op when missing, and dies when there is nothing to sign in with
		if cmd == "run" && len(opEnv) > 0 {
			// What op runs must not get the token from the file (as with secrets run).
			at, ins := dash+1, []string{"env", "-u", "OP_SERVICE_ACCOUNT_TOKEN"}
			if dash == len(args) { // the command starts at the first word after run and its flags
				ins = append([]string{"--"}, ins...)
				for i, run := 0, false; i < len(args); i++ {
					k := strings.SplitN(args[i], "=", 2)[0]
					if takes, ok := opGlobals[k]; (ok && takes || k == "--env-file") && !strings.Contains(args[i], "=") {
						i++
					} else if !strings.HasPrefix(args[i], "-") {
						if run {
							at = i
							break
						}
						run = true
					}
				}
			}
			if at < len(args) { // no command: op says so itself
				args = append(args[:at:at], append(ins, args[at:]...)...)
			}
		}
		execReplace(opEnv, realOp(), args...)
	}
	args = rest
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "-h" || a == "--help" {
			cmd = "help"
		}
		if cmd == "" && (a == "-v" || a == "--version") {
			fmt.Println("2 (dotenv-tools: op read, run and inject through the Mac's 1Password)")
			return
		}
	}
	if cmd == "" || cmd == "help" {
		fmt.Print(opShimUsage)
		return
	}
	flag := func(i *int, names ...string) (string, bool) {
		a := args[*i]
		for _, n := range names {
			if a == n && *i+1 < len(args) {
				*i++
				return args[*i], true
			}
			if strings.HasPrefix(a, n+"=") && strings.HasPrefix(n, "--") {
				return strings.TrimPrefix(a, n+"="), true
			}
		}
		return "", false
	}
	read := func(refs []string) map[string]string {
		val := map[string]string{}
		if len(refs) == 0 {
			return val
		}
		for _, r := range refs {
			if !validRef(r) {
				die("'%s' is not a secret reference (op://vault/item/field)", r)
			}
		}
		vals, err := opForwarded(refs...)
		if err != nil {
			die("%v", err)
		}
		for i, v := range vals {
			val[refs[i]] = v
		}
		return val
	}
	var outFile string
	force, mode := false, os.FileMode(0o600)
	fileFlag := func(i *int) bool { // -o, -f and --file-mode of read and inject
		if v, ok := flag(i, "-o", "--out-file"); ok {
			outFile = v
		} else if v, ok := flag(i, "--file-mode"); ok {
			m, err := strconv.ParseUint(v, 8, 32)
			if err != nil || m > 0o777 {
				die("--file-mode %s: an octal mode such as 0600", v)
			}
			mode = os.FileMode(m)
		} else if args[*i] == "-f" || args[*i] == "--force" {
			force = true
		} else {
			return false
		}
		return true
	}
	write := func(data string) {
		if outFile == "" {
			fmt.Print(data)
		} else if err := writeFileAtomic(outFile, []byte(data), mode); err != nil {
			die("%v", err)
		}
	}
	noClobber := func() { // before asking the Mac, not after
		if outFile != "" && exists(outFile) && !force {
			die("%s exists — -f to overwrite", outFile)
		}
	}

	switch cmd {
	case "whoami", "signin":
		if _, err := opForwarded(); err != nil {
			die("%v", err)
		}
		if cmd == "whoami" {
			fmt.Println("the Mac's 1Password, through this VM's ssh connection")
		}
	case "read":
		var ref string
		nl := "\n"
		for i := 0; i < len(args); i++ {
			if fileFlag(&i) {
				continue
			}
			switch a := args[i]; {
			case a == "-n" || a == "--no-newline":
				nl = ""
			case strings.HasPrefix(a, "-") || ref != "":
				die("op read: unexpected '%s' (op --help)", a)
			default:
				ref = a
			}
		}
		if ref == "" {
			die("op read: which op://vault/item/field?")
		}
		noClobber()
		v := read([]string{ref})[ref]
		if outFile == "" { // a file gets the value as it is: an attachment stays intact
			v += nl
		}
		write(v)
	case "run":
		var files []string
		i := 0
		for ; i < len(args) && args[i] != "--"; i++ {
			if v, ok := flag(&i, "--env-file"); ok {
				files = append(files, v)
			} else if args[i] != "--no-masking" {
				break // the command itself
			}
		}
		if i < len(args) && args[i] == "--" {
			i++
		}
		if i == len(args) {
			die("op run: which command? (op run -- cmd…)")
		}
		env := map[string]string{}
		for _, kv := range os.Environ() {
			k, v, _ := strings.Cut(kv, "=")
			env[k] = v
		}
		fromFile := map[string]bool{}
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				die("%v", err)
			}
			for _, k := range opEnvFile(f, string(b), env) {
				fromFile[k] = true
			}
		}
		// A value that is a ref, from the environment or a file; template syntax in a
		// value from a file.
		ts, refs := map[string]opTmpl{}, []string{}
		for k, v := range env {
			t := opTmpl{}
			if r := opVars(v, lookFold(env)); strings.HasPrefix(v, "op://") && (!fromFile[k] || validRef(r)) {
				t = opTmpl{{r, true}}
			} else if fromFile[k] {
				t = parseTmpl(v, lookFold(env))
			}
			if r := t.refs(); len(r) > 0 {
				ts[k] = t
				for _, x := range r {
					if !contains(refs, x) {
						refs = append(refs, x)
					}
				}
			}
		}
		sort.Strings(refs)
		val := read(refs)
		var list []string
		for k, v := range env {
			if t, ok := ts[k]; ok {
				v = t.render(val)
			}
			list = append(list, k+"="+v)
		}
		path, err := exec.LookPath(args[i])
		if err != nil {
			die("%s not found", args[i])
		}
		// The command takes this process's place: its signals, terminal and exit status.
		err = syscall.Exec(path, args[i:], list)
		die("could not run %s: %v", args[i], err)
	case "inject":
		var in string
		for i := 0; i < len(args); i++ {
			if v, ok := flag(&i, "-i", "--in-file"); ok {
				in = v
			} else if !fileFlag(&i) {
				die("op inject: unexpected '%s' (op --help)", args[i])
			}
		}
		noClobber()
		var src io.Reader = os.Stdin
		if in != "" {
			f, err := os.Open(in)
			if err != nil {
				die("%v", err)
			}
			defer f.Close()
			src = f
		}
		b, err := io.ReadAll(src)
		if err != nil {
			die("%v", err)
		}
		env := map[string]string{}
		for _, kv := range os.Environ() {
			k, v, _ := strings.Cut(kv, "=")
			env[k] = v
		}
		t := parseTmpl(string(b), lookFold(env))
		write(t.render(read(t.refs())))
	default:
		die("op %s: not through the Mac's 1Password — it serves read, run, inject and whoami (op --help); "+
			"for every op command give this VM a service-account token: secrets token", cmd)
	}
}

// op's template syntax: {{ op://… }} (padded or not; {{ "…" }} is literal text), or
// op://… on its own — not after a letter, digit, - + \ or ., and up to the first character
// other than those, ? _ and / — with $VAR, ${VAR} and ${VAR:-default} in the ref.
var (
	tmplRef = regexp.MustCompile(`\{\{\s*("(?:[^"\\]|\\.)*"|op://.*?)\s*\}\}|op://(?:[A-Za-z0-9?_./-]|\$[A-Za-z_]\w*|\$\{[^}]*\})+`)
	tmplVar = regexp.MustCompile(`\$(?:([A-Za-z_]\w*)|\{\s*([A-Za-z_]\w*)\s*(?::-([^}]*))?\})`)
)

// opTmpl is text cut into literal parts and the refs that fill the others.
type opTmpl []opPart

type opPart struct {
	text string
	ref  bool
}

func parseTmpl(s string, look func(string) (string, bool)) opTmpl {
	t, last := opTmpl{}, 0
	for _, m := range tmplRef.FindAllStringSubmatchIndex(s, -1) {
		text, ref := "", true
		switch {
		case m[2] >= 0 && s[m[2]] == '"':
			text, ref = strings.ReplaceAll(s[m[2]+1:m[3]-1], `\"`, `"`), false
		case m[2] >= 0:
			text = opVars(s[m[2]:m[3]], look)
		case m[0] > 0 && strings.IndexByte("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+\\.-", s[m[0]-1]) >= 0:
			continue // part of a word, or escaped: no ref
		default:
			text = opVars(s[m[0]:m[1]], look)
		}
		t = append(t, opPart{s[last:m[0]], false}, opPart{text, ref})
		last = m[1]
	}
	return append(t, opPart{s[last:], false})
}

func (t opTmpl) refs() (refs []string) {
	for _, p := range t {
		if p.ref && !contains(refs, p.text) {
			refs = append(refs, p.text)
		}
	}
	return refs
}

func (t opTmpl) render(val map[string]string) string {
	var b strings.Builder
	for _, p := range t {
		if p.ref {
			b.WriteString(val[p.text])
		} else {
			b.WriteString(p.text)
		}
	}
	return b.String()
}

// opVars expands $VAR, ${VAR} and ${VAR:-default}; an unset one without a default is empty.
func opVars(s string, look func(string) (string, bool)) string {
	return tmplVar.ReplaceAllStringFunc(s, func(m string) string {
		g := tmplVar.FindStringSubmatch(m)
		if v, ok := look(g[1] + g[2]); ok {
			return v
		}
		return g[3]
	})
}

// lookFold: template variables are case-insensitive.
func lookFold(env map[string]string) func(string) (string, bool) {
	return func(n string) (string, bool) {
		if v, ok := env[n]; ok {
			return v, true
		}
		for k, v := range env {
			if strings.EqualFold(k, n) {
				return v, true
			}
		}
		return "", false
	}
}

// opEnvFile reads KEY=VALUE lines into env as op run reads an env file: # comments, inline
// after a space too; a value in quotes may span lines and keeps its spaces; \ escapes a
// character; $VAR and ${VAR} take the environment and earlier lines, but not in single
// quotes. It returns the keys it set.
func opEnvFile(name, src string, env map[string]string) (keys []string) {
	look := func(n string) (string, bool) { v, ok := env[n]; return v, ok }
	for src != "" {
		var l string
		l, src, _ = strings.Cut(src, "\n")
		k, v, ok := strings.Cut(strings.TrimSpace(l), "=")
		if k = strings.TrimSpace(strings.TrimPrefix(k, "export ")); !ok || k == "" || k[0] == '#' {
			continue
		}
		raw := v
		v = strings.TrimSpace(v)
		if v != "" && (v[0] == '"' || v[0] == '\'') {
			q, i := v[0], 1
			for {
				for ; i < len(v) && v[i] != q; i++ {
					if v[i] == '\\' && q == '"' {
						i++
					}
				}
				if i < len(v) {
					break
				}
				if src == "" {
					die("%s: the value of %s has no closing %c", name, k, q)
				}
				l, src, _ = strings.Cut(src, "\n")
				v += "\n" + l
			}
			if v = v[1:i]; q == '"' {
				v = opExpand(v, look, q)
			}
		} else {
			v = raw // a # after a space starts a comment, also right after =
			for i := 1; i < len(v); i++ {
				if v[i] == '#' && (v[i-1] == ' ' || v[i-1] == '\t') {
					v = v[:i]
					break
				}
			}
			v = opExpand(strings.TrimSpace(v), look, 0)
		}
		env[k] = v
		keys = append(keys, k)
	}
	return keys
}

// opExpand expands $VAR, ${VAR} and ${VAR:-default}. A backslash escapes \ and $, and in
// double quotes " and \n \r \t; before anything else it stays (\op:// is no ref).
func opExpand(s string, look func(string) (string, bool), q byte) string {
	esc := map[byte]string{'\\': `\`, '$': "$"}
	if q == '"' {
		esc['"'], esc['n'], esc['r'], esc['t'] = `"`, "\n", "\r", "\t"
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && esc[s[i+1]] != "" {
			i++
			b.WriteString(esc[s[i]])
			continue
		} else if s[i] == '$' {
			if m := tmplVar.FindStringIndex(s[i:]); m != nil && m[0] == 0 {
				b.WriteString(opVars(s[i:i+m[1]], look))
				i += m[1] - 1
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
