package main

import (
	"os"

	"github.com/jcftang/slurm-bank/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr))
}
