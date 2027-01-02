package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/agentic-utils/ccs/internal/transcript"
)

func TestPromptCacheHeader(t *testing.T) {
	now := time.Now().Truncate(time.Minute).Add(20 * time.Second)
	m, _ := needsModel(t, &now)
	m.width = 190
	m, _ = chordT(m, "y")
	c := &m.filtered[m.cursor].conv
	c.ContextTokens = 431000
	c.PromptCache = transcript.PromptCache{At: now.Add(-5*time.Minute + time.Second), Short: 431000}
	m.headerCollapsed = false
	m.paneCols = 145
	header := func() string { return strip2(strings.Join(m.previewHeader(*c, ""), "\n")) }
	if s := header(); !strings.Contains(s, "warm until") || strings.Contains(s, "cold") {
		t.Fatal(s)
	}
	m.waitSeen = nil
	m.pending = nil
	before := m.frameClock(now)
	if before != m.frameClock(now.Add(-time.Second)) {
		t.Fatal("idle frame changed")
	}
	now = now.Add(time.Second)
	if before == m.frameClock(now) {
		t.Fatal("missed expiry")
	}
	if s := header(); !strings.Contains(s, "reloads about 431k") {
		t.Fatal(s)
	}
	snap := m.webSnapshot(webSnapReq{force: true, topCols: 190, paneCols: 140, listCols: 49, rows: 40})
	for _, s := range []string{m.View(), m.borrowHeaderLines(140)[0], strings.Join(snap.head, "\n")} {
		if !strings.Contains(strip2(s), "ctx · cold") {
			t.Fatalf("%.250s", strip2(s))
		}
	}
	usageGone, coldGone := false, false
	for w := 140; w > 20; w-- {
		m.paneCols = w
		line, _, _ := m.headerSummaryCut(*c, "", "", "88% week")
		if strings.Contains(line, "cold") && !strings.Contains(line, "88% week") {
			usageGone = true
		}
		if !strings.Contains(line, "cold") {
			coldGone = true
			if strings.Contains(line, "88% week") || !strings.Contains(line, "ctx") {
				t.Fatal(line)
			}
			break
		}
	}
	if !usageGone || !coldGone {
		t.Fatal("expected usage to disappear before cold")
	}
	m.paneCols = 145
	for _, kind := range []string{transcript.KindSubagent, transcript.KindCodex, transcript.KindAgy, ""} {
		c.Kind = kind
		if kind == "" {
			m.chatStatus[c.SessionID] = sessions.SessionStat{Status: "busy"}
		}
		if s := header(); strings.Contains(s, "Cache:") || strings.Contains(s, "cold") {
			t.Fatal(s)
		}
	}
}

func TestPromptCacheDatesAndThreshold(t *testing.T) {
	now := time.Date(2026, 12, 30, 23, 58, 0, 0, time.Local)
	m, _ := needsModel(t, &now)
	m.paneCols = 145
	m.headerCollapsed = false
	c := transcript.Conversation{SessionID: "sample", PromptCache: transcript.PromptCache{At: now, Short: 49999}}
	check := func(detail string, warn bool) {
		t.Helper()
		rows := m.previewHeader(c, "")
		if strings.Contains(strip2(rows[0]), "cold") != warn || !strings.Contains(strip2(strings.Join(rows, "\n")), detail) {
			t.Fatalf("wanted %q, warning %t: %v", detail, warn, rows)
		}
	}
	check("warm until Thu 31 Dec 00:03", false)
	now = now.Add(2 * time.Minute)
	check("warm until 00:03", false)
	now = now.Add(3 * time.Minute)
	check("cold since 00:03 · next message reloads about 49k", false)
	c.PromptCache.Short = 50000
	check("cold since 00:03", true)
	now = now.AddDate(0, 0, 1)
	check("cold since Thu 31 Dec 2026 00:03", true)
	c.PromptCache.At = time.Date(2027, 1, 1, 14, 0, 0, 0, time.Local)
	now = now.AddDate(0, 0, 1)
	check("cold since Fri 1 Jan 14:05", true)
}
