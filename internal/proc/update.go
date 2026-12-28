package proc

import (
	"os"
	"runtime"
	"strconv"
	"syscall"

	"github.com/agentic-utils/ccs/internal/state"
)

// PrepareUpdateExec keeps macOS resolver sockets out of Homebrew and the
// restarted TUI. Each generation can leave another com.apple.netsrc socket
// without FD_CLOEXEC. Go raises its own file limit but restores the lower
// limit for children, so brew can run out of descriptors long before ccs.
// Mark sockets rather than closing them: the resolver still owns them.
func PrepareUpdateExec() {
	if runtime.GOOS != "darwin" {
		return
	}
	entries, err := os.ReadDir("/dev/fd")
	if err != nil {
		state.LogUpdate("checking update descriptors: %v", err)
		return
	}
	for _, entry := range entries {
		fd, err := strconv.Atoi(entry.Name())
		if err != nil || fd < 3 {
			continue
		}
		var st syscall.Stat_t
		if syscall.Fstat(fd, &st) == nil && st.Mode&syscall.S_IFMT == syscall.S_IFSOCK {
			syscall.CloseOnExec(fd)
		}
	}
}
