package store

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// Schema is applied in order. Each step is idempotent in effect: fresh
// databases run every step from empty, an existing one runs only the Steps it
// has not recorded. migrations table records what has been applied.
//
// Steps that change a CHECK constraint need a table rebuild — SQLite cannot
// alter one in place — so those Steps create a new table, copy, drop, rename.
// That is why this is a migration list rather than a pile of CREATE IF NOT
// EXISTS statements.

var Migrations = []struct {
	Name string
	Stmt string
	// Fn, if set, runs after Stmt in the same transaction, for a backfill that
	// needs Go logic SQL cannot express.
	Fn func(*sql.Tx) error
}{
	{"001_init", `
CREATE TABLE IF NOT EXISTS project (
  id         INTEGER PRIMARY KEY,
  name       TEXT NOT NULL,
  owner_id   INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_project_name ON project(name);

CREATE TABLE IF NOT EXISTS part (
  id            INTEGER PRIMARY KEY,
  name          TEXT NOT NULL,
  kind          TEXT NOT NULL DEFAULT 'other',
  description   TEXT NOT NULL DEFAULT '',
  unit_price    REAL,
  currency      TEXT NOT NULL DEFAULT 'EUR',
  vendor_url    TEXT NOT NULL DEFAULT '',
  datasheet_url TEXT NOT NULL DEFAULT '',
  partdb_id     INTEGER,
  attrs         TEXT NOT NULL DEFAULT '{}',
  notes         TEXT NOT NULL DEFAULT '',
  owner_id      INTEGER NOT NULL DEFAULT 1,
  created_at    TEXT NOT NULL DEFAULT (datetime('now')),
  updated_at    TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_part_name ON part(name);

CREATE TABLE IF NOT EXISTS assembly (
  id          INTEGER PRIMARY KEY,
  name        TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  project_id  INTEGER REFERENCES project(id) ON DELETE SET NULL,
  owner_id    INTEGER NOT NULL DEFAULT 1,
  created_at  TEXT NOT NULL DEFAULT (datetime('now')),
  updated_at  TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_assembly_name ON assembly(name);

CREATE TABLE IF NOT EXISTS assembly_line (
  id                INTEGER PRIMARY KEY,
  assembly_id       INTEGER NOT NULL REFERENCES assembly(id) ON DELETE CASCADE,
  sort              INTEGER NOT NULL DEFAULT 0,
  item_type         TEXT NOT NULL CHECK (item_type IN ('part','assembly')),
  part_id           INTEGER REFERENCES part(id) ON DELETE RESTRICT,
  child_assembly_id INTEGER REFERENCES assembly(id) ON DELETE RESTRICT,
  qty               REAL NOT NULL DEFAULT 1,
  dnp               INTEGER NOT NULL DEFAULT 0,
  notes             TEXT NOT NULL DEFAULT '',
  CHECK (
    (item_type = 'part'     AND part_id IS NOT NULL AND child_assembly_id IS NULL) OR
    (item_type = 'assembly' AND child_assembly_id IS NOT NULL AND part_id IS NULL)
  ),
  CHECK (child_assembly_id IS NULL OR child_assembly_id <> assembly_id)
);
CREATE INDEX IF NOT EXISTS idx_line_assembly ON assembly_line(assembly_id);

CREATE TABLE IF NOT EXISTS build (
  id          INTEGER PRIMARY KEY,
  name        TEXT,
  assembly_id INTEGER NOT NULL REFERENCES assembly(id) ON DELETE RESTRICT,
  selections  TEXT NOT NULL DEFAULT '{}',
  snapshot    TEXT,
  frozen_at   TEXT,
  owner_id    INTEGER NOT NULL DEFAULT 1,
  created_at  TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE TABLE IF NOT EXISTS partdb_cache (
  partdb_id     INTEGER PRIMARY KEY,
  name          TEXT NOT NULL DEFAULT '',
  mpn           TEXT NOT NULL DEFAULT '',
  manufacturer  TEXT NOT NULL DEFAULT '',
  description   TEXT NOT NULL DEFAULT '',
  datasheet_url TEXT NOT NULL DEFAULT '',
  fetched_at    TEXT NOT NULL DEFAULT (datetime('now'))
);

INSERT OR IGNORE INTO project (id, name) VALUES (1, 'Default');
`, nil},

	// 002 adds variant slots: a named point in an assembly where the builder
	// picks one of several alternatives (PCB rev A/B/C, faller type 1/2). A slot
	// is a third kind of line, so assembly_line must be rebuilt to widen its
	// CHECK constraint.
	{"002_variant_slots", `
CREATE TABLE IF NOT EXISTS variant_slot (
  id          INTEGER PRIMARY KEY,
  assembly_id INTEGER NOT NULL REFERENCES assembly(id) ON DELETE CASCADE,
  name        TEXT NOT NULL,
  notes       TEXT NOT NULL DEFAULT '',
  sort        INTEGER NOT NULL DEFAULT 0,
  created_at  TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX IF NOT EXISTS idx_slot_assembly ON variant_slot(assembly_id);

CREATE TABLE IF NOT EXISTS variant_option (
  id                INTEGER PRIMARY KEY,
  slot_id           INTEGER NOT NULL REFERENCES variant_slot(id) ON DELETE CASCADE,
  label             TEXT NOT NULL,
  target_type       TEXT NOT NULL CHECK (target_type IN ('part','assembly')),
  part_id           INTEGER REFERENCES part(id) ON DELETE RESTRICT,
  child_assembly_id INTEGER REFERENCES assembly(id) ON DELETE RESTRICT,
  qty               REAL NOT NULL DEFAULT 1,
  notes             TEXT NOT NULL DEFAULT '',
  is_default        INTEGER NOT NULL DEFAULT 0,
  sort              INTEGER NOT NULL DEFAULT 0,
  CHECK (
    (target_type = 'part'     AND part_id IS NOT NULL AND child_assembly_id IS NULL) OR
    (target_type = 'assembly' AND child_assembly_id IS NOT NULL AND part_id IS NULL)
  )
);
CREATE INDEX IF NOT EXISTS idx_option_slot ON variant_option(slot_id);

CREATE TABLE assembly_line_new (
  id                INTEGER PRIMARY KEY,
  assembly_id       INTEGER NOT NULL REFERENCES assembly(id) ON DELETE CASCADE,
  sort              INTEGER NOT NULL DEFAULT 0,
  item_type         TEXT NOT NULL CHECK (item_type IN ('part','assembly','slot')),
  part_id           INTEGER REFERENCES part(id) ON DELETE RESTRICT,
  child_assembly_id INTEGER REFERENCES assembly(id) ON DELETE RESTRICT,
  slot_id           INTEGER REFERENCES variant_slot(id) ON DELETE CASCADE,
  qty               REAL NOT NULL DEFAULT 1,
  dnp               INTEGER NOT NULL DEFAULT 0,
  notes             TEXT NOT NULL DEFAULT '',
  CHECK (
    (item_type = 'part'     AND part_id IS NOT NULL AND child_assembly_id IS NULL AND slot_id IS NULL) OR
    (item_type = 'assembly' AND child_assembly_id IS NOT NULL AND part_id IS NULL AND slot_id IS NULL) OR
    (item_type = 'slot'     AND slot_id IS NOT NULL AND part_id IS NULL AND child_assembly_id IS NULL)
  ),
  CHECK (child_assembly_id IS NULL OR child_assembly_id <> assembly_id)
);
INSERT INTO assembly_line_new (id, assembly_id, sort, item_type, part_id, child_assembly_id, qty, dnp, notes)
  SELECT id, assembly_id, sort, item_type, part_id, child_assembly_id, qty, dnp, notes FROM assembly_line;
DROP TABLE assembly_line;
ALTER TABLE assembly_line_new RENAME TO assembly_line;
CREATE INDEX IF NOT EXISTS idx_line_assembly ON assembly_line(assembly_id);
`, nil},

	// 003 adds the authored manual: ordered Steps per assembly, optional images,
	// and Steps that pull in a sub-assembly's (or a slot's chosen) manual. A step
	// carries the same item_type shape as an assembly line, so the manual tree
	// resolves variant choices exactly the way the gather does.
	{"003_manual", `
CREATE TABLE IF NOT EXISTS manual_step (
  id                INTEGER PRIMARY KEY,
  assembly_id       INTEGER NOT NULL REFERENCES assembly(id) ON DELETE CASCADE,
  sort              INTEGER NOT NULL DEFAULT 0,
  item_type         TEXT NOT NULL CHECK (item_type IN ('note','assembly','slot')),
  title             TEXT NOT NULL DEFAULT '',
  body              TEXT NOT NULL DEFAULT '',
  child_assembly_id INTEGER REFERENCES assembly(id) ON DELETE RESTRICT,
  slot_id           INTEGER REFERENCES variant_slot(id) ON DELETE RESTRICT,
  created_at        TEXT NOT NULL DEFAULT (datetime('now')),
  updated_at        TEXT NOT NULL DEFAULT (datetime('now')),
  CHECK (
    (item_type = 'note'     AND child_assembly_id IS NULL     AND slot_id IS NULL) OR
    (item_type = 'assembly' AND child_assembly_id IS NOT NULL AND slot_id IS NULL) OR
    (item_type = 'slot'     AND slot_id IS NOT NULL           AND child_assembly_id IS NULL)
  ),
  CHECK (child_assembly_id IS NULL OR child_assembly_id <> assembly_id)
);
CREATE INDEX IF NOT EXISTS idx_step_assembly ON manual_step(assembly_id);

CREATE TABLE IF NOT EXISTS step_image (
  id         INTEGER PRIMARY KEY,
  step_id    INTEGER NOT NULL REFERENCES manual_step(id) ON DELETE CASCADE,
  sort       INTEGER NOT NULL DEFAULT 0,
  filename   TEXT NOT NULL DEFAULT '',
  mime       TEXT NOT NULL DEFAULT '',
  caption    TEXT NOT NULL DEFAULT '',
  size       INTEGER NOT NULL DEFAULT 0,
  bytes      BLOB NOT NULL,
  created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX IF NOT EXISTS idx_image_step ON step_image(step_id);
`, nil},

	// 004 embeds a KiCad InteractiveHtmlBom file as a step's own content: the
	// board is stored (like an image) and served from /documents/{id}, to be
	// shown in an iframe on the manual page. This is what makes phase 3's
	// "phase 4" note real, and it needs a new step type, so manual_step is
	// rebuilt to widen its CHECK constraint.
	{"004_documents", `
CREATE TABLE IF NOT EXISTS document (
  id         INTEGER PRIMARY KEY,
  step_id    INTEGER NOT NULL REFERENCES manual_step(id) ON DELETE CASCADE,
  filename   TEXT NOT NULL DEFAULT '',
  mime       TEXT NOT NULL DEFAULT 'text/html; charset=utf-8',
  size       INTEGER NOT NULL DEFAULT 0,
  bytes      BLOB NOT NULL,
  created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX IF NOT EXISTS idx_document_step ON document(step_id);

CREATE TABLE IF NOT EXISTS manual_step_new (
  id                INTEGER PRIMARY KEY,
  assembly_id       INTEGER NOT NULL REFERENCES assembly(id) ON DELETE CASCADE,
  sort              INTEGER NOT NULL DEFAULT 0,
  item_type         TEXT NOT NULL CHECK (item_type IN ('note','assembly','slot','document')),
  title             TEXT NOT NULL DEFAULT '',
  body              TEXT NOT NULL DEFAULT '',
  child_assembly_id INTEGER REFERENCES assembly(id) ON DELETE RESTRICT,
  slot_id           INTEGER REFERENCES variant_slot(id) ON DELETE RESTRICT,
  created_at        TEXT NOT NULL DEFAULT (datetime('now')),
  updated_at        TEXT NOT NULL DEFAULT (datetime('now')),
  CHECK (
    (item_type = 'note'     AND child_assembly_id IS NULL     AND slot_id IS NULL) OR
    (item_type = 'document' AND child_assembly_id IS NULL     AND slot_id IS NULL) OR
    (item_type = 'assembly' AND child_assembly_id IS NOT NULL AND slot_id IS NULL) OR
    (item_type = 'slot'     AND slot_id IS NOT NULL           AND child_assembly_id IS NULL)
  ),
  CHECK (child_assembly_id IS NULL OR child_assembly_id <> assembly_id)
);
INSERT INTO manual_step_new (id, assembly_id, sort, item_type, title, body, child_assembly_id, slot_id, created_at, updated_at)
  SELECT id, assembly_id, sort, item_type, title, body, child_assembly_id, slot_id, created_at, updated_at FROM manual_step;
DROP TABLE manual_step;
ALTER TABLE manual_step_new RENAME TO manual_step;
CREATE INDEX IF NOT EXISTS idx_step_assembly ON manual_step(assembly_id);
`, nil},

	// 005 gives MPN and manufacturer their own columns. They used to be tucked into
	// the free-form attrs JSON by the Part-DB picker; attrs stays, read-only, for
	// the iBOM import data (refs/value/footprint).
	{"005_part_mpn", `
ALTER TABLE part ADD COLUMN mpn TEXT NOT NULL DEFAULT '';
ALTER TABLE part ADD COLUMN manufacturer TEXT NOT NULL DEFAULT '';
UPDATE part SET
  mpn = COALESCE(json_extract(attrs, '$.mpn'), ''),
  manufacturer = COALESCE(json_extract(attrs, '$.manufacturer'), '')
WHERE json_valid(attrs);
`, nil},

	// 006 lets a manual step list the assembly lines it needs ("you will need
	// these for this step"). It points at the line, not a copy, so the quantity
	// and name follow the assembly; removing the line removes the mention.
	{"006_step_lines", `
CREATE TABLE IF NOT EXISTS step_line (
  step_id INTEGER NOT NULL REFERENCES manual_step(id) ON DELETE CASCADE,
  line_id INTEGER NOT NULL REFERENCES assembly_line(id) ON DELETE CASCADE,
  PRIMARY KEY (step_id, line_id)
);
`, nil},

	// 007 lets a step need only some of a line ("2 of the 4 bolts"). NULL means
	// the whole line, so existing picks are unchanged.
	{"007_step_line_qty", `
ALTER TABLE step_line ADD COLUMN qty REAL;
`, nil},

	// 008 gives a part a unit, so a quantity can be 40 cm of wire rather than
	// 40 pieces. Quantities stay plain numbers; the unit only labels them.
	{"008_part_unit", `
ALTER TABLE part ADD COLUMN unit TEXT NOT NULL DEFAULT 'pcs';
`, nil},

	// 009 rotates a photo without touching the stored file: the original bytes
	// stay as uploaded and the rotation (0/90/180/270) is applied when shown.
	{"009_image_rotation", `
ALTER TABLE step_image ADD COLUMN rotation INTEGER NOT NULL DEFAULT 0;
`, nil},

	// 010 gives the iBOM import a way to recognise a part that is not its
	// name: an alias maps the board's raw value + footprint to a part, so a
	// renamed part is still found on re-import. value_key is value.Key (the
	// parsed number, so "1k" and "1kΩ" are one key); the backfill needs that Go
	// parser, hence Fn.
	{"010_part_alias", `
CREATE TABLE IF NOT EXISTS part_alias (
  value_key TEXT NOT NULL,
  footprint TEXT NOT NULL,
  part_id   INTEGER NOT NULL REFERENCES part(id) ON DELETE CASCADE,
  PRIMARY KEY (value_key, footprint)
);
CREATE INDEX IF NOT EXISTS idx_alias_part ON part_alias(part_id);
`, backfillPartAliases},

	// 011 stores the name template per part kind ("{prefix} {value}
	// {package}"), so changing the naming scheme is an edit, not a release. A
	// kind with no row uses the built-in default.
	{"011_name_template", `
CREATE TABLE IF NOT EXISTS name_template (
  kind     TEXT PRIMARY KEY,
  template TEXT NOT NULL
);
`, nil},

	// 012 remembers which proposed name the user already answered for a part
	// (accepted, edited or rejected), so a rejected proposal does not come back
	// on every visit. A template change yields a new proposal, which is asked
	// again.
	{"012_name_decision", `
CREATE TABLE IF NOT EXISTS name_decision (
  part_id  INTEGER PRIMARY KEY REFERENCES part(id) ON DELETE CASCADE,
  proposed TEXT NOT NULL
);
`, nil},

	// 013 stores the naming fields the assistant read for a part (JSON of
	// naming.Fields) and its one-line note on what it changed and why. When
	// present they replace the rule-derived fields; the name still comes from
	// the template, and still goes through review.
	{"013_part_fields", `
CREATE TABLE IF NOT EXISTS part_fields (
  part_id INTEGER PRIMARY KEY REFERENCES part(id) ON DELETE CASCADE,
  fields  TEXT NOT NULL,
  note    TEXT NOT NULL DEFAULT ''
);
`, nil},
	// which version of the assistant's instructions gave the answer; '' is
	// "before versions were recorded", i.e. older than any current one
	{"014_part_fields_prompt", `
ALTER TABLE part_fields ADD COLUMN prompt TEXT NOT NULL DEFAULT '';
`, nil},

	// 015: naming values the user typed for a part (JSON object, placeholder
	// name -> value). They outrank the assistant and the rules, and are the
	// way to name a part when no assistant is configured.
	{"015_part_fields_own", `
ALTER TABLE part_fields ADD COLUMN own TEXT NOT NULL DEFAULT '{}';
`, nil},

	// 016: an agent builds assemblies as drafts the user reviews. A draft is
	// an ordinary assembly with a flag; parts the agent created for it point
	// at it, so discarding the draft can take them along and accepting it
	// keeps them.
	{"016_drafts", `
ALTER TABLE assembly ADD COLUMN draft INTEGER NOT NULL DEFAULT 0;
ALTER TABLE part ADD COLUMN draft_assembly_id INTEGER REFERENCES assembly(id) ON DELETE SET NULL;
`, nil},
}

// OpenDB opens (creating if needed) the SQLite database at path and applies any
// migrations it has not recorded. Foreign keys must be enabled per-connection.
func OpenDB(path string) (*sql.DB, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		return nil, err
	}
	if err := Migrate(db); err != nil {
		return nil, err
	}
	return db, nil
}

func Migrate(db *sql.DB) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS migrations (
		name TEXT PRIMARY KEY,
		applied_at TEXT NOT NULL DEFAULT (datetime('now'))
	)`); err != nil {
		return err
	}
	for _, m := range Migrations {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM migrations WHERE name=?`, m.Name).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		if err := applyMigration(db, m.Stmt, m.Fn); err != nil {
			return fmt.Errorf("migration %s: %w", m.Name, err)
		}
		if _, err := db.Exec(`INSERT INTO migrations (name) VALUES (?)`, m.Name); err != nil {
			return err
		}
	}
	return nil
}

// applyMigration runs one step. Foreign keys are disabled for the duration
// because a table rebuild drops and renames tables that other tables reference;
// the pragma is a no-op inside a transaction, so it is set outside one.
func applyMigration(db *sql.DB, stmt string, fn func(*sql.Tx) error) error {
	if _, err := db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		return err
	}
	defer db.Exec(`PRAGMA foreign_keys=ON`)

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(stmt); err != nil {
		tx.Rollback()
		return err
	}
	if fn != nil {
		if err := fn(tx); err != nil {
			tx.Rollback()
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// A rebuild can leave rows orphaned only if the copied data was already
	// inconsistent; check rather than assume.
	var bad int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&bad); err != nil {
		return nil // pragma unavailable on this build; nothing to report
	}
	if bad > 0 {
		return fmt.Errorf("%d foreign-key violations after migration", bad)
	}
	return nil
}
