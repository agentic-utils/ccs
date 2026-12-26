package tui

import (
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/github"
	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/transcript"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// CCS_JOURNEY_SEED selects a batch. Commands are deliberately never run:
// asynchronous replies are separate actions, so deleting a step during
// reduction cannot change the random choices made by later steps.
func TestRandomJourney(t *testing.T) {
	var seed uint64
	count := 120
	if raw := os.Getenv("CCS_JOURNEY_SEED"); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		seed, count = n, 1000
	}
	t.Logf("seed %d", seed)
	r := rand.New(rand.NewPCG(seed, 37))
	var steps []tea.Msg
	keys := []tea.KeyType{tea.KeyEsc, tea.KeyEnter, tea.KeyUp, tea.KeyDown, tea.KeyPgUp, tea.KeyPgDown, tea.KeyTab, tea.KeyBackspace, tea.KeyLeft, tea.KeyRight}
	letters := []rune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 ?/!.,:[]+-")
	keys = append(keys, tea.KeyHome, tea.KeyEnd, tea.KeyDelete, tea.KeyShiftTab, tea.KeyInsert)
	for key := tea.KeyF1; key >= tea.KeyF12; key-- {
		keys = append(keys, key)
	}
	// Start with an empty search result and the commands chord.
	steps = append(steps, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("zzzz")}, tea.KeyMsg{Type: tea.KeyCtrlT}, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("f")}, tea.KeyMsg{Type: tea.KeyEsc})
	for range count {
		k := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{letters[r.IntN(len(letters))]}}
		var msg tea.Msg = k
		switch r.IntN(20) {
		case 0:
			msg = tea.WindowSizeMsg{Width: 1 + r.IntN(190), Height: 1 + r.IntN(53)}
		case 1:
			msg = tea.MouseMsg{X: r.IntN(190), Y: r.IntN(53), Button: tea.MouseButtonLeft}
		case 2:
			msg = webClickMsg{part: "list", i: r.IntN(20), size: webSize{170, 50, 118, 42}}
		case 3:
			msg = webKeyMsg{key: k, size: webSize{170, 50, 118, 42}}
		case 4:
			msg = journeyList([]int{0, 1, 100}[r.IntN(3)])
		case 5:
			msg = liveTickMsg{}
		case 6:
			msg = prDoneMsg{infos: map[string]github.PRInfo{needsGH + "1": {}}}
		case 7:
			msg = heldMsg{}
		case 8:
			msg = heldMsg{prompts: []mcp.HeldPrompt{{Session: "a", ID: "sample", Tool: "Read"}}}
		case 9:
			msg = tea.KeyMsg{Type: tea.KeyRunes, Paste: true, Runes: []rune("zzzz界")}
		case 10, 11:
			steps = append(steps, tea.KeyMsg{Type: []tea.KeyType{tea.KeyCtrlT, tea.KeyCtrlX}[r.IntN(2)]})
		case 12:
			msg = tea.KeyMsg{Type: tea.KeyType(1 + r.IntN(26))}
		case 13, 14:
			msg = tea.KeyMsg{Type: keys[r.IntN(len(keys))]}
		case 18:
			msg = webSelectMsg{id: fmt.Sprintf("s%d", r.IntN(10))}
		case 17:
			msg = tea.WindowSizeMsg{Width: 1 + r.IntN(5), Height: 1 + r.IntN(4)}
		case 16:
			msg = tea.MouseMsg{Button: tea.MouseButtonWheelDown}
		case 19:
			msg = time.Duration(r.IntN(25)-12) * time.Hour
		case 15:
			msg = journeyLive(r.IntN(3))
		}
		steps = append(steps, msg)
	}
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	base := frameModel(t, &at)
	run := func(seq []tea.Msg) (failure string) {
		defer func() {
			if v := recover(); v != nil {
				failure = fmt.Sprint(v)
			}
		}()
		at = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
		m := initialModel(buildItems([]transcript.Conversation{base.items[0].conv}), "", nil)
		m.width, m.height = 190, 53
		for _, step := range seq {
			switch x := step.(type) {
			case time.Duration:
				at = at.Add(x)
				step = liveTickMsg{gen: m.liveGen}
			case journeyList:
				var cs []transcript.Conversation
				for i := range int(x) {
					cs = append(cs, transcript.Conversation{SessionID: fmt.Sprintf("s%d", i), Title: "Example"})
				}
				step = refreshMsg{items: buildItems(cs), gen: m.gen}
			case webKeyMsg:
				x.focus = m.webFocus()
				step = x
			case journeyLive:
				stats := map[string]string{}
				if x != 0 {
					stats[[]string{"", "a", "s0"}[x]] = "waiting"
				}
				step = m.liveFor(stats, nil)
			case liveTickMsg:
				step = liveTickMsg{gen: m.liveGen}
			}
			_, _, shown := m.heldDrawn()
			oldNote := m.heldNote
			next, _ := m.Update(step)
			m = next.(model)
			_, key := step.(tea.KeyMsg)
			_, pageKey := step.(webKeyMsg)
			if (key || pageKey) && !shown && oldNote != m.heldNote && strings.HasPrefix(m.heldNote, "sending to ") {
				return "answered a hidden prompt"
			}
			lines := strings.Split(m.View(), "\n")
			if len(lines) > m.height {
				return "too many rows"
			}
			for _, line := range lines {
				if ansi.StringWidth(line) > m.width {
					return "too many columns"
				}
			}
			if m.webSnapshot(webSnapReq{force: true, topCols: 170, listCols: 50, paneCols: 118, rows: 42}) == nil {
				return "missing page"
			}
		}
		return ""
	}
	if why := run(steps); why != "" {
		for n := len(steps) / 2; n > 0; n /= 2 {
			for i := 0; i+n <= len(steps); {
				candidate := append(append([]tea.Msg{}, steps[:i]...), steps[i+n:]...)
				if run(candidate) == why {
					steps = candidate
				} else {
					i += n
				}
			}
		}
		t.Fatalf("seed %d: %s after %#v", seed, why, steps)
	}
}

type journeyList int
type journeyLive int
