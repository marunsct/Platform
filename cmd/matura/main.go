// SPDX-License-Identifier: Apache-2.0

// Command matura is the operator's command line for a Matura installation. `matura check` reads the readiness
// report from maturad and lists every gap with its fix (docs/guide/readiness.md); `matura data` checks an app's data
// map against its database (docs/guide/data-map.md).
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/marunsct/Platform/internal/version"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

const usage = `usage: matura <command> [flags]

commands:
  app      register or update apps from their manifests (matura app apply -h)
  check    readiness score, gaps and fixes for an installation (matura check -h)
  data     an app's data map: lint, plan, count and check an organisation's rows, print grants (matura data -h)
  import   people, organisations and roles from Auth0, Clerk or Keycloak (matura import -h)
  version  which build of matura this is

environment:
  MATURA_URL             maturad's address (default http://localhost:6001)
  MATURA_TOKEN           an operator's bearer token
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
	case "check":
		return check(args[1:], stdout, stderr)
	case "data":
		return dataCmd(args[1:], os.Stdin, stdout, stderr)
	case "import":
		return importCmd(args[1:], stdout, stderr)
	case "version", "--version":
		fmt.Fprintln(stdout, version.Line("matura"))
		return 0
	case "-h", "--help", "help":
		fmt.Fprint(stdout, usage)
		return 0
	}
	fmt.Fprintf(stderr, "matura: unknown command %q\n\n%s", args[0], usage)
	return 2
}
