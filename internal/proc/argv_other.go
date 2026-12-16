//go:build !darwin && !linux

package proc

import "errors"

// readArgv can't read another process's arguments here; see Argv.
func readArgv(int) ([]string, error) {
	return nil, errors.New("reading a process's arguments isn't supported here")
}
