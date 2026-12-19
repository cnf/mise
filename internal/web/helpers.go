package web

import (
	"math"
	"strconv"
	"strings"

	"github.com/cnf/mise/internal/store"
)

func idFromPath(path, prefix string) (int64, error) {
	rest := strings.Trim(strings.TrimPrefix(path, prefix), "/")
	if i := strings.Index(rest, "/"); i >= 0 {
		rest = rest[:i]
	}
	return strconv.ParseInt(rest, 10, 64)
}

// idTail parses the trailing integer of a path, tolerating a trailing slash.
func idTail(path string) (int64, error) {
	path = strings.Trim(path, "/")
	i := strings.LastIndex(path, "/")
	return strconv.ParseInt(path[i+1:], 10, 64)
}

func orDefault(s, d string) string {
	if strings.TrimSpace(s) == "" {
		return d
	}
	return s
}

func orFloat(s string, d float64) float64 {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return d
	}
	return f
}

func parseOptFloat(s string) *float64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil
	}
	return &f
}

func parseOptInt(s string) *int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	i, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return nil
	}
	return &i
}

func TrimNum(f float64) string {
	f = math.Round(f*1e4) / 1e4 // 0.1+0.2 must not print as 0.30000000000000004
	if f == float64(int64(f)) {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func StrFmt(p *float64) string {
	if p == nil {
		return ""
	}
	return strconv.FormatFloat(*p, 'f', 2, 64)
}

func MulFmt(p *float64, q float64) string {
	if p == nil {
		return ""
	}
	return strconv.FormatFloat(*p*q, 'f', 2, 64)
}

func sanitizeFile(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		default:
			return '-'
		}
	}, s)
}

// baseKinds are offered as kind suggestions even before any part uses them.
// Kinds are open text: anything typed becomes a kind.
var baseKinds = []string{"electronic", "fastener", "other"}

// normKind is how a typed kind is stored: trimmed and lower-case, so
// "Fastener" and "fastener " are one kind. Blank is "other".
func normKind(k string) string {
	if k = strings.ToLower(strings.TrimSpace(k)); k == "" {
		return "other"
	}
	return k
}

// kinds lists the kinds to suggest: those in use plus baseKinds.
func (s *Server) kinds() []string {
	k, err := store.PartKinds(s.db, baseKinds...)
	if err != nil {
		return baseKinds
	}
	return k
}

// isPieces reports whether a unit is the default "count of things".
func isPieces(unit string) bool {
	u := strings.ToLower(strings.TrimSpace(unit))
	return u == "" || u == "pcs" || u == "pc"
}

// QtyU formats a quantity with its unit: "4×" for pieces, "40 cm" otherwise.
func QtyU(q float64, unit string) string {
	if isPieces(unit) {
		return TrimNum(q) + "×"
	}
	return TrimNum(q) + " " + unit
}

// UnitLabel is the small caps label under a big quantity: PC/PCS, or the unit.
func UnitLabel(q float64, unit string) string {
	if isPieces(unit) {
		if q == 1 {
			return "PC"
		}
		return "PCS"
	}
	return strings.ToUpper(unit)
}
