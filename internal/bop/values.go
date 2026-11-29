package bop

import (
	"encoding/json"
	"fmt"
	"math"
	"net/mail"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// normalize turns an incoming value into the canonical form stored for at,
// or explains why it is not one. nil is "no value" and is handled by the
// caller (required checks), never here.
func normalize(at *Attribute, v any) (any, error) {
	if at.Multi {
		list, ok := v.([]any)
		if !ok {
			if ss, isStrs := v.([]string); isStrs {
				for _, s := range ss {
					list = append(list, s)
				}
			} else {
				list = []any{v} // one value given to a multi attribute
			}
		}
		out := make([]any, 0, len(list))
		seen := map[string]bool{}
		for _, item := range list {
			n, err := scalar(at, item)
			if err != nil {
				return nil, err
			}
			k := fmt.Sprint(n)
			if !seen[k] {
				seen[k] = true
				out = append(out, n)
			}
		}
		return out, nil
	}
	return scalar(at, v)
}

var phoneRe = regexp.MustCompile(`^\+?[0-9]{4,20}$`)

func scalar(at *Attribute, v any) (any, error) {
	switch at.Type {
	case TypeText, TypeLongText:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("want text, got %T", v)
		}
		if at.Type == TypeText {
			s = strings.TrimSpace(s)
			if len(s) > 1000 {
				return nil, fmt.Errorf("text longer than 1000 characters; use long_text")
			}
		}
		return s, nil

	case TypeNumber, TypeCurrency:
		f, err := toFloat(v)
		if err != nil {
			return nil, err
		}
		if at.Type == TypeCurrency {
			f = math.Round(f*100) / 100
		}
		return f, nil

	case TypeRating:
		f, err := toFloat(v)
		if err != nil {
			return nil, err
		}
		max := at.Config.Max
		if max == 0 {
			max = 5
		}
		if f != math.Trunc(f) || f < 1 || int(f) > max {
			return nil, fmt.Errorf("rating must be a whole number 1..%d", max)
		}
		return f, nil

	case TypeCheckbox:
		switch b := v.(type) {
		case bool:
			return b, nil
		case string:
			p, err := strconv.ParseBool(b)
			if err != nil {
				return nil, fmt.Errorf("want true/false, got %q", b)
			}
			return p, nil
		}
		return nil, fmt.Errorf("want true/false, got %T", v)

	case TypeDate:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("want a date YYYY-MM-DD, got %T", v)
		}
		s = strings.TrimSpace(s)
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.Format("2006-01-02"), nil
		}
		if _, err := time.Parse("2006-01-02", s); err != nil {
			return nil, fmt.Errorf("want a date YYYY-MM-DD, got %q", s)
		}
		return s, nil

	case TypeDateTime:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("want an RFC 3339 time, got %T", v)
		}
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(s))
		if err != nil {
			return nil, fmt.Errorf("want an RFC 3339 time, got %q", s)
		}
		return t.UTC().Format(time.RFC3339), nil

	case TypeEmail:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("want an email, got %T", v)
		}
		s = strings.ToLower(strings.TrimSpace(s))
		addr, err := mail.ParseAddress(s)
		if err != nil || addr.Address != s || !strings.Contains(s[strings.Index(s, "@"):], ".") {
			return nil, fmt.Errorf("%q is not an email address", s)
		}
		return s, nil

	case TypeURL:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("want a URL, got %T", v)
		}
		s = strings.TrimSpace(s)
		if !strings.Contains(s, "://") {
			s = "https://" + s
		}
		u, err := url.Parse(s)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("%q is not an http(s) URL", s)
		}
		return u.String(), nil

	case TypePhone:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("want a phone number, got %T", v)
		}
		s = strings.NewReplacer(" ", "", "-", "", "(", "", ")", "", ".", "").Replace(strings.TrimSpace(s))
		if !phoneRe.MatchString(s) {
			return nil, fmt.Errorf("%q is not a phone number", s)
		}
		return s, nil

	case TypeSelect, TypeStatus, TypeMultiSelect:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("want one of the options, got %T", v)
		}
		if !at.hasOption(s) {
			return nil, fmt.Errorf("%q is not an option of %s", s, at.Slug)
		}
		return s, nil

	case TypeUser, TypeRecord:
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return nil, fmt.Errorf("want an id, got %v", v)
		}
		return strings.TrimSpace(s), nil
	}
	return nil, fmt.Errorf("unknown type %s", at.Type)
}

func toFloat(v any) (float64, error) {
	switch n := v.(type) {
	case float64:
		return n, nil
	case float32:
		return float64(n), nil
	case int:
		return float64(n), nil
	case int64:
		return float64(n), nil
	case json.Number:
		return n.Float64()
	case string:
		f, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(n), ",", ""), 64)
		if err != nil {
			return 0, fmt.Errorf("want a number, got %q", n)
		}
		return f, nil
	}
	return 0, fmt.Errorf("want a number, got %T", v)
}

// empty reports whether a stored value counts as "no value".
func empty(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return x == ""
	case []any:
		return len(x) == 0
	}
	return false
}
