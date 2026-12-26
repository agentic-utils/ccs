// Package testenv gives each test binary a private home and a predictable
// environment. Import it only from tests.
package testenv

import "os"

// Start runs before package-specific TestMain setup. Retain only the test
// runner's paths and explicit fixture switches, never agent settings or tokens.
func Start() func() {
	env := map[string]string{"TZ": "UTC", "LC_ALL": "C", "LANG": "C", "TERM": "dumb", "USER": "tester", "SHELL": "/bin/sh"}
	for _, k := range []string{"PATH", "TMPDIR", "GOCOVERDIR", "CCS_RENDER", "CCS_BENCH_TRANSCRIPT", "CCS_EQUIV_DIR", "CCS_CRASH_HELPER_DIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env[k] = v
		}
	}
	os.Clearenv()
	for k, v := range env {
		if err := os.Setenv(k, v); err != nil {
			panic(err)
		}
	}
	home, err := os.MkdirTemp("", "ccs-home-")
	if err != nil {
		panic(err)
	}
	if err := os.Setenv("HOME", home); err != nil {
		panic(err)
	}
	return func() { os.RemoveAll(home) }
}
