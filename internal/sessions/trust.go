package sessions

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// Trust is what a Claude Code config says of a folder: TrustUnknown when the
// config can't be read, so nothing is claimed either way.
type Trust int

const (
	TrustUnknown Trust = iota
	TrustYes
	TrustNo
)

// ClaudeTrusts reads Claude Code's config at path (.claude.json) and says
// whether it trusts dir: its projects entry for dir, or for any folder above
// it, has hasTrustDialogAccepted set, as Claude Code checks it. Read-only.
func ClaudeTrusts(path, dir string) Trust {
	b, err := os.ReadFile(path)
	if err != nil {
		return TrustUnknown
	}
	var cfg struct {
		Projects map[string]struct {
			HasTrustDialogAccepted bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	if json.Unmarshal(b, &cfg) != nil {
		return TrustUnknown
	}
	dir = filepath.Clean(dir)
	for {
		if cfg.Projects[dir].HasTrustDialogAccepted {
			return TrustYes
		}
		up := filepath.Dir(dir)
		if up == dir {
			return TrustNo
		}
		dir = up
	}
}
