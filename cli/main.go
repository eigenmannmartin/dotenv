// dotenv-tools — the dotfiles' own commands, as one binary.
//
// It is a multi-call binary: chezmoi installs it as ~/.local/bin/dotenv-tools and
// symlinks vm, dx, secrets, git-signing, dotenv-persist and dotenv-maint to it, and it
// picks the command from the name it was started under. `dotenv-tools <command> …`
// works too, which is how the commands call each other.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

var version = "dev" // set by the release build

var tools = map[string]func([]string){
	"vm":             vmMain,
	"dx":             dxMain,
	"secrets":        secretsMain,
	"git-signing":    signingMain,
	"dotenv-persist": persistMain,
	"dotenv-maint":   maintMain,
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
