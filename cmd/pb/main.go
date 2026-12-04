package main

import (
	"os"

	"github.com/zulandar/pebble/internal/cli"
	"github.com/zulandar/pebble/internal/model"
)

func main() {
	app := cli.DefaultApp()
	if err := cli.Execute(app, os.Args[1:]); err != nil {
		os.Exit(model.ExitCode(err))
	}
}
