package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/agentic-utils/ccs/internal/mcp"
	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
	"github.com/agentic-utils/ccs/internal/usage"
)

// usageFixture is an orchestrator with two workers and two sessions of
// their own; "live" and "idle" are chatModel's.
func usageFixture() mcp.UsageReport {
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.Local)
	row := func(id string, cost float64, context int64, notice bool) usage.Row {
		var r usage.Row
		r.Session, r.At, r.Model, r.Notice = id, now.Add(-time.Hour).Unix(), "claude-opus-5-6", notice
		r.Cost, r.Read, r.Replies, r.Turns, r.Context = cost, cost*0.7, 20, 8, 20*context
		return r
	}
	return mcp.BuildUsage(mcp.UsageOpts{
		Now: now,
		Record: usage.Record{Names: map[string]usage.Name{
			"o": {Name: "shop-orchestrator", Cwd: "/work/shop"}, "live": {Name: "till-fixes", Cwd: "/work/till"},
			"w": {Name: "stock-count", Custom: true}, "x": {Name: "a-session-with-a-rather-long-name-that-goes-on"},
		}, Rows: []usage.Row{row("o", 20, 300_000, true), row("live", 40, 350_000, false), row("w", 10, 40_000, false), row("x", 30, 50_000, false)}},
		Reading: usage.Reading{At: now, Week: usage.Limit{Percent: 72, Resets: now.Add(72 * time.Hour)}, Session: usage.Limit{Percent: 12, Resets: now.Add(2 * time.Hour)}},
		Parents: sessions.ParentsFile{Parents: map[string]sessions.ParentRec{
			"till-fixes": {Child: "till-fixes", Parent: "shop-orchestrator", ParentID: "o"}, "stock-count": {Child: "stock-count", Parent: "shop-orchestrator", ParentID: "o"}}},
		Live: map[string]sessions.LiveSession{"live": {PID: 1, Stat: sessions.SessionStat{Name: "till-fixes", Status: "busy"}}},
	})
}

func openUsageModel(t *testing.T) model {
	t.Helper()
	old := usageReport
	usageReport = func(map[string]sessions.LiveSession) (mcp.UsageReport, error) { return usageFixture(), nil }
	t.Cleanup(func() { usageReport = old })
	m, cmd := chordT(chatModel(t), "e")
	if !m.usage.open || cmd == nil {
		t.Fatal("^T E didn't open the usage popup")
	}
	res, _ := m.Update(cmd())
	return res.(model)
}

func pressUsage(m model, keys ...string) model {
	for _, k := range keys {
		msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		for typ, name := range map[tea.KeyType]string{tea.KeyDown: "down", tea.KeyUp: "up", tea.KeyLeft: "left", tea.KeyRight: "right", tea.KeyTab: "tab", tea.KeyEnter: "enter", tea.KeyEsc: "esc"} {
			if name == k {
				msg = tea.KeyMsg{Type: typ}
			}
		}
		m, _ = key(m, msg)
	}
	return m
}

func usageNames(m model) string {
	var out []string
	for _, r := range m.usage.rows() {
		out = append(out, strings.Repeat(">", r.depth)+r.s.Name)
	}
	return strings.Join(out, " ")
}

func TestUsagePopup(t *testing.T) {
	m := openUsageModel(t)
	const long = "a-session-with-a-rather-long-name-that-goes-on"
	if got := usageNames(m); got != "shop-orchestrator >till-fixes >stock-count "+long {
		t.Fatalf("rows: %s", got)
	}
	screen := strip2(m.View())
	for _, want := range []string{"Week: 72% used", "not of the allowance", "70%", "20% its own", "ccs can't see claude.ai chats", "turns started by notices"} {
		if !strings.Contains(screen, want) {
			t.Errorf("the popup lacks %q:\n%s", want, screen)
		}
	}
	if got := usageNames(pressUsage(m, "left")); got != "shop-orchestrator "+long {
		t.Errorf("closed: %s", got)
	}
	if m := pressUsage(m, "down", "left"); m.usage.sel != m.usage.rows()[0].s.Key {
		t.Error("← on a session under an orchestrator goes up to it")
	}
	if got := usageNames(pressUsage(m, "s")); got != "till-fixes "+long+" shop-orchestrator stock-count" {
		t.Errorf("each by itself: %s", got)
	}
	if m := pressUsage(m, "tab"); m.usage.period != mcp.UsageWindow || !strings.Contains(strip2(m.View()), "in this 5-hour window") {
		t.Error("tab goes to the 5-hour window")
	}
	if m := pressUsage(m, "down", "enter"); m.usage.open || m.selectedID != "live" {
		t.Errorf("enter goes to the session: open %v, on %s", m.usage.open, m.selectedID)
	}
	if m := pressUsage(m, "enter"); !m.usage.open || !strings.Contains(strip2(m.View()), "isn't in the list") {
		t.Error("a session the list lacks says so")
	}
	if pressUsage(m, "esc").usage.open {
		t.Error("esc closes it")
	}
}

// Moving about never changes the popup's size, and it fits every screen.
func TestUsagePopupFits(t *testing.T) {
	m := openUsageModel(t)
	for _, w := range []int{50, 80, 120, 200} {
		for _, h := range []int{24, 50} {
			m.width, m.height = w, h
			m.usageMove(-10)
			size := ""
			for range 4 {
				lines := strings.Split(m.usagePopup(), "\n")
				wide := 0
				for _, l := range lines {
					wide = max(wide, ansi.StringWidth(l))
				}
				if wide > w || len(lines) > h {
					t.Errorf("%dx%d: the popup is %dx%d", w, h, wide, len(lines))
				}
				if s := fmt.Sprint(wide, len(lines)); size != "" && s != size {
					t.Errorf("%dx%d: the popup went from %s to %s", w, h, size, s)
				} else {
					size = s
				}
				if w >= 80 && !strings.Contains(strip2(strings.Join(lines, "\n")), m.usage.rows()[m.usage.at(m.usage.rows())].s.Name+" closed") && m.usage.sel != "name:till-fixes" && m.usage.sel != "live" {
					t.Errorf("%dx%d: nothing says why %s", w, h, m.usage.sel)
				}
				if !strings.Contains(strip2(strings.Join(lines, "\n")), "› ") {
					t.Errorf("%dx%d: the row under the cursor isn't on screen", w, h)
				}
				m.usageMove(1)
			}
		}
	}
}

func TestUsageCodexLimits(t *testing.T) {
	now := time.Now().UTC().Add(-time.Minute)
	record := func(id string, pct int, at time.Time) string {
		return fmt.Sprintf(`{"timestamp":"%s","type":"event_msg","payload":{"type":"token_count","rate_limits":{"limit_id":"%s","primary":{"used_percent":%d,"window_minutes":300,"resets_at":%d},"secondary":{"used_percent":98,"window_minutes":10080,"resets_at":%d}}}}`, at.Format(time.RFC3339), id, pct, now.Unix()+3600, now.Unix()+1)
	}
	path := codexFixture(t, cxA, "/work", "cli", record("codex", 42, now), record("other", 88, now.Add(time.Second)))
	c, err := transcript.ParseCodexFile(path, time.Time{}, 0)
	if err != nil || c == nil {
		t.Fatalf("parse: %v", err)
	}
	m := model{height: 53, width: 190, items: []listItem{{conv: *c}}}
	m.openUsage()
	got := strings.Join(m.usageHead(116), "\n")
	if !strings.Contains(got, "Codex") || !strings.Contains(got, "42% used") || strings.Contains(got, "88%") || strings.Contains(got, "98%") {
		t.Fatal(got)
	}
}

func TestUsageEnterSelectsRelevantConversation(t *testing.T) {
	for _, which := range []string{"recent", "live", "parent", "unlisted"} {
		t.Run(which, func(t *testing.T) {
			m := chatModel(t)
			now := time.Now()
			o := mcp.UsageOpts{Now: now}
			o.Record.Names = map[string]usage.Name{"idle": {Name: "shared", Custom: true}, "live": {Name: "shared", Custom: true}}
			add := func(id string, ago time.Duration, cost float64) {
				var row usage.Row
				row.Session, row.At, row.Cost = id, now.Add(-ago).Unix(), cost
				row.Turns = 1
				o.Record.Rows = append(o.Record.Rows, row)
			}
			if which == "parent" {
				add("idle", time.Hour, 90)
				o.Parents = sessions.ParentsFile{Parents: map[string]sessions.ParentRec{
					"shared": {Child: "shared", ChildID: "idle", Parent: "lead", ParentID: "live", ParentKind: "codex"},
				}}
				o.Live = map[string]sessions.LiveSession{"live": {PID: 100, Codex: true, Stat: sessions.SessionStat{Name: "lead", Status: "idle"}}}
			} else {
				if which == "live" {
					add("idle", 2*time.Hour, 100)
				} else {
					add("idle", 30*time.Hour, 100)
				}
				if which == "unlisted" {
					o.Record.Names["other"] = usage.Name{Name: "shared", Custom: true}
					add("other", time.Hour, 1)
				} else {
					add("live", time.Hour, 1)
				}
			}
			m.usage.open = true
			m.applyUsage(usageMsg{report: mcp.BuildUsage(o)})
			n, _ := m.usageKey("tab")
			m = n.(model)
			if m.usage.period != mcp.UsageWindow {
				t.Fatal(m.usage.period)
			}
			n, _ = m.usageKey("enter")
			m = n.(model)
			if which == "unlisted" {
				if !m.usage.open || m.usage.err == "" {
					t.Errorf("fell back to another period: %q", m.selectedSession())
				}
			} else if m.usage.open || m.selectedSession() != "live" {
				t.Errorf("selected %q, error %q", m.selectedSession(), m.usage.err)
			}
		})
	}
}

func TestUsageMarkFollowsTurnEnd(t *testing.T) {
	old := usageReport
	t.Cleanup(func() { usageReport = old })
	now := time.Now().UTC()
	busy := sessions.SessionStat{Name: "worker", Status: "busy", Since: now.Add(-2 * time.Hour)}
	usageReport = func(live map[string]sessions.LiveSession) (mcp.UsageReport, error) {
		var row usage.Row
		row.Session, row.At = "live", now.Unix()
		row.Cost = 7
		return mcp.BuildUsage(mcp.UsageOpts{Now: now, Live: live, Record: usage.Record{Rows: []usage.Row{row}}}), nil
	}
	m := chatModel(t)
	m.lastScan = map[string]sessions.LiveSession{"live": {PID: 45, Stat: busy}}
	i, _ := m.itemAt("live")
	m.items[i].conv = staleConv("live", now, "All done.")
	check := func(want, glyph string, cmd tea.Cmd) {
		t.Helper()
		m = ran(t, m, cmd)
		row := m.usage.report.Find("live")
		if row == nil {
			t.Fatal("missing usage")
		}
		mark, _ := usageMark(row)
		detail := strip2(strings.Join(m.usageWhy(usageRow{s: row}, 110), " "))
		if mark != glyph || row.Status != want || !strings.Contains(detail, "running, "+want) {
			t.Errorf("want %s %s, got %s %s", want, glyph, mark, detail)
		}
		if m.lastScan["live"].Stat.Status != "busy" {
			t.Fatal("changed the scan shared with a live command")
		}
	}
	m.setStat("live", busy)
	check("idle", idleGlyph, m.openUsage())
	m.items[i].conv = staleConv("live", now, "All done.", fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"role":"user","content":"continue"}}`, now.Add(-time.Minute).Format(time.RFC3339Nano)))
	m.setStat("live", busy)
	check("busy", busyGlyph, m.usageCmd())
	m.items[i].conv = staleConv("live", now, "All done.")
	m.setStat("live", busy)
	check("idle", idleGlyph, m.usageCmd())
}
