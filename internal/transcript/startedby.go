package transcript

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
)

// spawnedScanLines is how many lines StartedSpawned reads looking for the
// first user line: the few before it are snapshots and session metadata.
const spawnedScanLines = 200

// StartedSpawned says whether the Claude Code transcript at path is of a
// session a script or another session started rather than one someone
// talks to: its first user line's entrypoint is sdk-cli (claude -p) or it
// has a teamName (a teammate). It reads only the transcript's first lines,
// as Conversation.Spawned is set; known is false when there is no
// transcript or no user line in them.
func StartedSpawned(path string) (spawned, known bool) {
	if path == "" {
		return false, false
	}
	f, err := os.Open(path)
	if err != nil {
		return false, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 64<<20)
	for n := 0; n < spawnedScanLines && sc.Scan(); n++ {
		line := sc.Bytes()
		if !bytes.Contains(line, []byte(`"user"`)) {
			continue
		}
		var raw struct {
			Type       string `json:"type"`
			Entrypoint string `json:"entrypoint"`
			TeamName   string `json:"teamName"`
		}
		if json.Unmarshal(line, &raw) != nil || raw.Type != "user" {
			continue
		}
		return raw.Entrypoint == "sdk-cli" || raw.TeamName != "", true
	}
	return false, false
}
