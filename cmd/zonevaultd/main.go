// Command zonevaultd is the ZoneVault server.
//
// Startup so far is: read config.json, connect to MySQL, bring the schema up to
// date (or verify it, with -check), report what happened. Later slices append
// their listener to the end of that sequence; nothing before it changes.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"zonevault/internal/config"
	"zonevault/internal/migrate"
)

const (
	connectTimeout = 30 * time.Second
	schemaTimeout  = 5 * time.Minute
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "zonevaultd: "+err.Error())
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("zonevaultd", flag.ContinueOnError)
	configPath := fs.String("config", "config.json", "path to config.json")
	checkOnly := fs.Bool("check", false, "verify the schema and exit non-zero if it is not up to date, without changing anything")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	source, err := migrate.EmbeddedSource()
	if err != nil {
		return err
	}

	// multiStatements is on because a migration file may hold more than one
	// statement. This pool exists only for the schema step.
	db, err := sql.Open("mysql", cfg.MySQL.DSN(true))
	if err != nil {
		return fmt.Errorf("open mysql: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(4)

	pingCtx, cancelPing := context.WithTimeout(context.Background(), connectTimeout)
	defer cancelPing()
	if err := db.PingContext(pingCtx); err != nil {
		return fmt.Errorf("connect to mysql %s:%d/%s: %w", cfg.MySQL.Host, cfg.MySQL.Port, cfg.MySQL.Database, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), schemaTimeout)
	defer cancel()
	runner := &migrate.Runner{DB: db, Source: source}

	if *checkOnly {
		status, err := runner.Check(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintln(out, checkSummary(status))
		if !status.Initialized || len(status.Pending) > 0 {
			return errors.New("schema is not up to date")
		}
		return nil
	}

	status, err := runner.Run(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, runSummary(status))
	return nil
}

func checkSummary(s *migrate.Status) string {
	switch {
	case !s.Initialized:
		return fmt.Sprintf("schema check: not initialized, %d migration(s) pending: %s",
			len(s.Pending), names(s.Pending))
	case len(s.Pending) > 0:
		return fmt.Sprintf("schema check: at version %04d, %d migration(s) pending: %s",
			s.Current, len(s.Pending), names(s.Pending))
	default:
		return fmt.Sprintf("schema check: up to date at version %04d (%d applied)", s.Current, len(s.Applied))
	}
}

func runSummary(s *migrate.Status) string {
	// A fresh database gets its bookkeeping table from version 0000, which is
	// applied by bootstrapping rather than by the pending loop, so say so
	// instead of reporting an empty run as "up to date".
	prefix := ""
	if s.Bootstrapped {
		prefix = "schema initialized"
		if len(s.Migrated) == 0 {
			return fmt.Sprintf("%s at version %04d (%d applied)", prefix, s.Current, len(s.Applied))
		}
		prefix += " and migrated"
	} else {
		if len(s.Migrated) == 0 {
			return fmt.Sprintf("schema up to date at version %04d (%d applied, 0 pending)", s.Current, len(s.Applied))
		}
		prefix = "schema migrated"
	}
	from := s.Current - uint64(len(s.Migrated))
	return fmt.Sprintf("%s %04d -> %04d: applied %s", prefix, from, s.Current, names(s.Migrated))
}

func names(ms []migrate.Migration) string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.FileName
	}
	return strings.Join(out, ", ")
}
