package main

import (
	"fmt"
	"os"

	"github.com/zulandar/pebble/internal/cli"
	"github.com/zulandar/pebble/internal/model"
)

func main() {
	app := cli.DefaultApp()
	root := cli.NewRootCmd(app)
	if err := root.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %s\n", err.Error())
		os.Exit(model.ExitCode(err))
	}
}
