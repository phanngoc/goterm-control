package plugins

import (
	"strings"
	"testing"
)

// AddProjectPlugins adds what is missing after what is there, and leaves the
// rest of the file as written.
func TestAddProjectPluginsKeepsTheFile(t *testing.T) {
	old := "{\n  \"preview\": {\"command\": \"npm run dev\"},\n  \"plugins\": [{\"name\": \"vid\", \"source\": \"https://g/r.git?x=1&y=2\"}, \"publish\"],\n  \"deploy\": {\"url\": \"https://x/?a=1&b=2\"}\n}\n"
	out, changed, err := AddProjectPlugins([]byte(old), []string{"preview", "publish", "connectors"})
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	s := string(out)
	if strings.Contains(s, "\\u"+"0026") {
		t.Errorf("& escaped:\n%s", s)
	}
	if !(strings.Index(s, `"preview"`) < strings.Index(s, `"plugins"`) && strings.Index(s, `"plugins"`) < strings.Index(s, `"deploy"`)) {
		t.Errorf("keys moved:\n%s", s)
	}
	list, err := ProjectPluginsFromBytes(out)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range list {
		names = append(names, p.Name)
	}
	if strings.Join(names, ",") != "vid,publish,preview,connectors" {
		t.Errorf("plugins = %v", names)
	}

	if _, changed, err := AddProjectPlugins(out, []string{"preview"}); changed || err != nil {
		t.Errorf("adding what is there: changed=%v err=%v", changed, err)
	}
	if out, _, err := AddProjectPlugins(nil, []string{"preview"}); err != nil || string(out) != "{\n  \"plugins\": [\n    \"preview\"\n  ]\n}\n" {
		t.Errorf("no file: %q %v", out, err)
	}
	for _, bad := range []string{"[1,2]", "{", `{"plugins": "preview"}`} {
		if _, _, err := AddProjectPlugins([]byte(bad), []string{"preview"}); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
	if _, _, err := AddProjectPlugins(nil, []string{"../x"}); err == nil {
		t.Error("a bad plugin name was accepted")
	}
}
