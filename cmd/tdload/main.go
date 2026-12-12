// Command tdload is the load test of td-alerts on the local stub; see docs/load.md and `make load`.
package main

import (
	"os"

	"td-alerts/internal/tdload"
)

func main() { os.Exit(tdload.Main(os.Args[1:])) }
