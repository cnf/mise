package ibom

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/cnf/mise/internal/naming"
	"github.com/cnf/mise/internal/store"
)

var IbomRe = regexp.MustCompile(`pcbdata\s*=\s*JSON\.parse\(LZString\.decompressFromBase64\("([^"]+)"\)`)

type IBOMData struct {
	Metadata struct {
		Title    string `json:"title"`
		Revision string `json:"revision"`
		Company  string `json:"company"`
		Date     string `json:"date"`
	} `json:"metadata"`
	Bom struct {
		Fields  map[string][]string `json:"fields"`
		Both    [][][]any           `json:"both"`
		Skipped []int               `json:"skipped"`
	} `json:"bom"`
	Footprints []struct {
		Ref   string `json:"ref"`
		Layer string `json:"layer"`
	} `json:"footprints"`
}

// ImportIBOM decodes an ibom.html and creates (or reuses) an assembly for the
// board, returning the assembly id plus the number of components imported.
// Components that share a value and footprint become ONE part and ONE line with
// an aggregated count and the designators as its note (e.g. "C3, C4, C19"),
// rather than a line per reference designator.
//
// The caller also keeps the file itself: the board layout is the reason you
// imported it, so it belongs on the manual too (see the import handler).
func ImportIBOM(db *sql.DB, raw []byte, name string) (int64, int, error) {
	r, err := Import(db, raw, name)
	return r.AssemblyID, r.Components, err
}

// Result says what an import did. On a re-import, Kept lines were updated in
// place (so manual steps that use them still do), Added are new on the board,
// and Removed are gone from it, taking their step picks with them.
type Result struct {
	AssemblyID           int64
	Components           int
	Kept, Added, Removed int
}

// boardLine is one line as the board describes it.
type boardLine struct {
	partID int64
	refs   []string
	qty    float64
	note   string
}

// oldLine is a part line already on the assembly.
type oldLine struct {
	id     int64
	partID int64
	refs   map[string]bool
	used   bool
}

// Import is ImportIBOM with the full Result.
func Import(db *sql.DB, raw []byte, name string) (Result, error) {
	var res Result
	m := IbomRe.FindSubmatch(raw)
	if m == nil {
		return res, fmt.Errorf("no pcbdata blob found — is this an InteractiveHtmlBom file?")
	}
	js, err := DecompressFromBase64(string(m[1]))
	if err != nil {
		return res, fmt.Errorf("decompress pcbdata: %w", err)
	}
	var data IBOMData
	if err := json.Unmarshal([]byte(js), &data); err != nil {
		return res, fmt.Errorf("parse pcbdata: %w", err)
	}

	title := name
	if t := strings.TrimSpace(data.Metadata.Title); t != "" && name == "" {
		title = t
	}
	if title == "" {
		title = "PCB"
	}
	rev := strings.TrimSpace(data.Metadata.Revision)
	if rev != "" {
		title = title + " rev " + rev
	}

	tx, err := db.Begin()
	if err != nil {
		return res, err
	}
	defer tx.Rollback()

	// reuse an existing assembly of the same name, else create it
	var asmID int64
	err = tx.QueryRow(`SELECT id FROM assembly WHERE name=?`, title).Scan(&asmID)
	if err == sql.ErrNoRows {
		r, e := tx.Exec(`INSERT INTO assembly (name, description) VALUES (?,?)`, title,
			strings.TrimSpace(data.Metadata.Company+" "+data.Metadata.Date))
		if e != nil {
			return res, e
		}
		asmID, _ = r.LastInsertId()
	} else if err != nil {
		return res, err
	}
	res.AssemblyID = asmID

	skipped := map[int]bool{}
	for _, s := range data.Bom.Skipped {
		skipped[s] = true
	}

	// bom.Both already groups components that share a value and footprint: each
	// group is a slice of [refdes, fieldIndex] pairs (e.g. [[C3,1],[C4,50],
	// [C19,22]] is one 1µF part placed three times). Walk the groups and emit
	// one line per group — do NOT key by field index, because several field
	// indices share identical fields and that splits one part into many lines
	// with qty=1 each.
	var lines []boardLine
	for _, group := range data.Bom.Both {
		// the group's field index is the same for every member; a group whose
		// members are all skipped (DNP) is dropped.
		fi := -1
		var refs []string
		allSkipped := true
		for _, entry := range group {
			if len(entry) != 2 {
				continue
			}
			ref, ok := entry[0].(string)
			fiF, ok2 := entry[1].(float64)
			if !ok || !ok2 {
				continue
			}
			if fi < 0 {
				fi = int(fiF)
			}
			refs = append(refs, ref)
			if !skipped[int(fiF)] {
				allSkipped = false
			}
		}
		if len(refs) == 0 || allSkipped || (fi >= 0 && skipped[fi]) {
			continue
		}
		fields := data.Bom.Fields[fmt.Sprintf("%d", fi)]
		value, footprint := "", ""
		if len(fields) > 0 {
			value = fields[0]
		}
		if len(fields) > 1 {
			footprint = fields[1]
		}
		pname := value
		if footprint != "" {
			pname = value + " (" + footprint + ")"
		}
		if pname == "" {
			pname = "board part " + fmt.Sprintf("%d", fi)
		}
		pid, err := upsertPartTx(tx, value, footprint, &store.Part{
			Name:        pname,
			Kind:        "electronic",
			Description: footprint,
			Attrs:       mustJSON(map[string]any{"refs": refs, "value": value, "footprint": footprint}),
		})
		if err != nil {
			return res, err
		}
		// the line note carries the refs, plus the board's label when the
		// value is one ("SW1 (Boot)"): naming drops labels from part names,
		// and a merge joins Boot and RST into one part, so this is where
		// "which switch is which" survives.
		note := strings.Join(refs, ", ")
		if l := naming.Label(refs, value, footprint); l != "" {
			note += " (" + l + ")"
		}
		lines = append(lines, boardLine{partID: pid, refs: refs, qty: float64(len(refs)), note: note})
		res.Components += len(refs)
	}
	if err := syncLines(tx, asmID, lines, &res); err != nil {
		return res, err
	}
	return res, tx.Commit()
}

// syncLines makes the assembly's part lines match the board, updating lines in
// place rather than replacing them: a manual step points at lines, and
// deleting a line deletes its step picks (step_line cascades), so a
// delete-and-reinsert re-import wiped every step's parts.
//
// A board line takes over an old line with the same part, preferring the one
// sharing the most designators; failing that, an old line on the same
// designators (the value or footprint changed, but it is still "R7"). Old
// part lines nothing claims are removed. Sub-assembly lines never come from a
// board and are left alone.
func syncLines(tx *sql.Tx, asmID int64, lines []boardLine, res *Result) error {
	rows, err := tx.Query(`SELECT id, part_id, notes FROM assembly_line
		WHERE assembly_id=? AND item_type='part' ORDER BY sort, id`, asmID)
	if err != nil {
		return err
	}
	var old []*oldLine
	for rows.Next() {
		var o oldLine
		var notes string
		if err := rows.Scan(&o.id, &o.partID, &notes); err != nil {
			rows.Close()
			return err
		}
		o.refs = noteRefs(notes)
		old = append(old, &o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	claim := func(b boardLine, samePart bool) *oldLine {
		var best *oldLine
		bestN := -1
		for _, o := range old {
			if o.used || (samePart && o.partID != b.partID) {
				continue
			}
			n := 0
			for _, r := range b.refs {
				if o.refs[r] {
					n++
				}
			}
			if !samePart && n == 0 {
				continue
			}
			if n > bestN {
				best, bestN = o, n
			}
		}
		if best != nil {
			best.used = true
		}
		return best
	}
	match := make([]*oldLine, len(lines))
	for i, b := range lines {
		match[i] = claim(b, true)
	}
	for i, b := range lines {
		if match[i] == nil {
			match[i] = claim(b, false)
		}
	}

	for i, b := range lines {
		if o := match[i]; o != nil {
			if _, err := tx.Exec(`UPDATE assembly_line SET sort=?, part_id=?, qty=?, notes=? WHERE id=?`,
				i, b.partID, b.qty, b.note, o.id); err != nil {
				return err
			}
			res.Kept++
			continue
		}
		if _, err := tx.Exec(`INSERT INTO assembly_line (assembly_id,sort,item_type,part_id,qty,notes)
			VALUES (?,?,'part',?,?,?)`, asmID, i, b.partID, b.qty, b.note); err != nil {
			return err
		}
		res.Added++
	}
	for _, o := range old {
		if o.used {
			continue
		}
		if _, err := tx.Exec(`DELETE FROM assembly_line WHERE id=?`, o.id); err != nil {
			return err
		}
		res.Removed++
	}
	return nil
}

// noteRefs reads the designators back out of a line note written by the
// import: "C3, C4, C19" or "SW1 (Boot)".
func noteRefs(note string) map[string]bool {
	if i := strings.Index(note, " ("); i >= 0 {
		note = note[:i]
	}
	refs := map[string]bool{}
	for _, r := range strings.Split(note, ",") {
		if r = strings.TrimSpace(r); r != "" {
			refs[r] = true
		}
	}
	return refs
}

// upsertPartTx finds the part a board's value + footprint refers to, creating
// it if none exists. It matches on the alias (raw value + footprint), never on
// the display name, so a part renamed since the last import is still found.
// The name is only a fallback for a part that predates aliases or was created
// by hand under exactly the generated name; it then gets the alias too.
func upsertPartTx(tx *sql.Tx, rawValue, footprint string, p *store.Part) (int64, error) {
	id, err := store.FindPartByAlias(tx, rawValue, footprint)
	if err != nil || id != 0 {
		return id, err
	}
	err = tx.QueryRow(`SELECT id FROM part WHERE name=?`, p.Name).Scan(&id)
	if err == sql.ErrNoRows {
		res, e := tx.Exec(`INSERT INTO part (name,kind,description,attrs) VALUES (?,?,?,?)`,
			p.Name, p.Kind, p.Description, orDefault(p.Attrs, "{}"))
		if e != nil {
			return 0, e
		}
		id, err = res.LastInsertId()
	}
	if err != nil {
		return 0, err
	}
	return id, store.AddAlias(tx, rawValue, footprint, id)
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// orDefault returns s, or d when s is blank. Local to this package: the same
// four-line helper exists in web, and sharing it is not worth a dependency.
func orDefault(s, d string) string {
	if strings.TrimSpace(s) == "" {
		return d
	}
	return s
}
