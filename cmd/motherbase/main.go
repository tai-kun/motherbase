package main

import (
	"context"
	"os"

	"github.com/tai-kun/motherbase/internal/app"
)

func main() {
	os.Exit(app.Run(context.Background(), os.Args[1:], os.Stdout, os.Stderr, os.Getenv))
}
