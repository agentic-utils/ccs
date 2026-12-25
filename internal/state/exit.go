package state

import (
	"errors"
	"flag"
)

// ParseExit is a subcommand's exit code when its flags didn't parse: 0 when
// that was --help, whose usage has just been printed, else 2.
func ParseExit(err error) int {
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	return 2
}

// UsageExit is ParseExit for a subcommand that reads its arguments itself,
// after it printed its usage because of arg.
func UsageExit(arg string) int {
	switch arg {
	case "-h", "-help", "--help":
		return 0
	}
	return 2
}
