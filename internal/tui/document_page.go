package tui

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/util"
)

// Override every Markdown node that can emit a URL or raw markup.
type documentRenderer struct{}

func (documentRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	for _, k := range []ast.NodeKind{ast.KindHTMLBlock, ast.KindRawHTML, ast.KindLink, ast.KindAutoLink, ast.KindImage} {
		reg.Register(k, renderDocumentNode)
	}
}

func renderDocumentNode(w util.BufWriter, src []byte, node ast.Node, enter bool) (ast.WalkStatus, error) {
	escape := func(b []byte) string { return html.EscapeString(string(b)) }
	link := func(dest []byte) {
		u, e := url.Parse(string(dest))
		if e != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return
		}
		if enter {
			fmt.Fprintf(w, `<a href="%s" target="_blank" rel="noopener noreferrer">`, escape(dest))
		} else {
			w.WriteString("</a>")
		}
	}
	switch n := node.(type) {
	case *ast.HTMLBlock:
		if enter {
			w.WriteString("<pre>")
			w.WriteString(escape(n.Lines().Value(src)))
			if n.HasClosure() {
				w.WriteString(escape(n.ClosureLine.Value(src)))
			}
			w.WriteString("</pre>")
		}
	case *ast.RawHTML:
		if enter {
			w.WriteString(escape(n.Segments.Value(src)))
		}
	case *ast.AutoLink:
		link(n.URL(src))
		if enter {
			w.WriteString(escape(n.Label(src)))
		}
	case *ast.Link:
		link(n.Destination)
	case *ast.Image:
		if enter {
			w.WriteString(escape(n.Text(src)))
		}
		return ast.WalkSkipChildren, nil
	}
	return ast.WalkContinue, nil
}

var documentMarkdown = goldmark.New(goldmark.WithExtensions(extension.Table, extension.Strikethrough),
	goldmark.WithRendererOptions(renderer.WithNodeRenderers(util.Prioritized(documentRenderer{}, 100))))

// A separate listener with no interactive routes, even when Browser on
// this Mac is already running. Owned by the Update loop until quit.
type documentServer struct {
	sync.Mutex
	server *http.Server
	base   string
}

var documents documentServer

func (d *documentServer) stop() {
	d.Lock()
	defer d.Unlock()
	if d.server != nil {
		d.server.Close()
		d.server = nil
		d.base = ""
	}
}

func (d *documentServer) start() (string, error) {
	d.Lock()
	defer d.Unlock()
	if d.server != nil {
		return d.base, nil
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	gate := &webServer{token: webToken(), addr: ln.Addr().String()}
	d.base = gate.link() + "documents/"
	d.server = &http.Server{
		Handler:           http.HandlerFunc(gate.documentPage),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
		WriteTimeout:      15 * time.Second,
		ErrorLog:          log.New(io.Discard, "", 0), // never log a URL containing the token
	}
	go d.server.Serve(ln)
	return d.base, nil
}

func (s *webServer) documentPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodGet || !s.strip(r) || !webLocalHost(r.Host) {
		http.NotFound(w, r)
		return
	}
	id, ok := strings.CutPrefix(r.URL.Path, "/documents/")
	if !ok || id == "" || strings.Contains(id, "/") || (r.URL.RawQuery != "" && r.URL.RawQuery != "stamp") {
		http.NotFound(w, r)
		return
	}
	doc, b, err := sessions.ReadDocument(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	stamp := fmt.Sprintf("%x", sha256.Sum256(append([]byte(doc.Title+"\x00"), b...)))
	if r.URL.RawQuery == "stamp" {
		w.Header().Set("Content-Type", "text/plain")
		io.WriteString(w, stamp)
		return
	}
	var body bytes.Buffer
	if documentMarkdown.Convert(b, &body) != nil {
		http.Error(w, "Cannot render document", 500)
		return
	}
	nonce := webToken()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", fmt.Sprintf("default-src 'none'; style-src 'nonce-%s'; script-src 'nonce-%s'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'", nonce, nonce))
	fmt.Fprintf(w, documentHTML, html.EscapeString(doc.Title), nonce, body.String(), nonce, stamp)
}

const documentHTML = `<!doctype html><html><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1"><title>%s</title>
<style nonce="%s">
:root { color-scheme: light dark }
body { max-width: 48rem; margin: auto; padding: 2rem; font: 17px/1.6 system-ui; overflow-wrap: anywhere }
pre,blockquote { padding: 1rem; background: #8882; overflow: auto; margin-inline: 0 }
table { border-collapse: collapse; display: block; overflow: auto }
th,td { border: 1px solid #8888; padding: .4rem .8rem }
</style></head><body><main>%s</main>
<script nonce="%s">
let unavailable = false;
async function check() {
 try {
  if (!document.hidden) {
   const response = await fetch('?stamp', {redirect:'error'});
   if (response.status === 404) {
    document.querySelector('main').textContent = 'Document unavailable';
    unavailable = true;
   } else if (response.ok && (unavailable || await response.text() !== '%s')) location.reload();
  }
 } catch {}
 setTimeout(check, 1000);
}
setTimeout(check, 1000);
</script></body></html>`
