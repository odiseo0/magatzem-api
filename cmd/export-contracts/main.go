package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/odiseo0/magatzem-api/internal/contracts"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	// Parse CLI flags using Go stdlib flag.
	// Source: https://pkg.go.dev/flag
	fs := flag.NewFlagSet("export-contracts", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		checkOnly bool
		outDir    string
	)
	fs.BoolVar(&checkOnly, "check", false, "verify committed contract JSON artifacts match generated output without writing")
	fs.StringVar(&outDir, "out", filepath.Join("contracts", "api-v1"), "output directory for generated contract JSON artifacts")

	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional arguments: %v", fs.Args())
	}

	if checkOnly {
		if err := contracts.Check(outDir); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "contracts OK: %s matches deterministic generator\n", outDir)
		return nil
	}

	if err := contracts.Export(outDir); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "exported contracts to %s\n", outDir)
	return nil
}
