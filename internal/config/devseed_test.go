// SPDX-License-Identifier: Apache-2.0

package config

import (
	"strings"
	"testing"
)

// TestDevSeedRefusedOutsideDevelopment: maturad does not start with MATURA_DEV_SEED anywhere but on a developer's own
// computer, with real sign-in.
func TestDevSeedRefusedOutsideDevelopment(t *testing.T) {
	quickstart := map[string]string{"MATURA_ENV": "development", "MATURA_AUTH": "oidc",
		"MATURA_DATABASE_URL": "postgres://x@localhost/y", "MATURA_PUBLIC_URL": "http://localhost:6001",
		"MATURA_ISSUER":   "http://localhost:6002/realms/matura",
		"MATURA_DEV_SEED": "/seed/quickstart-seed.json", "MATURA_KEK": "bWF0dXJhLWRldmVsb3BtZW50LW9ubHkta2V5LTAwMDE="}
	for name, c := range map[string]struct {
		change map[string]string
		ok     bool
	}{
		"the quick start":      {nil, true},
		"127.0.0.1":            {map[string]string{"MATURA_PUBLIC_URL": "http://127.0.0.1:6001"}, true},
		"::1":                  {map[string]string{"MATURA_PUBLIC_URL": "http://[::1]:6001"}, true},
		"a .localhost name":    {map[string]string{"MATURA_PUBLIC_URL": "http://matura.localhost:6001"}, true},
		"production":           {map[string]string{"MATURA_ENV": "production"}, false},
		"staging":              {map[string]string{"MATURA_ENV": "staging"}, false},
		"no environment":       {map[string]string{"MATURA_ENV": ""}, false},
		"another environment":  {map[string]string{"MATURA_ENV": "Development"}, false},
		"simulated sign-in":    {map[string]string{"MATURA_AUTH": "dev"}, false},
		"a public address":     {map[string]string{"MATURA_PUBLIC_URL": "https://id.example.com"}, false},
		"an address like it":   {map[string]string{"MATURA_PUBLIC_URL": "http://localhost.example.com:6001"}, false},
		"a user name like it":  {map[string]string{"MATURA_PUBLIC_URL": "http://localhost@id.example.com"}, false},
		"a private address":    {map[string]string{"MATURA_PUBLIC_URL": "http://192.168.1.5:6001"}, false},
		"every address":        {map[string]string{"MATURA_PUBLIC_URL": "http://0.0.0.0:6001"}, false},
		"no scheme":            {map[string]string{"MATURA_PUBLIC_URL": "localhost:6001"}, false},
		"Keycloak on a server": {map[string]string{"MATURA_ISSUER": "https://login.example.com/realms/matura"}, false},
		"production, https": {map[string]string{"MATURA_ENV": "production",
			"MATURA_PUBLIC_URL": "https://id.example.com", "MATURA_ISSUER": "https://login.example.com/realms/matura"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			for k, v := range quickstart {
				t.Setenv(k, v)
			}
			for k, v := range c.change {
				t.Setenv(k, v)
			}
			cfg, err := FromEnv()
			if c.ok && (err != nil || cfg.DevSeed != "/seed/quickstart-seed.json") {
				t.Fatalf("refused: %q, %v", cfg.DevSeed, err)
			}
			if !c.ok && (err == nil || !strings.Contains(err.Error(), "MATURA_DEV_SEED is for the quick start on your own "+
				"computer")) {
				t.Fatalf("not refused for the seed: %v", err)
			}
			t.Setenv("MATURA_DEV_SEED", "")
			if cfg, err = FromEnv(); c.ok && (err != nil || cfg.DevSeed != "") {
				t.Fatalf("without the seed: %q, %v", cfg.DevSeed, err)
			}
		})
	}
}
