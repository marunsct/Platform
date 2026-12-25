// SPDX-License-Identifier: Apache-2.0

// Command matura is the operator's command line for a Matura installation. `matura check` reads the readiness
// report from maturad and lists every gap with its fix (docs/guide/readiness.md); `matura data` checks an app's data
// map against its database (docs/guide/data-map.md); `matura login` signs an operator in for them.
package main

import (
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/marunsct/Platform/internal/version"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

const usage = `usage: matura <command> [flags]

commands:
  app      write an app's first manifest; register or update apps from their manifests (matura app -h)
  audit    check a copy of the audit log without asking maturad, and note where the log stands (matura audit -h)
  check    readiness score, gaps and fixes for an installation (matura check -h)
  data     an app's data map: lint, plan, count and check an organisation's rows, print grants (matura data -h)
  doctor   check the address, your sign-in, the clocks and the versions, and say how to fix what is wrong
  help     help for a command (matura help data login)
  import   people, organisations and roles from Auth0, Clerk or Keycloak (matura import -h)
  login    sign in to an installation as yourself, in your browser; the sign-in is kept for the other commands
  logout   end that sign-in
  token    operator tokens for scripts and pipelines: create, list, revoke (matura token -h)
  version  which build of matura this is

environment:
  MATURA_URL             maturad's address (default http://localhost:6001)
  MATURA_TOKEN           an operator's bearer token, used instead of the sign-in of matura login
  MATURA_DEV_USER        development installations only: the user to be (any UUID), used when MATURA_TOKEN is not set
  MATURA_TOKEN_COMMAND   import only: a command that prints a fresh token, run in place of MATURA_TOKEN
`

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "app":
		return appCmd(args[1:], os.Stdin, stdout, stderr)
	case "audit":
		return auditCmd(args[1:], os.Stdin, stdout, stderr)
	case "check":
		return check(args[1:], stdout, stderr)
	case "data":
		return dataCmd(args[1:], os.Stdin, stdout, stderr)
	case "doctor":
		return doctorCmd(args[1:], stdout, stderr)
	case "import":
		return importCmd(args[1:], stdout, stderr)
	case "login":
		return loginCmd(args[1:], stdout, stderr)
	case "logout":
		return logoutCmd(args[1:], stdout, stderr)
	case "token":
		return tokenCmd(args[1:], stdout, stderr)
	case "version", "--version":
		fmt.Fprintln(stdout, version.Line("matura"))
		return 0
	case "help":
		if len(args) > 1 && args[1] != "version" && !wantsHelp(args[1:]) {
			return run(append(slices.Clone(args[1:]), "-h"), stdout, stdout) // help that was asked for is output
		}
		fmt.Fprint(stdout, usage)
		return 0
	case "-h", "-help", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	}
	fmt.Fprintf(stderr, "matura: unknown command %q\n\n%s", args[0], usage)
	return 2
}
