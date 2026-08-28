// Package config loads the ZoneVault runtime configuration from config.json.
package config

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strconv"
	"time"

	"github.com/go-sql-driver/mysql"
)

// Collation is applied to every connection and to every table ZoneVault
// creates. Binary collation keeps comparisons case- and accent-sensitive.
const Collation = "utf8mb4_bin"

// Config mirrors the subset of config.json that the confirmed slices need.
// Unknown keys are ignored, so a later slice adds its own section without
// disturbing the ones already in use.
type Config struct {
	MySQL      MySQLConfig `json:"mysql"`
	ListenAddr string      `json:"listen_addr"`
}

// MySQLConfig describes the connection to the runtime metadata database.
type MySQLConfig struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	Password string `json:"password"`
	Database string `json:"database"`
	TLS      string `json:"tls"`
}

// tlsModes are the tls= values go-sql-driver understands on its own, without a
// separately registered TLS configuration.
var tlsModes = map[string]bool{
	"":            true,
	"false":       true,
	"true":        true,
	"skip-verify": true,
	"preferred":   true,
}

// Load reads and validates config.json.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := cfg.MySQL.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if cfg.ListenAddr == "" {
		return nil, fmt.Errorf("%s: listen_addr is empty", path)
	}
	return &cfg, nil
}

// Validate reports whether the mysql section is usable.
func (m MySQLConfig) Validate() error {
	switch {
	case m.Host == "":
		return fmt.Errorf("mysql.host is empty")
	case m.Port <= 0 || m.Port > 65535:
		return fmt.Errorf("mysql.port %d is out of range", m.Port)
	case m.User == "":
		return fmt.Errorf("mysql.user is empty")
	case m.Database == "":
		return fmt.Errorf("mysql.database is empty")
	case !tlsModes[m.TLS]:
		return fmt.Errorf("mysql.tls %q is not one of false, true, skip-verify, preferred", m.TLS)
	}
	return nil
}

// DSN builds the go-sql-driver connection string.
//
// multiStatements is enabled only for the migration connection, never for the
// application pool: a single migration file may hold more than one statement,
// application queries never should.
func (m MySQLConfig) DSN(multiStatements bool) string {
	c := mysql.NewConfig()
	c.Net = "tcp"
	c.Addr = net.JoinHostPort(m.Host, strconv.Itoa(m.Port))
	c.User = m.User
	c.Passwd = m.Password
	c.DBName = m.Database
	c.Collation = Collation
	c.Loc = time.UTC
	c.ParseTime = true
	c.TLSConfig = m.TLS
	c.MultiStatements = multiStatements
	return c.FormatDSN()
}
