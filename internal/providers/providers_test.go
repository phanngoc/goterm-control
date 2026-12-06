package providers

import "testing"

func TestCatalogIsConsistent(t *testing.T) {
	seen := map[string]bool{}
	for _, p := range All {
		if p.ID == "" || p.Env == "" || p.Base == "" || p.Host() == "" || p.Auth.Header == "" || p.Pool == "" {
			t.Errorf("incomplete provider %+v", p)
		}
		if seen[p.Env] || seen[p.Host()] {
			t.Errorf("%s: env or host shared with another provider", p.ID)
		}
		seen[p.Env], seen[p.Host()] = true, true
	}
	if p, ok := ByHost("api.deepseek.com"); !ok || p.Env != "DEEPSEEK_API_KEY" {
		t.Fatalf("by host: %+v %v", p, ok)
	}
	if p, ok := ByPool("claude"); !ok || p.ID != "anthropic" {
		t.Fatalf("by pool: %+v", p)
	}
	for _, v := range Vendors() {
		if v.CLI {
			t.Fatalf("%s is a CLI backend, not a vendor", v.ID)
		}
	}
}

func TestLooksLikeKey(t *testing.T) {
	for v, want := range map[string]bool{
		"sk-ant-api03-abcdefghijklmnop": true,
		"sk_live_51Habcdefghijklmn":     true,
		"AKIAABCDEFGHIJKLMNOP":          true,
		"https://api.shop.vn":           false,
		"G-8XK2ABCD":                    false,
		"1":                             false,
		"sk-":                           false,
	} {
		if got := LooksLikeKey(v); got != want {
			t.Errorf("%q: %v, want %v", v, got, want)
		}
	}
}
