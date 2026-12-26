package tui

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// Inventory comes from the terminal. A new entry needs a browser check or a
// documented reason it can only work at the terminal.
func TestWebParity(t *testing.T) {
	terminalOnly := map[string]string{
		"^X ^C": "Ctrl+C is reserved for copying in the browser and is refused by the server",
	}
	m := chatModel(t)
	req := webSnapReq{force: true, topCols: 160, listCols: 50, paneCols: 108, rows: 40}
	for prefix, pairs := range map[string][]string{"^X": chordXPairs, "^T": chordTPairs} {
		km, err := parseWebKey(webPresses(prefix)[0])
		if err != nil {
			t.Fatal(err)
		}
		res, _ := m.Update(webKeyMsg{key: km})
		snap := res.(model).webSnapshot(req)
		shown := strip2(strings.Join(snap.top, " "))
		for i := 0; i < len(pairs); i += 2 {
			label := prefix + " " + pairs[i]
			if terminalOnly[label] != "" {
				continue
			}
			if !strings.Contains(shown, pairs[i]+" "+pairs[i+1]) {
				t.Errorf("missing browser hint for %s", label)
			}
			keys := webPresses(label)
			if len(keys) != 2 {
				t.Errorf("no browser chord for %s", label)
			}
			for _, key := range keys {
				if _, err := parseWebKey(key); err != nil {
					t.Errorf("%s: %v", label, err)
				}
			}
		}
	}

	// Every overlay is drawn through the same method expression. Keep the
	// reviewed set explicit so a new interactive popup prompts a browser check.
	reviewed := strings.Fields("updatePopup updatedPopup awayPopup usagePopup acctPopup helpPopup notesPopup linksPopup focusPopup notifyPopup webMenuPopup rcPopup serveQRPopup serveSetupPopup reopenPopup reorgPopup orchestratorPopup palettePopup preferencesPopup decPopup binPopupView batchPopup backPopup")
	for _, p := range m.overPopups() {
		name := runtime.FuncForPC(reflect.ValueOf(p.draw).Pointer()).Name()
		name = name[strings.LastIndex(name, ".")+1:]
		if !slices.Contains(reviewed, name) && terminalOnly[name] == "" {
			t.Errorf("check %s in the browser or explain why it is terminal only", name)
		}
	}
	m.helpOpen = true
	if s := m.webSnapshot(req); len(s.modal) == 0 {
		t.Error("popup not drawn")
	}
	m.helpOpen = false

	// viewScreen dispatches to full-screen renderers before the main list.
	// Look at its actual returns rather than a second list of terminal screens.
	file, err := parser.ParseFile(token.NewFileSet(), "ui.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.webSnapshot(req).rows) == 0 {
		t.Fatal("missing session list")
	}
	for _, needs := range []bool{false, true} {
		n := batchModel(t)
		if needs {
			n.openNeeds()
		} else {
			n.openPRScreen()
		}
		s := n.webSnapshot(req)
		if s.screen == nil || s.screen.needs != needs {
			t.Errorf("missing screen for needs=%v", needs)
		}
	}
	for _, d := range file.Decls {
		f, ok := d.(*ast.FuncDecl)
		if !ok || f.Name.Name != "viewScreen" {
			continue
		}
		ast.Inspect(f.Body, func(node ast.Node) bool {
			r, ok := node.(*ast.ReturnStmt)
			if !ok {
				return true
			}
			var b bytes.Buffer
			if err := format.Node(&b, token.NewFileSet(), r); err != nil {
				t.Fatal(err)
			}
			switch b.String() {
			case `return "Loading..."`, "return b.String()", "return m.prScreenView()":
			default:
				if terminalOnly[b.String()] == "" {
					t.Errorf("check browser support for %s", b.String())
				}
			}
			return false
		})
		return
	}
	t.Fatal("check terminal screen dispatch")
}

func TestWebSettingsChoices(t *testing.T) {
	m := chatModel(t)
	for _, key := range []string{"ctrl+t", "a", "space", "down"} {
		k, err := parseWebKey(key)
		if err != nil {
			t.Fatal(err)
		}
		next, _ := m.Update(webKeyMsg{key: k})
		m = next.(model)
	}
	snap := m.webSnapshot(webSnapReq{force: true, topCols: 80, listCols: 30, paneCols: 48, rows: 24})
	if !strings.Contains(strip2(strings.Join(snap.modal, "\n")), "* off") || m.autoFocus {
		t.Fatal("web choices must show the current value without applying a selection")
	}
}
