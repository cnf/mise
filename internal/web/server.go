package web

import (
	"database/sql"
	"embed"
	"html/template"
	"log"
	"net/http"
	"strings"

	"github.com/cnf/mise/internal/llm"
	"github.com/cnf/mise/internal/md"
	"github.com/cnf/mise/internal/naming"
	"github.com/cnf/mise/internal/partdb"
)

//go:embed templates/*.html
var templateFiles embed.FS

//go:embed assets/model-viewer.min.js
var modelViewerJSBytes []byte

//go:embed assets/app.js
var appJSBytes []byte

// Server holds the shared dependencies every page handler needs: the database
// and the parsed template set.
type Server struct {
	db     *sql.DB
	tmpl   *template.Template
	assist naming.Asker // nil: no assistant configured
	job    assistJob    // the background assistant run
	// suggested holds the assistant's last template proposal per kind until
	// the user saves a template for it; it is never saved by itself.
	suggested suggestedTemplates
}

// SetAssistant enables the LLM assistant; nil disables it.
func (s *Server) SetAssistant(a naming.Asker) {
	if c, ok := a.(*llm.Client); ok && c == nil {
		a = nil // a nil *Client in an interface is not a nil interface
	}
	s.assist = a
}

// New parses the embedded templates and returns a Server over db. Every
// template helper is registered here and nowhere else, so the tests that parse
// the same files exercise the same FuncMap the running server does.
func New(db *sql.DB) (*Server, error) {
	tmpl, err := template.New("").Funcs(funcMap()).ParseFS(templateFiles, "templates/*.html")
	if err != nil {
		return nil, err
	}
	return &Server{db: db, tmpl: tmpl}, nil
}

// funcMap is the one template FuncMap; tests parse with it too.
func funcMap() template.FuncMap {
	return template.FuncMap{
		"trimNum":    TrimNum,
		"qtyU":       QtyU,
		"md":         md.Render,
		"rotActions": func() map[string]string { return map[string]string{"rotate_ccw": "↺", "rotate_cw": "↻"} },
		"isPcs":      isPieces,
		"unitLabel":  UnitLabel,
		"price":      func(p *float64) string { return StrFmt(p) },
		"mul":        func(p *float64, q float64) string { return MulFmt(p, q) },
		"inc":        func(i int) int { return i + 1 },
		"join":       strings.Join,
		"partdbTpl":  func() string { return partdb.WebURL(0) },
		"partdbURL": func(id *int64) string {
			if id == nil {
				return ""
			}
			return partdb.WebURL(*id)
		},
	}
}

// Handler returns the router with every route wired to its method.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.home)
	mux.HandleFunc("/parts", s.parts)
	mux.HandleFunc("/parts/new", s.partNew)
	mux.HandleFunc("/parts/naming", s.namingPage)
	mux.HandleFunc("/parts/", s.partByID)
	mux.HandleFunc("/assemblies", s.assemblies)
	mux.HandleFunc("/assemblies/new", s.assemblyNew)
	mux.HandleFunc("/assemblies/", s.assemblyByID)
	mux.HandleFunc("/lines/", s.lineByID)
	mux.HandleFunc("/slots/", s.slotByID)
	mux.HandleFunc("/options/", s.optionByID)
	mux.HandleFunc("/builds", s.builds)
	mux.HandleFunc("/builds/", s.buildByID)
	mux.HandleFunc("/builds/select/", s.buildSelect)
	mux.HandleFunc("/gather/", s.gatherPage)
	mux.HandleFunc("/export/gather/", s.exportCSV)
	mux.HandleFunc("/export/snapshot/", s.exportSnapshotCSV)
	mux.HandleFunc("/partdb/sync", s.partdbSync)
	mux.HandleFunc("/api/partdb/search", s.partdbSearchAPI)
	mux.HandleFunc("/ibom/import", s.ibomImport)
	mux.HandleFunc("/mcp", s.mcp)
	mux.HandleFunc("/mcp/images", s.mcpImage)
	mux.HandleFunc("/mcp/documents", s.mcpDocument)
	mux.HandleFunc("/manuals/", s.manualByID)
	mux.HandleFunc("/steps/new", s.stepNew)
	mux.HandleFunc("/steps/upload", s.imageUpload)
	mux.HandleFunc("/steps/document", s.documentUpload)
	mux.HandleFunc("/steps/", s.stepByID)
	mux.HandleFunc("/images/", s.imageByID)
	mux.HandleFunc("/documents/", s.documentByID)
	mux.HandleFunc("/assets/model-viewer.min.js", s.modelViewerJS)
	mux.HandleFunc("/assets/model-env.png", s.modelEnvPNG)
	mux.HandleFunc("/assets/app.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(appJSBytes)
	})
	return mux
}

func (s *Server) render(w http.ResponseWriter, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.tmpl.ExecuteTemplate(w, name, data); err != nil {
		log.Printf("template %s: %v", name, err)
	}
}
