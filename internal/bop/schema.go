package bop

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Attribute types. The set is closed: a type is code (normalization and
// validation in values.go), everything else is metadata.
const (
	TypeText        = "text"
	TypeLongText    = "long_text"
	TypeNumber      = "number"
	TypeCurrency    = "currency"
	TypeCheckbox    = "checkbox"
	TypeDate        = "date"
	TypeDateTime    = "datetime"
	TypeEmail       = "email"
	TypeURL         = "url"
	TypePhone       = "phone"
	TypeSelect      = "select"
	TypeMultiSelect = "multi_select"
	TypeStatus      = "status"
	TypeUser        = "user"
	TypeRecord      = "record"
	TypeRating      = "rating"
)

var knownTypes = map[string]bool{
	TypeText: true, TypeLongText: true, TypeNumber: true, TypeCurrency: true,
	TypeCheckbox: true, TypeDate: true, TypeDateTime: true, TypeEmail: true,
	TypeURL: true, TypePhone: true, TypeSelect: true, TypeMultiSelect: true,
	TypeStatus: true, TypeUser: true, TypeRecord: true, TypeRating: true,
}

// multiCapable are the types that may hold a list when Multi is set.
var multiCapable = map[string]bool{
	TypeText: true, TypeEmail: true, TypeURL: true, TypePhone: true,
	TypeUser: true, TypeRecord: true,
}

// Option is one choice of a select, multi_select or status attribute.
type Option struct {
	Value string `json:"value"`
	Label string `json:"label,omitempty"`
	Color string `json:"color,omitempty"`
}

// AttrConfig is the type-specific part of an attribute.
type AttrConfig struct {
	Options []Option `json:"options,omitempty"` // select, multi_select, status
	// Target is the object slug a record attribute points at; Inverse is the
	// attribute on the target that mirrors it (Relationship Engine).
	Target   string `json:"target,omitempty"`
	Inverse  string `json:"inverse,omitempty"`
	Max      int    `json:"max,omitempty"`      // rating (default 5)
	Currency string `json:"currency,omitempty"` // currency code, e.g. USD
	Default  any    `json:"default,omitempty"`
	// Workflow is set when a State Machine owns this status attribute; it
	// can then only change through a transition.
	Workflow string `json:"workflow,omitempty"`
}

// Attribute is one field of an object.
type Attribute struct {
	ID       string     `json:"id"`
	Slug     string     `json:"slug"`
	Name     string     `json:"name"`
	Type     string     `json:"type"`
	Required bool       `json:"required,omitempty"`
	Unique   bool       `json:"unique,omitempty"`
	Multi    bool       `json:"multi,omitempty"`
	Config   AttrConfig `json:"config"`
	Position int        `json:"position"`
}

func (at *Attribute) hasOption(v string) bool {
	for _, o := range at.Config.Options {
		if o.Value == v {
			return true
		}
	}
	return false
}

// Object is a type of record: Customer, Ticket, Employee…
type Object struct {
	ID          string      `json:"id"`
	Slug        string      `json:"slug"`
	Singular    string      `json:"singular"`
	Plural      string      `json:"plural"`
	Description string      `json:"description,omitempty"`
	TitleAttr   string      `json:"title_attr,omitempty"`
	Access      Access      `json:"access"`
	Attributes  []Attribute `json:"attributes"`
}

// Attr finds an attribute by slug.
func (o *Object) Attr(slug string) *Attribute {
	for i := range o.Attributes {
		if o.Attributes[i].Slug == slug {
			return &o.Attributes[i]
		}
	}
	return nil
}

// ObjectSpec defines (or redefines) an object. Attributes listed here are
// upserted by slug; attributes not listed are left alone.
type ObjectSpec struct {
	Slug        string `json:"slug"`
	Singular    string `json:"singular"`
	Plural      string `json:"plural"`
	Description string `json:"description,omitempty"`
	TitleAttr   string `json:"title_attr,omitempty"`
	// Access, when given, replaces the object's permission policy.
	Access     *Access     `json:"access,omitempty"`
	Attributes []Attribute `json:"attributes,omitempty"`
}

// DefineObject creates the object or updates it in place (by slug).
func (s *Store) DefineObject(a Actor, spec ObjectSpec) (*Object, error) {
	if err := a.requireSchema(); err != nil {
		return nil, err
	}
	if err := checkSlug("object", spec.Slug); err != nil {
		return nil, err
	}
	if strings.TrimSpace(spec.Singular) == "" {
		spec.Singular = spec.Slug
	}
	if strings.TrimSpace(spec.Plural) == "" {
		spec.Plural = spec.Singular + "s"
	}
	err := s.tx(func(t *sql.Tx) error {
		var id string
		err := t.QueryRow(`SELECT id FROM objects WHERE workspace=? AND slug=?`, a.Workspace, spec.Slug).Scan(&id)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			id = newID("obj")
			if _, err := t.Exec(`INSERT INTO objects(id, workspace, slug, singular, plural, description, title_attr, created_at)
				VALUES(?,?,?,?,?,?,?,?)`, id, a.Workspace, spec.Slug, spec.Singular, spec.Plural,
				spec.Description, spec.TitleAttr, s.stamp()); err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			if _, err := t.Exec(`UPDATE objects SET singular=?, plural=?, description=?,
				title_attr=CASE WHEN ?='' THEN title_attr ELSE ? END WHERE id=?`,
				spec.Singular, spec.Plural, spec.Description, spec.TitleAttr, spec.TitleAttr, id); err != nil {
				return err
			}
		}
		for i := range spec.Attributes {
			at := spec.Attributes[i]
			if at.Position == 0 {
				at.Position = i + 1
			}
			if err := s.putAttribute(t, a, id, at); err != nil {
				return err
			}
		}
		if spec.Access != nil {
			obj, err := loadObject(t, a.Workspace, spec.Slug)
			if err != nil {
				return err
			}
			if err := spec.Access.check(obj); err != nil {
				return err
			}
			b, _ := json.Marshal(spec.Access)
			if _, err := t.Exec(`UPDATE objects SET access=? WHERE id=?`, string(b), id); err != nil {
				return err
			}
		}
		if spec.TitleAttr != "" {
			var n int
			t.QueryRow(`SELECT COUNT(*) FROM attributes WHERE object_id=? AND slug=?`, id, spec.TitleAttr).Scan(&n)
			if n == 0 {
				return invalid("title_attr %q is not an attribute of %s", spec.TitleAttr, spec.Slug)
			}
		}
		return s.emit(t, a, "", spec.Slug, "schema.object", map[string]any{"slug": spec.Slug})
	})
	if err != nil {
		return nil, err
	}
	return s.Object(a, spec.Slug)
}

// DefineAttribute upserts one attribute of an existing object.
func (s *Store) DefineAttribute(a Actor, object string, at Attribute) (*Attribute, error) {
	if err := a.requireSchema(); err != nil {
		return nil, err
	}
	err := s.tx(func(t *sql.Tx) error {
		oid, err := objectID(t, a.Workspace, object)
		if err != nil {
			return err
		}
		if at.Position == 0 {
			t.QueryRow(`SELECT COALESCE(MAX(position),0)+1 FROM attributes WHERE object_id=?`, oid).Scan(&at.Position)
		}
		if err := s.putAttribute(t, a, oid, at); err != nil {
			return err
		}
		return s.emit(t, a, "", object, "schema.attribute", map[string]any{"slug": at.Slug, "type": at.Type})
	})
	if err != nil {
		return nil, err
	}
	o, err := s.Object(a, object)
	if err != nil {
		return nil, err
	}
	return o.Attr(at.Slug), nil
}

func objectID(q interface {
	QueryRow(string, ...any) *sql.Row
}, workspace, slug string) (string, error) {
	var id string
	err := q.QueryRow(`SELECT id FROM objects WHERE workspace=? AND slug=?`, workspace, slug).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w: object %q", ErrNotFound, slug)
	}
	return id, err
}

func (s *Store) putAttribute(t *sql.Tx, a Actor, objectID string, at Attribute) error {
	if err := checkSlug("attribute", at.Slug); err != nil {
		return err
	}
	if !knownTypes[at.Type] {
		return invalid("attribute %s: unknown type %q", at.Slug, at.Type)
	}
	if at.Name == "" {
		at.Name = at.Slug
	}
	if at.Multi && !multiCapable[at.Type] {
		return invalid("attribute %s: type %s cannot be multi", at.Slug, at.Type)
	}
	if at.Type == TypeMultiSelect {
		at.Multi = true
	}
	if at.Unique && at.Multi {
		return invalid("attribute %s: a multi-value attribute cannot be unique", at.Slug)
	}
	switch at.Type {
	case TypeSelect, TypeMultiSelect, TypeStatus:
		if len(at.Config.Options) == 0 {
			return invalid("attribute %s: %s needs options", at.Slug, at.Type)
		}
		seen := map[string]bool{}
		for _, o := range at.Config.Options {
			if o.Value == "" || seen[o.Value] {
				return invalid("attribute %s: option values must be non-empty and distinct", at.Slug)
			}
			seen[o.Value] = true
		}
	case TypeRecord:
		if at.Config.Target == "" {
			return invalid("attribute %s: a record attribute needs a target object", at.Slug)
		}
		if at.Unique {
			return invalid("attribute %s: a record attribute cannot be unique", at.Slug)
		}
	case TypeRating:
		if at.Config.Max == 0 {
			at.Config.Max = 5
		}
		if at.Config.Max < 1 || at.Config.Max > 10 {
			return invalid("attribute %s: rating max must be 1..10", at.Slug)
		}
	}
	if at.Config.Default != nil {
		v, err := normalize(&at, at.Config.Default)
		if err != nil {
			return invalid("attribute %s: default: %v", at.Slug, err)
		}
		at.Config.Default = v
	}

	var old struct {
		id, typ, config string
		multi           bool
	}
	err := t.QueryRow(`SELECT id, type, config, multi FROM attributes WHERE object_id=? AND slug=?`, objectID, at.Slug).
		Scan(&old.id, &old.typ, &old.config, &old.multi)
	exists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if exists && (old.typ != at.Type || old.multi != at.Multi) {
		var n int
		t.QueryRow(`SELECT COUNT(*) FROM records WHERE object_id=? AND json_type(data, '$.'||?) IS NOT NULL`,
			objectID, at.Slug).Scan(&n)
		if n > 0 {
			return fmt.Errorf("%w: attribute %s holds values in %d records; changing its type or multi is not supported", ErrConflict, at.Slug, n)
		}
	}
	if exists {
		// A workflow's claim on a status attribute is not the definer's to drop.
		var oc AttrConfig
		_ = json.Unmarshal([]byte(old.config), &oc)
		if at.Config.Workflow == "" {
			at.Config.Workflow = oc.Workflow
		}
	}
	cfg, _ := json.Marshal(at.Config)
	if exists {
		_, err = t.Exec(`UPDATE attributes SET name=?, type=?, required=?, is_unique=?, multi=?, config=?, position=? WHERE id=?`,
			at.Name, at.Type, at.Required, at.Unique, at.Multi, string(cfg), at.Position, old.id)
	} else {
		_, err = t.Exec(`INSERT INTO attributes(id, object_id, slug, name, type, required, is_unique, multi, config, position)
			VALUES(?,?,?,?,?,?,?,?,?,?)`, newID("att"), objectID, at.Slug, at.Name, at.Type,
			at.Required, at.Unique, at.Multi, string(cfg), at.Position)
	}
	if err != nil || at.Type != TypeRecord {
		return err
	}
	return s.linkInverse(t, a, objectID, &at)
}

// DeleteAttribute removes an attribute and its values from every record.
func (s *Store) DeleteAttribute(a Actor, object, slug string) error {
	if err := a.requireSchema(); err != nil {
		return err
	}
	return s.tx(func(t *sql.Tx) error {
		oid, err := objectID(t, a.Workspace, object)
		if err != nil {
			return err
		}
		var attrID, cfgRaw string
		err = t.QueryRow(`SELECT id, config FROM attributes WHERE object_id=? AND slug=?`, oid, slug).Scan(&attrID, &cfgRaw)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: attribute %s.%s", ErrNotFound, object, slug)
		}
		if err != nil {
			return err
		}
		var cfg AttrConfig
		_ = json.Unmarshal([]byte(cfgRaw), &cfg)
		if cfg.Workflow != "" {
			return fmt.Errorf("%w: %s.%s is owned by workflow %q; delete the workflow first", ErrConflict, object, slug, cfg.Workflow)
		}
		if _, err := t.Exec(`DELETE FROM attributes WHERE id=?`, attrID); err != nil {
			return err
		}
		if _, err := t.Exec(`UPDATE records SET data=json_remove(data, '$.'||?) WHERE object_id=?`, slug, oid); err != nil {
			return err
		}
		if err := s.afterAttributeDelete(t, a, attrID, cfg); err != nil {
			return err
		}
		return s.emit(t, a, "", object, "schema.attribute_deleted", map[string]any{"slug": slug})
	})
}

// Object loads one object with its attributes.
func (s *Store) Object(a Actor, slug string) (*Object, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	return loadObject(s.conn, a.Workspace, slug)
}

type querier interface {
	QueryRow(string, ...any) *sql.Row
	Query(string, ...any) (*sql.Rows, error)
}

func loadObject(q querier, workspace, slug string) (*Object, error) {
	o := &Object{}
	var access string
	err := q.QueryRow(`SELECT id, slug, singular, plural, description, title_attr, access FROM objects WHERE workspace=? AND slug=?`,
		workspace, slug).Scan(&o.ID, &o.Slug, &o.Singular, &o.Plural, &o.Description, &o.TitleAttr, &access)
	o.Access = decodeAccess(access)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: object %q", ErrNotFound, slug)
	}
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(`SELECT id, slug, name, type, required, is_unique, multi, config, position
		FROM attributes WHERE object_id=? ORDER BY position, slug`, o.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var at Attribute
		var cfg string
		if err := rows.Scan(&at.ID, &at.Slug, &at.Name, &at.Type, &at.Required, &at.Unique, &at.Multi, &cfg, &at.Position); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(cfg), &at.Config)
		o.Attributes = append(o.Attributes, at)
	}
	return o, rows.Err()
}

// Objects lists every object of the workspace, with attributes.
func (s *Store) Objects(a Actor) ([]Object, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	rows, err := s.conn.Query(`SELECT slug FROM objects WHERE workspace=? ORDER BY slug`, a.Workspace)
	if err != nil {
		return nil, err
	}
	var slugs []string
	for rows.Next() {
		var sl string
		rows.Scan(&sl)
		slugs = append(slugs, sl)
	}
	rows.Close()
	out := make([]Object, 0, len(slugs))
	for _, sl := range slugs {
		o, err := loadObject(s.conn, a.Workspace, sl)
		if err != nil {
			return nil, err
		}
		out = append(out, *o)
	}
	return out, nil
}
