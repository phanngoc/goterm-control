package bop

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Import — getting data IN. Attio's first screen for a new workspace is "import
// a CSV", and with no way in but typing, bop.db stayed empty. Rows arrive as
// text (a CSV cell, a form field, a webhook payload) and are converted to each
// attribute's type here, then go through CreateRecord/UpdateRecord like any
// other write: same validation, permissions, events and automation rules.

// MaxImportRows bounds one import call; a bigger file is split by the caller.
const MaxImportRows = 5000

// ImportOptions controls how rows become records.
type ImportOptions struct {
	// UpsertBy is an attribute slug: a row whose value matches an existing
	// record updates it instead of creating a new one. Empty = always create.
	UpsertBy string `json:"upsert_by,omitempty"`
	// DryRun converts and validates every row — each one is written and
	// rolled back — but keeps nothing. (Two rows that clash with EACH OTHER on
	// a unique value are only caught by the real import.)
	DryRun bool `json:"dry_run,omitempty"`
}

// ImportError is one row that could not be written (row is 1-based, data rows).
type ImportError struct {
	Row   int    `json:"row"`
	Error string `json:"error"`
}

// ImportReport says what an import did.
type ImportReport struct {
	Object  string        `json:"object"`
	Created int           `json:"created"`
	Updated int           `json:"updated"`
	Skipped int           `json:"skipped"`
	Errors  []ImportError `json:"errors,omitempty"`
	// Ignored lists columns that are not attributes (or are owned by a
	// workflow, which only a transition may set).
	Ignored []string `json:"ignored,omitempty"`
	IDs     []string `json:"ids,omitempty"`
}

// ImportRecords writes rows (column -> text) into object. Columns are matched
// to attributes by slug, then by name, case-insensitively.
func (s *Store) ImportRecords(a Actor, object string, rows []map[string]string, opt ImportOptions) (*ImportReport, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	if len(rows) > MaxImportRows {
		return nil, invalid("%d rows: at most %d per import", len(rows), MaxImportRows)
	}
	obj, err := s.Object(a, object)
	if err != nil {
		return nil, err
	}
	rep := &ImportReport{Object: obj.Slug}
	cols := map[string]*Attribute{}
	ignored := map[string]bool{}
	for _, r := range rows {
		for col := range r {
			if _, ok := cols[col]; ok || ignored[col] {
				continue
			}
			at := matchColumn(obj, col)
			if at == nil || at.Config.Workflow != "" {
				ignored[col] = true
				continue
			}
			cols[col] = at
		}
	}
	for c := range ignored {
		rep.Ignored = append(rep.Ignored, c)
	}
	var key *Attribute
	if opt.UpsertBy != "" {
		if key = obj.Attr(opt.UpsertBy); key == nil {
			return nil, invalid("upsert_by: %s has no attribute %q", obj.Slug, opt.UpsertBy)
		}
	}

	for i, r := range rows {
		n := i + 1
		values := map[string]any{}
		var rowErr error
		for col, raw := range r {
			at := cols[col]
			if at == nil {
				continue
			}
			v, err := s.FromText(a, at, raw)
			if err != nil {
				rowErr = fmt.Errorf("%s: %v", col, err)
				break
			}
			if v != nil {
				values[at.Slug] = v
			}
		}
		if rowErr == nil && len(values) == 0 {
			rep.Skipped++
			continue
		}
		if rowErr != nil {
			rep.Errors = append(rep.Errors, ImportError{Row: n, Error: rowErr.Error()})
			continue
		}
		existing := ""
		if key != nil && values[key.Slug] != nil {
			if existing, err = s.findBy(a, obj.Slug, key.Slug, values[key.Slug]); err != nil {
				rep.Errors = append(rep.Errors, ImportError{Row: n, Error: err.Error()})
				continue
			}
		}
		if opt.DryRun {
			// The real write, rolled back: options, required fields, unique
			// values and hooks are judged exactly as they will be.
			if err := s.rehearse(func(t *sql.Tx) error {
				if existing != "" {
					return s.updateRecord(t, a, existing, values, writeOpts{})
				}
				_, err := s.createRecord(t, a, obj.Slug, values, writeOpts{})
				return err
			}); err != nil {
				rep.Errors = append(rep.Errors, ImportError{Row: n, Error: err.Error()})
				continue
			}
			if existing != "" {
				rep.Updated++
			} else {
				rep.Created++
			}
			continue
		}
		if existing != "" {
			if _, err := s.UpdateRecord(a, existing, values); err != nil {
				rep.Errors = append(rep.Errors, ImportError{Row: n, Error: err.Error()})
				continue
			}
			rep.Updated++
			rep.IDs = append(rep.IDs, existing)
			continue
		}
		rec, err := s.CreateRecord(a, obj.Slug, values)
		if err != nil {
			rep.Errors = append(rep.Errors, ImportError{Row: n, Error: err.Error()})
			continue
		}
		rep.Created++
		rep.IDs = append(rep.IDs, rec.ID)
	}
	if len(rep.IDs) > 200 {
		rep.IDs = rep.IDs[:200]
	}
	return rep, nil
}

// rehearse runs fn in a transaction that is always rolled back.
func (s *Store) rehearse(fn func(*sql.Tx) error) error {
	t, err := s.conn.Begin()
	if err != nil {
		return err
	}
	defer t.Rollback()
	return fn(t)
}

// UpsertRecord creates or updates ONE record from typed or text values — the
// path a webhook takes. Returns the record and whether it was created.
func (s *Store) UpsertRecord(a Actor, object, upsertBy string, values map[string]any) (*Record, bool, error) {
	obj, err := s.Object(a, object)
	if err != nil {
		return nil, false, err
	}
	clean := map[string]any{}
	for k, v := range values {
		at := matchColumn(obj, k)
		if at == nil || at.Config.Workflow != "" {
			continue
		}
		if str, ok := v.(string); ok {
			if v, err = s.FromText(a, at, str); err != nil {
				return nil, false, invalid("%s: %v", k, err)
			}
		}
		if v != nil {
			clean[at.Slug] = v
		}
	}
	if len(clean) == 0 {
		return nil, false, invalid("no value matches an attribute of %s", obj.Slug)
	}
	if upsertBy != "" && clean[upsertBy] != nil {
		id, err := s.findBy(a, obj.Slug, upsertBy, clean[upsertBy])
		if err != nil {
			return nil, false, err
		}
		if id != "" {
			rec, err := s.UpdateRecord(a, id, clean)
			return rec, false, err
		}
	}
	rec, err := s.CreateRecord(a, obj.Slug, clean)
	return rec, err == nil, err
}

func matchColumn(obj *Object, col string) *Attribute {
	c := strings.ToLower(strings.TrimSpace(col))
	if c == "" {
		return nil
	}
	norm := strings.NewReplacer(" ", "_", "-", "_").Replace(c)
	for i := range obj.Attributes {
		at := &obj.Attributes[i]
		if at.Slug == c || at.Slug == norm || strings.EqualFold(at.Name, strings.TrimSpace(col)) {
			return at
		}
	}
	return nil
}

// findBy returns the id of the record whose attribute equals v ("" if none).
func (s *Store) findBy(a Actor, object, attr string, v any) (string, error) {
	if l, ok := v.([]any); ok {
		if len(l) == 0 {
			return "", nil
		}
		v = l[0]
	}
	res, err := s.Query(a, Query{Object: object, Filter: &Filter{Attr: attr, Op: "eq", Value: v}, Limit: 2})
	if err != nil {
		return "", err
	}
	if len(res.Records) == 0 {
		return "", nil
	}
	if len(res.Records) > 1 {
		return "", invalid("%s = %v matches more than one record", attr, v)
	}
	return res.Records[0].ID, nil
}

// FromText converts one text cell to the value attribute at expects. An empty
// cell is nil (no value). Validation proper stays with normalize.
func (s *Store) FromText(a Actor, at *Attribute, raw string) (any, error) {
	t := strings.TrimSpace(raw)
	if t == "" {
		return nil, nil
	}
	if at.Multi || at.Type == TypeMultiSelect {
		var parts []string
		sep := ";"
		if !strings.ContainsAny(t, ";|") {
			sep = ","
		} else if strings.Contains(t, "|") && !strings.Contains(t, ";") {
			sep = "|"
		}
		for _, p := range strings.Split(t, sep) {
			if p = strings.TrimSpace(p); p != "" {
				parts = append(parts, p)
			}
		}
		out := make([]any, 0, len(parts))
		for _, p := range parts {
			v, err := s.scalarText(a, at, p)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	}
	return s.scalarText(a, at, t)
}

func (s *Store) scalarText(a Actor, at *Attribute, t string) (any, error) {
	switch at.Type {
	case TypeNumber, TypeRating:
		return parseNumber(t, false)
	case TypeCurrency:
		return parseNumber(t, true)
	case TypeCheckbox:
		switch strings.ToLower(t) {
		case "1", "true", "yes", "y", "x", "có", "co", "✓", "✔":
			return true, nil
		case "0", "false", "no", "n", "không", "khong", "":
			return false, nil
		}
		return nil, fmt.Errorf("want yes/no, got %q", t)
	case TypeSelect, TypeMultiSelect, TypeStatus:
		for _, o := range at.Config.Options {
			if strings.EqualFold(o.Value, t) || (o.Label != "" && strings.EqualFold(o.Label, t)) {
				return o.Value, nil
			}
		}
		return t, nil // normalize reports the unknown option
	case TypeDate:
		if len(t) >= 10 && t[4] == '-' {
			return t[:10], nil
		}
		// dd/mm/yyyy, the way a Vietnamese spreadsheet writes it
		if p := strings.Split(t, "/"); len(p) == 3 && len(p[2]) == 4 {
			return fmt.Sprintf("%s-%02s-%02s", p[2], p[1], p[0]), nil
		}
		return t, nil
	case TypeRecord:
		if strings.HasPrefix(t, "rec_") {
			return t, nil
		}
		target, err := s.Object(a, at.Config.Target)
		if err != nil {
			return nil, err
		}
		if target.TitleAttr == "" {
			return nil, fmt.Errorf("give a record id (rec_…) for %s", at.Slug)
		}
		id, err := s.findBy(a, target.Slug, target.TitleAttr, t)
		if err != nil {
			return nil, err
		}
		if id == "" {
			return nil, fmt.Errorf("no %s named %q", target.Singular, t)
		}
		return id, nil
	}
	return t, nil
}

// parseNumber reads "1,234.5", "1.234.567" (vi-VN thousands), "1 234,5", "12%".
// money is a currency cell: "15.000" there is fifteen thousand đồng, the way a
// Vietnamese price is written, not fifteen.
func parseNumber(t string, money bool) (float64, error) {
	s := strings.NewReplacer(" ", "", " ", "", "_", "", "%", "", "₫", "", "đ", "", "$", "", "VND", "", "vnd", "").Replace(t)
	dots, commas := strings.Count(s, "."), strings.Count(s, ",")
	switch {
	case dots > 0 && commas > 0:
		if strings.LastIndex(s, ",") > strings.LastIndex(s, ".") { // 1.234,5
			s = strings.ReplaceAll(s, ".", "")
			s = strings.Replace(s, ",", ".", 1)
		} else { // 1,234.5
			s = strings.ReplaceAll(s, ",", "")
		}
	case dots > 1: // 1.234.567
		s = strings.ReplaceAll(s, ".", "")
	case commas > 1: // 1,234,567
		s = strings.ReplaceAll(s, ",", "")
	case dots == 1 && money && len(s)-strings.Index(s, ".")-1 == 3:
		s = strings.ReplaceAll(s, ".", "")
	case commas == 1:
		if i := strings.Index(s, ","); len(s)-i-1 == 3 { // 1,234
			s = strings.ReplaceAll(s, ",", "")
		} else { // 12,5
			s = strings.Replace(s, ",", ".", 1)
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, errors.New("want a number, got " + strconv.Quote(t))
	}
	return f, nil
}
