package proc

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// readArgv is pid's arguments from /proc/<pid>/cmdline, NUL-separated; see
// Argv.
func readArgv(pid int) ([]string, error) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		return nil, err
	}
	args := splitCmdline(string(b))
	if len(args) == 0 {
		return nil, fmt.Errorf("no arguments for pid %d", pid)
	}
	return args, nil
}

// splitCmdline is a /proc cmdline's arguments: NUL-terminated, each whole.
func splitCmdline(s string) []string {
	s = strings.TrimSuffix(s, "\x00")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\x00")
}
