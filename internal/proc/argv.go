package proc

// Argv is pid's command line as the process was given it, one element per
// argument, so an argument holding spaces (a session's brief) stays one
// element: what a process listing's text, split on spaces, can't say.
// kern.procargs2 on macOS, /proc/<pid>/cmdline on Linux, an error
// elsewhere or when it can't be read (another user's process, or gone).
// Stubbed in tests.
var Argv = readArgv
