package tui

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"testing"
)

func TestWebQuickDecisionChord(t *testing.T) {
	for _, stale := range []bool{false, true} {
		m := decUp(t, "o", "w")
		seen := m.webListFocus()
		for i, name := range webPresses("^X B") {
			km, err := parseWebKey(name)
			if err != nil {
				t.Fatal(err)
			}
			w := webKeyMsg{key: km, focus: seen, size: webSize{170, 50, 118, 42}}
			if i == 1 {
				w.after = "ctrl+x"
				if stale {
					m.decs.shown[m.decs.cur].ID = "different"
				}
			}
			n, _ := m.Update(w)
			m = n.(model)
		}
		if (m.back != nil) == stale {
			t.Fatalf("stale=%v, opened=%v", stale, m.back != nil)
		}
	}
}

func TestWebHelpActions(t *testing.T) {
	stubBoard(t, false)
	stubPage(t)
	board := openBoardKey(t, listModel(t))
	seen := map[string]bool{}
	check := func(m model) {
		t.Helper()
		snap := m.webSnapshot(webSnapReq{force: true, topCols: 170, listCols: 50, paneCols: 118, rows: 42})
		page := testWeb(t).page(snap, 118, webBodyLines, &webBodySent{})
		for _, k := range page.Keys {
			switch k.Key {
			case "", "type", "is: pr: in:", "drag", "!cmd", "/cmd", "!! //", "no", "^V": // native text, clipboard or drag
			case "^C", "^X ^C":
				if len(k.Press) != 0 {
					t.Errorf("refused action %q sends %v", k.Key, k.Press)
				}
			default:
				if len(k.Press) == 0 {
					t.Errorf("no browser action for %q", k.Key)
				}
				seen[k.Key] = true
			}
		}
	}
	check(board)
	board.prScr.pane = true
	check(board)
	for _, k := range []string{"a", "x", "c", "R", "i", "m", "M", "o", "f", "d", "t", "n", "p", "]", "[", "}", "{", "space", "/", "shift+tab", "^D", "^U", "^P", "^N"} {
		if !seen[k] {
			t.Errorf("missing PR button %q", k)
		}
	}
	board.prScr.filtering = true
	check(board)
	check(chatModel(t))
	check(historyModel(t))
	check(paletteModel(t))
	for label, choices := range actionChoices {
		for _, choice := range choices {
			if len(webPresses(choice)) != 1 {
				t.Errorf("%q: %q must send a single key", label, choice)
			}
		}
	}
	for label, want := range map[string][]string{"^] ^\\": {"^]", "^\\"}, "^D ^U": {"^D", "^U"}, "^P ^N": {"^P", "^N"}} {
		if !slices.Equal(actionChoices[label], want) {
			t.Errorf("wrong alternatives for %q", label)
		}
	}
	if webPresses("^X ^C") != nil {
		t.Fatal("interrupt would leave a prefix")
	}
}

// Check even entries gated by a live process, permission or PR state that
// the fixtures above don't exercise. An unfamiliar expression fails closed.
func TestEveryHelpEntryHasAnAction(t *testing.T) {
	names := map[string]string{"keyEnter": keyEnter, "keyEsc": keyEsc, "keyTab": keyTab, "keyBackTab": keyBackTab, "historyKeys": historyKeys, "paletteKey": paletteKey, "switchHint": switchHint}
	var label func(ast.Expr) string
	label = func(x ast.Expr) string {
		switch v := x.(type) {
		case *ast.BasicLit:
			if s, err := strconv.Unquote(v.Value); err == nil {
				return s
			}
		case *ast.Ident:
			if s, ok := names[v.Name]; ok {
				return s
			}
		case *ast.BinaryExpr:
			if v.Op == token.ADD {
				return label(v.X) + label(v.Y)
			}
		}
		t.Fatalf("unrecognised help action %v", x)
		return ""
	}
	for path, fn := range map[string]string{"ui.go": "shortcuts", "needs.go": "needsShortcuts", "prscreen.go": "prScreenShortcuts"} {
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, decl := range file.Decls {
			f, ok := decl.(*ast.FuncDecl)
			if !ok || f.Name.Name != fn {
				continue
			}
			ast.Inspect(f.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				id, ok := call.Fun.(*ast.Ident)
				if !ok || id.Name != "add" {
					return true
				}
				count++
				x := call.Args[len(call.Args)-2]
				if id, ok := x.(*ast.Ident); ok && id.Name == "mark" {
					return false
				} // both contexts exercised above
				k := label(x)
				switch k {
				case "type", "is: pr: in:", "drag", "!cmd", "/cmd", "!! //", "no", "^V", "^C", "^X ^C":
				default:
					if len(actionChoices[k]) == 0 && len(webPresses(k)) == 0 {
						t.Errorf("%s has no browser action for %q", fn, k)
					}
				}
				return false
			})
		}
		if count == 0 {
			t.Errorf("no help entries found in %s", fn)
		}
	}
}
