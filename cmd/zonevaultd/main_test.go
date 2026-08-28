package main

import (
	"testing"

	"zonevault/internal/migrate"
)

func migrations(names ...string) []migrate.Migration {
	out := make([]migrate.Migration, len(names))
	for i, name := range names {
		out[i] = migrate.Migration{FileName: name}
	}
	return out
}

func TestRunSummary(t *testing.T) {
	cases := []struct {
		name   string
		status migrate.Status
		want   string
	}{{
		name:   "fresh database",
		status: migrate.Status{Bootstrapped: true, Current: 0, Applied: make([]migrate.AppliedRecord, 1)},
		want:   "schema initialized at version 0000 (1 applied)",
	}, {
		name: "fresh database with business tables",
		status: migrate.Status{
			Bootstrapped: true, Current: 2,
			Applied:  make([]migrate.AppliedRecord, 3),
			Migrated: migrations("0001_users.up.sql", "0002_sessions.up.sql"),
		},
		want: "schema initialized and migrated 0000 -> 0002: applied 0001_users.up.sql, 0002_sessions.up.sql",
	}, {
		name: "catching up",
		status: migrate.Status{
			Current:  2,
			Applied:  make([]migrate.AppliedRecord, 3),
			Migrated: migrations("0002_sessions.up.sql"),
		},
		want: "schema migrated 0001 -> 0002: applied 0002_sessions.up.sql",
	}, {
		name:   "nothing to do",
		status: migrate.Status{Current: 2, Applied: make([]migrate.AppliedRecord, 3)},
		want:   "schema up to date at version 0002 (3 applied, 0 pending)",
	}}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := runSummary(&tc.status); got != tc.want {
				t.Errorf("runSummary =\n  %q\nwant\n  %q", got, tc.want)
			}
		})
	}
}

func TestCheckSummary(t *testing.T) {
	cases := []struct {
		name   string
		status migrate.Status
		want   string
	}{{
		name:   "never initialized",
		status: migrate.Status{Pending: migrations("0000_schema_migrations.up.sql")},
		want:   "schema check: not initialized, 1 migration(s) pending: 0000_schema_migrations.up.sql",
	}, {
		name: "behind",
		status: migrate.Status{
			Initialized: true, Current: 1,
			Applied: make([]migrate.AppliedRecord, 2),
			Pending: migrations("0002_sessions.up.sql"),
		},
		want: "schema check: at version 0001, 1 migration(s) pending: 0002_sessions.up.sql",
	}, {
		name:   "up to date",
		status: migrate.Status{Initialized: true, Current: 0, Applied: make([]migrate.AppliedRecord, 1)},
		want:   "schema check: up to date at version 0000 (1 applied)",
	}}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := checkSummary(&tc.status); got != tc.want {
				t.Errorf("checkSummary =\n  %q\nwant\n  %q", got, tc.want)
			}
		})
	}
}
