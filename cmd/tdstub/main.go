// Command tdstub serves the local Twelve Data stub (REST; the WebSocket half joins it later).
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"

	"td-alerts/internal/tdstub"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := tdstub.Run(ctx, os.Args[1:], os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "tdstub:", err)
		os.Exit(1)
	}
}
