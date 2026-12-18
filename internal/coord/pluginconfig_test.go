package coord

import "testing"

func TestProjectPluginConfigRoundTrip(t *testing.T) {
	db := testDB(t)
	if err := db.SetProjectPluginConfig(PluginSetting{ChannelID: "ch_a", Plugin: "game-studio"}); err == nil {
		t.Fatal("a setting without a key was accepted")
	}
	set := func(s PluginSetting) {
		t.Helper()
		if err := db.SetProjectPluginConfig(s); err != nil {
			t.Fatal(err)
		}
	}
	set(PluginSetting{ChannelID: "ch_a", Plugin: "game-studio", Key: "base_url", Value: "https://a", SetBy: "u_owner"})
	set(PluginSetting{ChannelID: "ch_a", Plugin: "game-studio", Key: "token", Value: "v1:sealed", Secret: true, SetBy: "u_owner"})
	set(PluginSetting{ChannelID: "ch_b", Plugin: "game-studio", Key: "base_url", Value: "https://b"})
	// A second value replaces the first.
	set(PluginSetting{ChannelID: "ch_a", Plugin: "game-studio", Key: "base_url", Value: "https://a2", SetBy: "u_admin"})

	list, err := db.ProjectPluginConfig("ch_a")
	if err != nil || len(list) != 2 {
		t.Fatalf("ch_a config = %+v, %v", list, err)
	}
	if s := list[0]; s.Key != "base_url" || s.Value != "https://a2" || s.Secret || s.SetBy != "u_admin" || s.SetAt.IsZero() {
		t.Fatalf("base_url = %+v", s)
	}
	if s := list[1]; s.Key != "token" || !s.Secret || s.Value != "v1:sealed" {
		t.Fatalf("token = %+v", s)
	}

	// An empty value clears the setting; clearing what is not there is fine.
	set(PluginSetting{ChannelID: "ch_a", Plugin: "game-studio", Key: "token"})
	set(PluginSetting{ChannelID: "ch_a", Plugin: "game-studio", Key: "never-set"})
	if list, _ := db.ProjectPluginConfig("ch_a"); len(list) != 1 || list[0].Key != "base_url" {
		t.Fatalf("after clearing token: %+v", list)
	}
	if list, _ := db.ProjectPluginConfig("ch_b"); len(list) != 1 || list[0].Value != "https://b" {
		t.Fatalf("ch_b was touched: %+v", list)
	}
}

// Several settings are saved together or not at all.
func TestProjectPluginConfigsAllOrNothing(t *testing.T) {
	db := testDB(t)
	err := db.SetProjectPluginConfigs([]PluginSetting{
		{ChannelID: "ch_a", Plugin: "p", Key: "a", Value: "1"},
		{ChannelID: "ch_a", Plugin: "p", Key: "", Value: "2"},
	})
	if err == nil {
		t.Fatal("a batch with a setting without a key was accepted")
	}
	if list, _ := db.ProjectPluginConfig("ch_a"); len(list) != 0 {
		t.Fatalf("half a batch was written: %+v", list)
	}
}
