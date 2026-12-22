// Command mise serves the BOM & assembly-manual app.
package main

import (
	"flag"
	"log"
	"net/http"
	"os"
	"path/filepath"

	"github.com/cnf/mise/internal/llm"
	"github.com/cnf/mise/internal/store"
	"github.com/cnf/mise/internal/web"
	"github.com/cnf/mise/internal/xdg"
)

func main() {
	var (
		addr   = flag.String("addr", ":8055", "listen address")
		dbPath = flag.String("db", xdg.DBPath(), "path to sqlite database")
		llmURL = flag.String("llm-url", os.Getenv("MISE_LLM_URL"), "OpenAI-compatible API base for the naming assistant, e.g. http://host:port/v1 (off when empty)")
		base   = flag.String("base", os.Getenv("MISE_BASE"), "URL path prefix when served behind a reverse proxy, e.g. /mise")
		llmMod = flag.String("llm-model", os.Getenv("MISE_LLM_MODEL"), "model name for the naming assistant")
	)
	flag.Parse()
	// the key only comes from the environment, so it never shows in ps
	llmKey := os.Getenv("MISE_LLM_KEY")

	// The default lives under $XDG_DATA_HOME; make sure its directory exists.
	if err := os.MkdirAll(filepath.Dir(*dbPath), 0o700); err != nil {
		log.Fatalf("data dir: %v", err)
	}
	db, err := store.OpenDB(*dbPath)
	if err != nil {
		log.Fatalf("db: %v", err)
	}
	defer db.Close()

	srv, err := web.New(db)
	if err != nil {
		log.Fatalf("templates: %v", err)
	}
	srv.SetBase(*base)
	if c := llm.New(*llmURL, *llmMod, llmKey); c != nil {
		srv.SetAssistant(c)
		log.Printf("naming assistant: %s at %s", c.Model, c.URL)
	}

	log.Printf("mise listening on %s%s (db=%s)", *addr, *base, *dbPath)
	log.Fatal(http.ListenAndServe(*addr, srv.Handler()))
}
