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
	// Names only: os.ReadDir looks at each entry too, and before Go 1.27 gives
	// up at the resolver's network policy descriptor, which can't be looked at.
	dir, err := os.Open("/dev/fd")
	if err != nil {
		state.LogUpdate("checking update descriptors: %v", err)
		return
	}
	names, err := dir.Readdirnames(-1)
	dir.Close()
	if err != nil { // those read before it still count
		state.LogUpdate("checking update descriptors: %v", err)
	}
	for _, name := range names {
		fd, err := strconv.Atoi(name)
		if err != nil || fd < 3 {
			continue
		}
		var st syscall.Stat_t
		if syscall.Fstat(fd, &st) == nil && st.Mode&syscall.S_IFMT == syscall.S_IFSOCK {
			syscall.CloseOnExec(fd)
		}
	}
}
