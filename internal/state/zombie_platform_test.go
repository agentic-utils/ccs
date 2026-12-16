package state

import "runtime"

// zombieReadable: Zombie can read a process's state here.
var zombieReadable = runtime.GOOS == "darwin" || runtime.GOOS == "linux"
