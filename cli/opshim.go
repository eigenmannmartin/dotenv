package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

const opShimUsage = `op — in this VM, the Mac's 1Password (on the Mac: vm op <name> 'op://Vault/*'),
each read confirmed there. Served here:

  op read [-n] [-o file [-f]] op://vault/item/field
  op run [--env-file file]… [--no-masking] -- cmd…   env values that are op:// refs, resolved
  op inject [-i in] [-o out [-f]]                  {{ op://… }} in a template, resolved
  op whoami | op signin                            does the Mac answer

Output is not masked. With a service-account token here ('secrets token'), op is the
real 1Password CLI, every command of it.
`

// realOp is the 1Password CLI itself: the first op on PATH that is not this binary.
func realOp() string {
	self, _ := os.Executable()
	self, _ = filepath.EvalSymlinks(self)
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		p := filepath.Join(d, "op")
		if r, err := filepath.EvalSymlinks(p); err == nil && r != self {
			if fi, err := os.Stat(r); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
				return p
			}
		}
	}
	return ""
}

var injectRef = regexp.MustCompile(`\{\{\s*(op://[^}]+?)\s*\}\}`)

func opMain(args []string) {
	opFor = strings.TrimSpace("op " + strings.Join(args, " "))
	if os.Getenv("OP_SERVICE_ACCOUNT_TOKEN") != "" || exists(opTokenFile()) || !opSockMine() {
		needOp() // installs op when missing, and dies when there is nothing to sign in with
		execReplace(opEnv, realOp(), args...)
	}
	// op's global flags: the account is the one the Mac's scope names.
	for len(args) > 0 && strings.HasPrefix(args[0], "--") && args[0] != "--" {
		if args[0] == "--account" && len(args) > 1 {
			args = args[1:]
		}
		args = args[1:]
	}
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Print(opShimUsage)
		return
	}
	cmd, args := args[0], args[1:]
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
	read := func(refs ...string) []string {
		for _, r := range refs {
			if !validRef(r) {
				die("'%s' is not a secret reference (op://vault/item/field)", r)
			}
		}
		vals, err := opForwarded(refs...)
		if err != nil {
			die("%v", err)
		}
		return vals
	}
	var outFile string
	force := false
	write := func(data string) {
		if outFile == "" {
			fmt.Print(data)
		} else if err := writeFileAtomic(outFile, []byte(data), 0o600); err != nil {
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
			if v, ok := flag(&i, "-o", "--out-file"); ok {
				outFile = v
				continue
			}
			switch a := args[i]; a {
			case "-n", "--no-newline":
				nl = ""
			case "-f", "--force":
				force = true
			default:
				if strings.HasPrefix(a, "-") || ref != "" {
					die("op read: unexpected '%s' (op --help)", a)
				}
				ref = a
			}
		}
		if ref == "" {
			die("op read: which op://vault/item/field?")
		}
		noClobber()
		write(read(ref)[0] + nl)
	case "run":
		var files, names, refs []string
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
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				die("%v", err)
			}
			for _, l := range lines(string(b)) {
				k, v, ok := strings.Cut(strings.TrimPrefix(l, "export "), "=")
				if !ok {
					continue
				}
				v = strings.TrimSpace(v)
				if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
					v = v[1 : len(v)-1]
				}
				env[strings.TrimSpace(k)] = v
			}
		}
		for k, v := range env {
			if strings.HasPrefix(v, "op://") {
				names, refs = append(names, k), append(refs, v)
			}
		}
		if len(refs) > 0 {
			for j, v := range read(refs...) {
				env[names[j]] = v
			}
		}
		var list []string
		for k, v := range env {
			list = append(list, k+"="+v)
		}
		path, err := exec.LookPath(args[i])
		if err != nil {
			die("%s not found", args[i])
		}
		c := exec.Command(path, args[i+1:]...)
		c.Env, c.Stdin, c.Stdout, c.Stderr = list, os.Stdin, os.Stdout, os.Stderr
		if err := c.Run(); err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				os.Exit(ee.ExitCode())
			}
			die("%v", err)
		}
	case "inject":
		var in string
		for i := 0; i < len(args); i++ {
			if v, ok := flag(&i, "-i", "--in-file"); ok {
				in = v
			} else if v, ok := flag(&i, "-o", "--out-file"); ok {
				outFile = v
			} else if args[i] == "-f" || args[i] == "--force" {
				force = true
			} else {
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
		var refs []string
		for _, m := range injectRef.FindAllStringSubmatch(string(b), -1) {
			if !contains(refs, m[1]) {
				refs = append(refs, m[1])
			}
		}
		text := string(b)
		if len(refs) > 0 {
			val := map[string]string{}
			for j, v := range read(refs...) {
				val[refs[j]] = v
			}
			text = injectRef.ReplaceAllStringFunc(text, func(m string) string { return val[injectRef.FindStringSubmatch(m)[1]] })
		}
		write(text)
	default:
		die("op %s: not through the Mac's 1Password — it serves read, run, inject and whoami (op --help); "+
			"for every op command give this VM a service-account token: secrets token", cmd)
	}
}
