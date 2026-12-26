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
		options := false
		fs.VisitAll(func(*flag.Flag) { options = true })
		if !options {
			fmt.Fprintf(out, "usage: hive %s\n", fs.Name())
			return err
		}
		fmt.Fprintf(out, "usage: hive %s [flags]\n\n", fs.Name())
		fs.SetOutput(out)
		fs.PrintDefaults()
	}
	return err
}

// parseOptions is parseFlags for a command without further arguments.
func parseOptions(fs *flag.FlagSet, args []string, out io.Writer) error {
	if err := parseFlags(fs, args, out); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	return nil
}

// parseMixed accepts options on both sides of the other arguments, which it returns.
func parseMixed(fs *flag.FlagSet, args []string, out io.Writer) ([]string, error) {
	var others []string
	for {
		if err := parseFlags(fs, args, out); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return others, nil
		}
		others, args = append(others, fs.Arg(0)), fs.Args()[1:]
	}
}

// parseArgs parses a command without options that takes low to high arguments.
func parseArgs(usage string, low, high int, args []string, out io.Writer) ([]string, error) {
	fs := flag.NewFlagSet(usage, flag.ContinueOnError)
	if err := parseFlags(fs, args, out); err != nil {
		return nil, err
	}
	if n := fs.NArg(); n < low || n > high {
		return nil, errors.New("usage: hive " + usage)
	}
	return fs.Args(), nil
}

// parseID parses a command whose only argument is an ID.
func parseID(usage string, args []string, out io.Writer) (string, error) {
	ids, err := parseArgs(usage, 1, 1, args, out)
	if err != nil {
		return "", err
	}
	return ids[0], nil
}

func helpFlag(arg string) bool { return arg == "-h" || arg == "-help" || arg == "--help" }

// afterID drops the leading ID of a command, unless help was asked for instead.
func afterID(args []string) []string {
	if helpFlag(args[0]) {
		return args
	}
	return args[1:]
}
