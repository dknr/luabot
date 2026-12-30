package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/dknr/ragecore"
)

// LoadConfig loads the connection/crypto settings via ragecore and the
// per-script config sections under the top-level "luabot" key:
//
//	{
//	  "homeserver": "…", "user": "…", "password": "…", // ragecore fields
//	  "luabot": {
//	    "join":    { "whitelist": ["@dknr:caos.one"] },  // for scripts/join.lua
//	    "linkbot": { "allowed_domains": ["github.com"] } // for scripts/linkbot.lua
//	  }
//	}
//
// The section key is the script's filename stem. Sections are returned as
// decoded JSON values, uninterpreted — the Go side never learns what a
// section means; each script reads its own section from the Lua global
// `config`. A missing "luabot" key (or a missing section) yields an empty
// section. A section that is not a JSON object is an error.
func LoadConfig(path string) (*ragecore.Config, map[string]map[string]interface{}, error) {
	base, err := ragecore.LoadConfig(path)
	if err != nil {
		return nil, nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var wrapper struct {
		Luabot map[string]json.RawMessage `json:"luabot"`
	}
	if err := json.Unmarshal(data, &wrapper); err != nil {
		return nil, nil, fmt.Errorf("parse luabot sections: %w", err)
	}
	sections := make(map[string]map[string]interface{}, len(wrapper.Luabot))
	for name, raw := range wrapper.Luabot {
		var section map[string]interface{}
		if err := json.Unmarshal(raw, &section); err != nil {
			return nil, nil, fmt.Errorf("luabot.%s: config section must be a JSON object: %w", name, err)
		}
		if section == nil {
			section = map[string]interface{}{}
		}
		sections[name] = section
	}
	return base, sections, nil
}
