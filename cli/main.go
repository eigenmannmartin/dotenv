// dotenv-tools is a multi-call binary: chezmoi symlinks vm, dx, secrets, git-signing,
// dotenv-persist and dotenv-maint to it, and it runs the one it was started as.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

var version = "dev" // set by build.sh

var tools = map[string]func([]string){
	"vm":             vmMain,
	"dx":             dxMain,
	"secrets":        secretsMain,
	"git-signing":    signingMain,
	"dotenv-persist": persistMain,
	"dotenv-maint":   maintMain,
	"op":             opMain, // in a VM: the Mac's 1Password, or the real op (opshim.go)
}

func main() {
	name := filepath.Base(os.Args[0])
	args := os.Args[1:]
	if _, ok := tools[name]; !ok {
		if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "version" {
			names := make([]string, 0, len(tools))
			for n := range tools {
				names = append(names, n)
			}
			sort.Strings(names)
			fmt.Printf("dotenv-tools %s\ncommands: %s\n", version, strings.Join(names, ", "))
			return
		}
		name, args = args[0], args[1:]
	}
	fn, ok := tools[name]
	if !ok {
		fmt.Fprintf(os.Stderr, "dotenv-tools: unknown command '%s'\n", name)
		os.Exit(1)
	}
	tool = name
	fn(args)
}
