package bop

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// View & Query Engine — the query half.
//
// A Query is JSON a UI, an API caller or an agent can write. It compiles to
// parameterised SQL: attribute slugs are looked up in metadata (and match
// slugRe) before they reach a JSON path, and every value is a bound
// argument, so nothing a caller types becomes SQL.

// Filter is a condition tree. Exactly one of And, Or, Not or Attr is set.
type Filter struct {
	And   []Filter `json:"and,omitempty"`
	Or    []Filter `json:"or,omitempty"`
	Not   *Filter  `json:"not,omitempty"`
	Attr  string   `json:"attr,omitempty"`
	Op    string   `json:"op,omitempty"`
	Value any      `json:"value,omitempty"`
}

// SortKey orders results; Dir is asc (default) or desc.
type SortKey struct {
	Attr string `json:"attr"`
	Dir  string `json:"dir,omitempty"`
}

// Query selects records of an object, or entries of a list.
type Query struct {
	Object string    `json:"object,omitempty"`
	List   string    `json:"list,omitempty"`
	Filter *Filter   `json:"filter,omitempty"`
	Sort   []SortKey `json:"sort,omitempty"`
	Limit  int       `json:"limit,omitempty"`
	Offset int       `json:"offset,omitempty"`
}

// Result holds records (object query) or entries (list query).
type Result struct {
	Total   int      `json:"total"`
	Records []Record `json:"records,omitempty"`
	Entries []Entry  `json:"entries,omitempty"`
}

// systemFields are columns every record has.
var systemFields = map[string]*Attribute{
	"id":         {Slug: "id", Type: TypeText},
	"created_at": {Slug: "created_at", Type: TypeText},
	"updated_at": {Slug: "updated_at", Type: TypeText},
	"created_by": {Slug: "created_by", Type: TypeText},
}

type compiler struct {
	s     *Store
	a     Actor
	obj   *Object
	list  *List
	alias string // records alias: r, or x1, x2… inside a relation path
	depth int    // how many relation steps deep this compiler is
	wfs   []Workflow
	args  []any
	// db reads schema while compiling; the store's pool unless a caller
	// compiles inside its own transaction.
	db querier
}

func (c *compiler) q() querier {
	if c.db != nil {
		return c.db
	}
	return c.s.conn
}

// maxPathDepth bounds relation paths: each step is a nested EXISTS.
const maxPathDepth = 3

type field struct {
	expr   string     // SQL yielding the stored value
	path   string     // for multi: the json_each source, e.g. r.data, '$.tags'
	at     *Attribute // its definition
	system bool
	entry  bool // a list entry's value, not the record's
}

func (c *compiler) field(path string) (*field, error) {
	if at, ok := systemFields[path]; ok {
		return &field{expr: c.alias + "." + path, at: at, system: true}, nil
	}
	table, slug, attrs, owner := c.alias, path, c.obj, c.obj.Slug
	if rest, ok := strings.CutPrefix(path, "entry."); ok {
		if c.list == nil {
			return nil, invalid("%q: entry fields exist only in a list query", path)
		}
		table, slug, attrs, owner = "e", rest, c.list.asObject(), c.list.Slug
	}
	at := attrs.Attr(slug)
	if at == nil || !slugRe.MatchString(slug) {
		return nil, invalid("%s has no attribute %q", owner, slug)
	}
	src := fmt.Sprintf("%s.data, '$.%s'", table, slug)
	return &field{expr: "json_extract(" + src + ")", path: src, at: at, entry: table == "e"}, nil
}

// vis is the visibility predicate for a records alias, its args appended.
func (c *compiler) vis(alias string) string {
	p, args := vis(c.a, alias, "read")
	c.args = append(c.args, args...)
	return p
}

func (c *compiler) arg(v any) string {
	c.args = append(c.args, v)
	return "?"
}

func (c *compiler) cond(f *Filter) (string, error) {
	n := 0
	for _, set := range []bool{len(f.And) > 0, len(f.Or) > 0, f.Not != nil, f.Attr != ""} {
		if set {
			n++
		}
	}
	if n != 1 {
		return "", invalid("a filter node needs exactly one of and, or, not, attr")
	}
	switch {
	case len(f.And) > 0 || len(f.Or) > 0:
		parts, join := f.And, " AND "
		if len(f.Or) > 0 {
			parts, join = f.Or, " OR "
		}
		var out []string
		for i := range parts {
			s, err := c.cond(&parts[i])
			if err != nil {
				return "", err
			}
			out = append(out, s)
		}
		return "(" + strings.Join(out, join) + ")", nil
	case f.Not != nil:
		s, err := c.cond(f.Not)
		if err != nil {
			return "", err
		}
		return "NOT " + s, nil
	}
	if head, rest, ok := strings.Cut(f.Attr, "."); ok && head != "entry" {
		return c.relation(head, rest, f)
	}
	fd, err := c.field(f.Attr)
	if err != nil {
		return "", err
	}
	return c.compare(fd, f)
}

// relation compiles "company.name": some linked record satisfies the rest.
func (c *compiler) relation(head, rest string, f *Filter) (string, error) {
	at, inner, err := c.step(head)
	if err != nil {
		return "", invalid("%s.%s: %v", head, rest, err)
	}
	sub := *f
	sub.Attr = rest
	l := fmt.Sprintf("l%d", inner.depth)
	out := "EXISTS (SELECT 1 FROM relations " + l + " JOIN records " + inner.alias + " ON " + inner.alias + ".id=" + l +
		".to_record WHERE " + l + ".from_record=" + c.alias + ".id AND " + l + ".attr_id=" + c.arg(at.ID) + " AND "
	cond, err := inner.cond(&sub) // "rest" may itself be a path: inner recurses
	if err != nil {
		return "", err
	}
	c.args = append(c.args, inner.args...)
	// A record the caller cannot see must not match through a path either.
	pv, pargs := vis(c.a, inner.alias, "read")
	c.args = append(c.args, pargs...)
	return out + cond + " AND " + pv + ")", nil
}

// step resolves one hop of a relation path: the record attribute named head
// and a compiler over its target object, one level deeper.
func (c *compiler) step(head string) (*Attribute, *compiler, error) {
	at := c.obj.Attr(head)
	if at == nil || at.Type != TypeRecord {
		return nil, nil, fmt.Errorf("%q is not a relation of %s", head, c.obj.Slug)
	}
	if c.depth+1 > maxPathDepth {
		return nil, nil, fmt.Errorf("relation paths go at most %d steps deep", maxPathDepth)
	}
	target, err := loadObject(c.q(), c.a.Workspace, at.Config.Target)
	if err != nil {
		return nil, nil, err
	}
	wfs, err := workflowsOf(c.q(), target)
	if err != nil {
		return nil, nil, err
	}
	return at, &compiler{s: c.s, a: c.a, obj: target, alias: fmt.Sprintf("x%d", c.depth+1), depth: c.depth + 1, wfs: wfs, db: c.db}, nil
}

// pathValue is a sort expression for a relation path whose every step is
// single-valued: the linked record's value, found by nested subqueries.
func (c *compiler) pathValue(path string) (string, *Attribute, error) {
	head, rest, ok := strings.Cut(path, ".")
	if !ok {
		fd, err := c.field(path)
		if err != nil {
			return "", nil, err
		}
		if fd.at.Multi {
			return "", nil, invalid("cannot sort by multi-value %s", path)
		}
		return fd.expr, fd.at, nil
	}
	at, inner, err := c.step(head)
	if err != nil {
		return "", nil, invalid("sort %s: %v", path, err)
	}
	if at.Multi {
		return "", nil, invalid("sort %s: %s holds several records; sort needs one", path, head)
	}
	expr, leaf, err := inner.pathValue(rest)
	if err != nil {
		return "", nil, err
	}
	// Textual order: the inner expression's args come before this step's.
	c.args = append(c.args, inner.args...)
	l := fmt.Sprintf("l%d", inner.depth)
	return "(SELECT " + expr + " FROM relations " + l + " JOIN records " + inner.alias + " ON " + inner.alias + ".id=" + l +
		".to_record WHERE " + l + ".from_record=" + c.alias + ".id AND " + l + ".attr_id=" + c.arg(at.ID) + " AND " + c.vis(inner.alias) + " LIMIT 1)", leaf, nil
}

// value normalizes a comparison operand the way stored values were.
func value(fd *field, v any) (any, error) {
	if fd.system || v == nil {
		return v, nil
	}
	single := *fd.at
	single.Multi = false
	if single.Type == TypeMultiSelect {
		single.Type = TypeSelect
	}
	switch single.Type {
	case TypeSelect, TypeStatus:
		if s, ok := v.(string); ok && !single.hasOption(s) {
			return nil, invalid("%q is not an option of %s", s, fd.at.Slug)
		}
		return v, nil
	case TypeCheckbox:
		b, err := scalar(&single, v)
		if err != nil {
			return nil, invalid("%s: %v", fd.at.Slug, err)
		}
		if b.(bool) {
			return 1, nil
		}
		return 0, nil
	}
	n, err := scalar(&single, v)
	if err != nil {
		return nil, invalid("%s: %v", fd.at.Slug, err)
	}
	return n, nil
}

func values(fd *field, v any) ([]any, error) {
	list, ok := v.([]any)
	if !ok {
		list = []any{v}
	}
	if len(list) == 0 {
		return nil, invalid("%s: in/nin need at least one value", fd.at.Slug)
	}
	out := make([]any, len(list))
	for i, x := range list {
		n, err := value(fd, x)
		if err != nil {
			return nil, err
		}
		out[i] = n
	}
	return out, nil
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func (c *compiler) placeholders(vs []any) string {
	ph := make([]string, len(vs))
	for i, v := range vs {
		ph[i] = c.arg(v)
	}
	return strings.Join(ph, ",")
}

func (c *compiler) compare(fd *field, f *Filter) (string, error) {
	e := fd.expr
	multi := fd.at.Multi
	each := func(pred string) string {
		return "EXISTS (SELECT 1 FROM json_each(" + fd.path + ") WHERE " + pred + ")"
	}
	text := func() (string, error) {
		s, ok := f.Value.(string)
		if !ok || s == "" {
			return "", invalid("%s %s: want non-empty text", f.Attr, f.Op)
		}
		return s, nil
	}
	switch f.Op {
	case "is_empty":
		if multi {
			return "COALESCE(json_array_length(" + fd.path + "),0)=0", nil
		}
		return "(" + e + " IS NULL OR " + e + "='')", nil
	case "not_empty":
		if multi {
			return "COALESCE(json_array_length(" + fd.path + "),0)>0", nil
		}
		return "(" + e + " IS NOT NULL AND " + e + "<>'')", nil
	case "contains", "starts_with":
		s, err := text()
		if err != nil {
			return "", err
		}
		pat := likeEscape(strings.ToLower(s)) + "%"
		if f.Op == "contains" {
			pat = "%" + pat
		}
		if multi {
			return each("lower(value) LIKE " + c.arg(pat) + ` ESCAPE '\'`), nil
		}
		return "lower(" + e + ") LIKE " + c.arg(pat) + ` ESCAPE '\'`, nil
	case "eq", "neq":
		v, err := value(fd, f.Value)
		if err != nil {
			return "", err
		}
		if v == nil {
			return "", invalid("%s %s: use is_empty / not_empty to test for no value", f.Attr, f.Op)
		}
		var s string
		if multi {
			s = each("value = " + c.arg(v))
		} else {
			s = e + " = " + c.arg(v)
		}
		if f.Op == "neq" {
			return "NOT COALESCE(" + s + ",0)", nil
		}
		return s, nil
	case "in", "nin":
		vs, err := values(fd, f.Value)
		if err != nil {
			return "", err
		}
		var s string
		if multi {
			s = each("value IN (" + c.placeholders(vs) + ")")
		} else {
			s = e + " IN (" + c.placeholders(vs) + ")"
		}
		if f.Op == "nin" {
			return "NOT COALESCE(" + s + ",0)", nil
		}
		return s, nil
	case "gt", "gte", "lt", "lte":
		if multi {
			return "", invalid("%s: %s does not apply to a multi-value attribute", f.Attr, f.Op)
		}
		v, err := value(fd, f.Value)
		if err != nil {
			return "", err
		}
		op := map[string]string{"gt": ">", "gte": ">=", "lt": "<", "lte": "<="}[f.Op]
		return e + " " + op + " " + c.arg(v), nil
	case "category":
		cat, _ := f.Value.(string)
		var states []any
		for _, w := range c.wfs {
			if w.Attribute != fd.at.Slug || fd.entry || fd.system {
				continue
			}
			for _, st := range w.States {
				if st.Category == cat {
					states = append(states, st.Key)
				}
			}
			if len(states) == 0 {
				return "0", nil // a real category no state is in
			}
			return e + " IN (" + c.placeholders(states) + ")", nil
		}
		return "", invalid("%s: category needs a status attribute owned by a workflow", f.Attr)
	}
	return "", invalid("unknown op %q", f.Op)
}

func sortDir(d string) (string, error) {
	switch strings.ToLower(d) {
	case "", "asc":
		return "ASC", nil
	case "desc":
		return "DESC", nil
	}
	return "", invalid("sort dir must be asc or desc")
}

func (c *compiler) order(keys []SortKey, fallback string) (string, error) {
	var out []string
	for _, k := range keys {
		if head, _, ok := strings.Cut(k.Attr, "."); ok && head != "entry" {
			expr, _, err := c.pathValue(k.Attr)
			if err != nil {
				return "", err
			}
			dir, err := sortDir(k.Dir)
			if err != nil {
				return "", err
			}
			out = append(out, expr+" "+dir+" NULLS LAST")
			continue
		}
		fd, err := c.field(k.Attr)
		if err != nil {
			return "", err
		}
		if fd.at.Multi {
			return "", invalid("cannot sort by multi-value %s", k.Attr)
		}
		dir := "ASC"
		switch strings.ToLower(k.Dir) {
		case "", "asc":
		case "desc":
			dir = "DESC"
		default:
			return "", invalid("sort dir must be asc or desc")
		}
		expr := fd.expr
		if (fd.at.Type == TypeSelect || fd.at.Type == TypeStatus) && len(fd.at.Config.Options) > 0 {
			// Options order, not alphabetical: boards read left to right.
			opts := make([]string, len(fd.at.Config.Options))
			for i, o := range fd.at.Config.Options {
				opts[i] = o.Value
			}
			b, _ := json.Marshal(opts)
			expr = "(SELECT key FROM json_each(" + c.arg(string(b)) + ") WHERE value=" + fd.expr + ")"
		}
		out = append(out, expr+" "+dir+" NULLS LAST")
	}
	out = append(out, fallback)
	return strings.Join(out, ", "), nil
}

// prepared is a compiled query: FROM/WHERE with args, ORDER BY with args.
type prepared struct {
	list      bool
	from      string
	where     string
	whereArgs []any
	order     string
	orderArgs []any
}

func (s *Store) prepare(a Actor, q Query) (*prepared, *compiler, error) {
	if err := a.check(); err != nil {
		return nil, nil, err
	}
	c := &compiler{s: s, a: a, alias: "r"}
	p := &prepared{}
	var fallback string
	switch {
	case q.List != "" && q.Object != "":
		return nil, nil, invalid("query an object or a list, not both")
	case q.List != "":
		l, lid, err := loadList(s.conn, a.Workspace, q.List)
		if err != nil {
			return nil, nil, err
		}
		if c.obj, err = loadObject(s.conn, a.Workspace, l.Object); err != nil {
			return nil, nil, err
		}
		c.list, p.list = l, true
		p.from = `list_entries e JOIN records r ON r.id=e.record_id`
		p.where, p.whereArgs = `e.list_id=?`, []any{lid}
		fallback = "e.created_at ASC, e.rowid"
	case q.Object != "":
		var err error
		if c.obj, err = loadObject(s.conn, a.Workspace, q.Object); err != nil {
			return nil, nil, err
		}
		p.from = `records r`
		p.where, p.whereArgs = `r.workspace=? AND r.object_id=?`, []any{a.Workspace, c.obj.ID}
		fallback = "r.created_at DESC, r.rowid DESC"
	default:
		return nil, nil, invalid("a query needs an object or a list")
	}
	var err error
	if c.wfs, err = workflowsOf(s.conn, c.obj); err != nil {
		return nil, nil, err
	}
	pv, pargs := vis(a, "r", "read")
	p.where += " AND " + pv
	p.whereArgs = append(p.whereArgs, pargs...)
	if q.Filter != nil {
		cond, err := c.cond(q.Filter)
		if err != nil {
			return nil, nil, err
		}
		p.where += " AND " + cond
		p.whereArgs = append(p.whereArgs, c.args...)
	}
	c.args = nil
	if p.order, err = c.order(q.Sort, fallback); err != nil {
		return nil, nil, err
	}
	p.orderArgs, c.args = c.args, nil
	return p, c, nil
}

// Query runs a query.
func (s *Store) Query(a Actor, q Query) (*Result, error) {
	p, _, err := s.prepare(a, q)
	if err != nil {
		return nil, err
	}
	if q.Limit <= 0 || q.Limit > 1000 {
		q.Limit = 50
	}
	res := &Result{}
	if err := s.conn.QueryRow(`SELECT COUNT(*) FROM `+p.from+` WHERE `+p.where, p.whereArgs...).Scan(&res.Total); err != nil {
		return nil, err
	}
	args := append(append(slices.Clone(p.whereArgs), p.orderArgs...), q.Limit, q.Offset)
	tail := `WHERE ` + p.where + ` ORDER BY ` + p.order + ` LIMIT ? OFFSET ?`
	if p.list {
		res.Entries, err = s.scanEntries(tail, args...)
	} else {
		res.Records, err = s.scanRecords(tail, args...)
	}
	return res, err
}

// Metric is one aggregate: count, or sum/avg/min/max of a number attribute.
type Metric struct {
	Op   string `json:"op"`
	Attr string `json:"attr,omitempty"`
}

// Group is one bucket of an aggregate.
type Group struct {
	Key    any                `json:"key"`
	Count  int                `json:"count"`
	Values map[string]float64 `json:"values,omitempty"` // "sum:revenue" → 1234
}

// Aggregate groups a query's matches by an attribute ("" for one total).
func (s *Store) Aggregate(a Actor, q Query, groupBy string, metrics []Metric) ([]Group, error) {
	p, c, err := s.prepare(a, q)
	if err != nil {
		return nil, err
	}
	key := "NULL"
	var keyField *field
	if groupBy != "" {
		if keyField, err = c.field(groupBy); err != nil {
			return nil, err
		}
		if keyField.at.Multi {
			return nil, invalid("cannot group by multi-value %s", groupBy)
		}
		key = keyField.expr
	}
	cols := []string{key + " AS k", "COUNT(*)"}
	for _, m := range metrics {
		switch m.Op {
		case "count":
			continue
		case "sum", "avg", "min", "max":
		default:
			return nil, invalid("metric op %q: count, sum, avg, min or max", m.Op)
		}
		fd, err := c.field(m.Attr)
		if err != nil {
			return nil, err
		}
		if fd.at.Type != TypeNumber && fd.at.Type != TypeCurrency && fd.at.Type != TypeRating {
			return nil, invalid("%s of %s: not a number", m.Op, m.Attr)
		}
		cols = append(cols, fmt.Sprintf("COALESCE(%s(%s),0)", strings.ToUpper(m.Op), fd.expr))
	}
	rows, err := s.conn.Query(`SELECT `+strings.Join(cols, ", ")+` FROM `+p.from+` WHERE `+p.where+
		` GROUP BY k ORDER BY COUNT(*) DESC`, p.whereArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Group
	for rows.Next() {
		g := Group{Values: map[string]float64{}}
		dest := []any{&g.Key, &g.Count}
		vals := []*float64{}
		for _, m := range metrics {
			if m.Op != "count" {
				v := new(float64)
				vals = append(vals, v)
				dest = append(dest, v)
			}
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		i := 0
		for _, m := range metrics {
			if m.Op != "count" {
				g.Values[m.Op+":"+m.Attr] = *vals[i]
				i++
			}
		}
		if len(g.Values) == 0 {
			g.Values = nil
		}
		out = append(out, g)
	}
	return out, rows.Err()
}
