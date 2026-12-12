// Command td-alerts runs the alert engine; see `td-alerts --help`.
package main

import (
	"os"

	"td-alerts/app/cli"
)

func main() { os.Exit(cli.Execute()) }
