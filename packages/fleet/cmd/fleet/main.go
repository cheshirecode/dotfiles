package main

import (
	"context"
	"os"

	"github.com/cheshirecode/fleet/internal/cli"
	"github.com/cheshirecode/fleet/internal/station"
)

var gitSHA = "dev"

func main() {
	cli.BuildID = gitSHA
	station.BuildID = gitSHA
	os.Exit(cli.Run(context.Background(), os.Args[1:], cli.Deps{}))
}
