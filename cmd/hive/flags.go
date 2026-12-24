package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
)

// parseFlags reports mistakes only through its error. For --help it shows the
// options and returns flag.ErrHelp, which callers treat as success.
func parseFlags(fs *flag.FlagSet, args []string, out io.Writer) error {
	fs.SetOutput(io.Discard)
	err := fs.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintf(out, "usage: hive %s [flags]\n\n", fs.Name())
		fs.SetOutput(out)
		fs.PrintDefaults()
	}
	return err
}

// afterID drops the leading ID of a command, unless help was asked for instead.
func afterID(args []string) []string {
	switch args[0] {
	case "-h", "-help", "--help":
		return args
	}
	return args[1:]
}
