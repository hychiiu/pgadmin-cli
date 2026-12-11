package main

import (
	"os"

	"pgadmin-cli/internal/app"
)

var version = "dev"

func main() {
	app.Version = version
	os.Exit(app.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
