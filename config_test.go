package main

import (
	"os"
	"path/filepath"
	"testing"
)

func writeConfig(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const baseConfig = `{"homeserver":"https://example.org","user":"@bot:example.org","password":"pw"}`

func TestLoadConfigSections(t *testing.T) {
	path := writeConfig(t, `{"homeserver":"https://example.org","user":"@bot:example.org","password":"pw",
		"luabot":{"join":{"whitelist":["@dknr:caos.one"]},"linkbot":{"allowed_domains":["github.com"]}}}`)
	base, sections, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if base.User != "@bot:example.org" {
		t.Errorf("base.User = %q", base.User)
	}
	if got := sections["join"]["whitelist"]; len(got.([]interface{})) != 1 || got.([]interface{})[0] != "@dknr:caos.one" {
		t.Errorf("join.whitelist = %v", got)
	}
	if _, ok := sections["ping"]; ok {
		t.Error("unexpected ping section")
	}
}

func TestLoadConfigNoLuabotSection(t *testing.T) {
	_, sections, err := LoadConfig(writeConfig(t, baseConfig))
	if err != nil {
		t.Fatal(err)
	}
	if len(sections) != 0 {
		t.Errorf("sections = %v, want empty", sections)
	}
}

func TestLoadConfigNonObjectSection(t *testing.T) {
	path := writeConfig(t, `{"homeserver":"https://example.org","user":"@bot:example.org","password":"pw",
		"luabot":{"join":["@dknr:caos.one"]}}`)
	if _, _, err := LoadConfig(path); err == nil {
		t.Fatal("expected error for non-object luabot.join section")
	}
}

func TestLoadConfigMissingRequired(t *testing.T) {
	if _, _, err := LoadConfig(writeConfig(t, `{"luabot":{}}`)); err == nil {
		t.Fatal("expected error for missing ragecore fields")
	}
}
