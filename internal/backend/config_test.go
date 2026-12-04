package backend

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zulandar/pebble/internal/model"
	"github.com/zulandar/pebble/internal/store"
)

func mapEnv(m map[string]string) func(string) string {
	return func(k string) string {
		return m[k]
	}
}

func TestResolveConfigDefaultsToMarkdown(t *testing.T) {
	dir := t.TempDir()
	if _, err := store.Init(dir, "app", "docs/adr"); err != nil {
		t.Fatalf("store.Init: %v", err)
	}

	rc, err := ResolveConfig(ResolveOptions{
		WorkDir: dir,
		Getenv:  mapEnv(nil),
	})
	if err != nil {
		t.Fatalf("ResolveConfig: %v", err)
	}
	if rc.Backend != model.BackendMarkdown {
		t.Fatalf("expected markdown backend, got %q", rc.Backend)
	}
	if !rc.HasPebbleDir {
		t.Fatalf("expected HasPebbleDir=true")
	}
	if rc.Config.Prefix != "app" {
		t.Fatalf("expected prefix app, got %q", rc.Config.Prefix)
	}
}

func TestResolveConfigEphemeralClonePostgresWithoutPebbleDir(t *testing.T) {
	dir := t.TempDir()
	// Simulate an ephemeral Git clone with .git/ but NO .pebble/ directory.
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	sub := filepath.Join(dir, "services", "api")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}

	rc, err := ResolveConfig(ResolveOptions{
		WorkDir: sub,
		Getenv: mapEnv(map[string]string{
			EnvBackend:     "postgres",
			EnvDatabaseURL: "host=/var/run/postgresql dbname=pebble",
			EnvProject:     "payments-api",
		}),
	})
	if err != nil {
		t.Fatalf("ResolveConfig in ephemeral clone failed: %v", err)
	}
	if rc.Backend != model.BackendPostgres {
		t.Fatalf("expected postgres backend, got %q", rc.Backend)
	}
	if rc.HasPebbleDir {
		t.Fatalf("expected HasPebbleDir=false in ephemeral clone")
	}
	if rc.Project != "payments-api" {
		t.Fatalf("expected project payments-api, got %q", rc.Project)
	}
	if rc.RepoRoot != dir {
		t.Fatalf("expected RepoRoot=%s, got %s", dir, rc.RepoRoot)
	}
}

func TestResolveConfigMarkdownFailsWithoutPebbleDir(t *testing.T) {
	dir := t.TempDir()
	_, err := ResolveConfig(ResolveOptions{
		WorkDir: dir,
		Getenv:  mapEnv(nil),
	})
	if err == nil {
		t.Fatalf("expected error when .pebble/ missing in markdown mode")
	}
}

func TestResolveConfigPrecedenceEnvOverYAML(t *testing.T) {
	dir := t.TempDir()
	if _, err := store.Init(dir, "loc", "docs/adr"); err != nil {
		t.Fatalf("store.Init: %v", err)
	}
	cfgPath := filepath.Join(dir, ".pebble", "config.yaml")
	content := "prefix: loc\nadr_dir: docs/adr\nbackend: markdown\nproject: yaml-proj\n"
	if err := os.WriteFile(cfgPath, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	rc, err := ResolveConfig(ResolveOptions{
		WorkDir: dir,
		Getenv: mapEnv(map[string]string{
			EnvBackend:     "postgres",
			EnvDatabaseURL: "host=/run/postgresql dbname=pebble",
			EnvProject:     "env-proj",
		}),
	})
	if err != nil {
		t.Fatalf("ResolveConfig: %v", err)
	}
	if rc.Backend != model.BackendPostgres {
		t.Fatalf("expected env to override backend to postgres, got %q", rc.Backend)
	}
	if rc.Project != "env-proj" {
		t.Fatalf("expected env project env-proj, got %q", rc.Project)
	}
}

func TestParsePGXPoolConfigUnixSockets(t *testing.T) {
	cases := []struct {
		name     string
		dsn      string
		wantHost string
		wantDB   string
		wantSock bool
	}{
		{
			name:     "keyword var run socket",
			dsn:      "host=/var/run/postgresql dbname=pebble",
			wantHost: "/var/run/postgresql",
			wantDB:   "pebble",
			wantSock: true,
		},
		{
			name:     "keyword run socket",
			dsn:      "host=/run/postgresql dbname=pebble",
			wantHost: "/run/postgresql",
			wantDB:   "pebble",
			wantSock: true,
		},
		{
			name:     "uri socket query param",
			dsn:      "postgres:///pebble?host=/var/run/postgresql",
			wantHost: "/var/run/postgresql",
			wantDB:   "pebble",
			wantSock: true,
		},
		{
			name:     "bare socket path",
			dsn:      "/run/postgresql",
			wantHost: "/run/postgresql",
			wantSock: true,
		},
		{
			name:     "tcp url",
			dsn:      "postgres://svc-builder@127.0.0.1:5432/pebble?sslmode=disable",
			wantHost: "127.0.0.1",
			wantDB:   "pebble",
			wantSock: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := ParsePGXPoolConfig(tc.dsn)
			if err != nil {
				t.Fatalf("ParsePGXPoolConfig(%q): %v", tc.dsn, err)
			}
			if cfg.ConnConfig.Host != tc.wantHost {
				t.Fatalf("Host = %q, want %q", cfg.ConnConfig.Host, tc.wantHost)
			}
			if tc.wantDB != "" && cfg.ConnConfig.Database != tc.wantDB {
				t.Fatalf("Database = %q, want %q", cfg.ConnConfig.Database, tc.wantDB)
			}
			if got := IsUnixSocketConfig(cfg); got != tc.wantSock {
				t.Fatalf("IsUnixSocketConfig = %v, want %v", got, tc.wantSock)
			}
			if cfg.ConnConfig.User == "" {
				t.Fatalf("expected non-empty User (defaulting to current OS user for peer auth)")
			}
			if tc.wantSock && cfg.ConnConfig.Password != "" {
				t.Fatalf("expected empty password for Unix socket peer auth, got %q", cfg.ConnConfig.Password)
			}
			if tc.wantSock && cfg.ConnConfig.TLSConfig != nil {
				t.Fatalf("expected TLSConfig=nil for Unix domain socket")
			}
		})
	}
}
