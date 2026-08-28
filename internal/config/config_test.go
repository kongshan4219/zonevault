package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}
	return path
}

func TestLoadReadsMySQLSectionAndIgnoresUnknownKeys(t *testing.T) {
	// The real config.json already carries keys belonging to later slices.
	// Loading must not care about them.
	path := writeConfig(t, `{
	  "listen_addr": ":28282",
	  "mysql": {
	    "host": "db.example.invalid",
	    "port": 32351,
	    "user": "zonevault",
	    "password": "secret",
	    "database": "zonevault",
	    "tls": "preferred"
	  },
	  "cookie_secure": true,
	  "refresh_token_ttl": "168h"
	}`)

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := MySQLConfig{
		Host: "db.example.invalid", Port: 32351, User: "zonevault",
		Password: "secret", Database: "zonevault", TLS: "preferred",
	}
	if cfg.MySQL != want {
		t.Errorf("MySQL = %+v, want %+v", cfg.MySQL, want)
	}
}

func TestLoadRejectsBadConfigs(t *testing.T) {
	cases := map[string]string{
		"missing host": `{"mysql":{"port":3306,"user":"u","database":"d"}}`,
		"bad port":     `{"mysql":{"host":"h","port":0,"user":"u","database":"d"}}`,
		"missing user": `{"mysql":{"host":"h","port":3306,"database":"d"}}`,
		"missing db":   `{"mysql":{"host":"h","port":3306,"user":"u"}}`,
		"unknown tls":  `{"mysql":{"host":"h","port":3306,"user":"u","database":"d","tls":"maybe"}}`,
		"not json":     `{`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(writeConfig(t, body)); err == nil {
				t.Fatal("Load succeeded, want an error")
			}
		})
	}
}

func TestLoadReportsMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "absent.json")); err == nil {
		t.Fatal("Load succeeded on a missing file, want an error")
	}
}

func TestDSN(t *testing.T) {
	m := MySQLConfig{
		Host: "192.0.2.10", Port: 32351, User: "zonevault",
		// A password with DSN metacharacters must survive intact.
		Password: "p@ss/w:rd?x", Database: "zonevault", TLS: "preferred",
	}

	plain := m.DSN(false)
	if strings.Contains(plain, "multiStatements") {
		t.Errorf("DSN(false) = %q, must not enable multiStatements", plain)
	}
	if !strings.Contains(m.DSN(true), "multiStatements=true") {
		t.Errorf("DSN(true) = %q, want multiStatements enabled", m.DSN(true))
	}

	// Round-tripping through the driver's own parser is what actually matters:
	// it proves the password survived and the connection settings arrive.
	parsed, err := mysql.ParseDSN(plain)
	if err != nil {
		t.Fatalf("ParseDSN(%q): %v", plain, err)
	}
	if parsed.User != m.User || parsed.Passwd != m.Password {
		t.Errorf("credentials = %q/%q, want %q/%q", parsed.User, parsed.Passwd, m.User, m.Password)
	}
	if parsed.Addr != "192.0.2.10:32351" || parsed.DBName != m.Database {
		t.Errorf("target = %q/%q, want %q/%q", parsed.Addr, parsed.DBName, "192.0.2.10:32351", m.Database)
	}
	if parsed.Collation != Collation {
		t.Errorf("collation = %q, want %q", parsed.Collation, Collation)
	}
	if !parsed.ParseTime {
		t.Error("parseTime is off, want on")
	}
	if parsed.Loc != time.UTC {
		t.Errorf("loc = %v, want UTC", parsed.Loc)
	}
	if parsed.TLSConfig != "preferred" {
		t.Errorf("tls = %q, want %q", parsed.TLSConfig, "preferred")
	}
}

func TestDSNOmitsTLSWhenUnset(t *testing.T) {
	m := MySQLConfig{Host: "h", Port: 3306, User: "u", Database: "d"}
	if got := m.DSN(false); strings.Contains(got, "tls=") {
		t.Errorf("DSN = %q, want no tls parameter", got)
	}
}
