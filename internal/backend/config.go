package backend

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zulandar/pebble/internal/model"
	"github.com/zulandar/pebble/internal/store"
	"gopkg.in/yaml.v3"
)

// Environment variable names for backend & Postgres configuration.
const (
	EnvBackend     = "PEBBLE_BACKEND"
	EnvDatabaseURL = "PEBBLE_DATABASE_URL"
	EnvProject     = "PEBBLE_PROJECT"
)

// ResolveOptions configures how Pebble resolves backend settings from disk, env, and flags.
type ResolveOptions struct {
	WorkDir             string
	BackendOverride     string
	DatabaseURLOverride string
	ProjectOverride     string
	Getenv              func(string) string
}

// ResolvedConfig captures the final merged backend configuration.
type ResolvedConfig struct {
	Backend      string
	DatabaseURL  string
	Project      string
	WorkDir      string
	RepoRoot     string
	HasPebbleDir bool
	Config       model.Config
}

// ResolveConfig merges CLI overrides, environment variables (PEBBLE_BACKEND, PEBBLE_DATABASE_URL,
// PEBBLE_PROJECT), and optional .pebble/config.yaml into a concrete ResolvedConfig.
//
// In postgres mode, .pebble/config.yaml is optional so Pebble runs cleanly inside ephemeral Git
// clones that have no .pebble/ directory committed.
func ResolveConfig(opts ResolveOptions) (*ResolvedConfig, error) {
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}

	workDir := strings.TrimSpace(opts.WorkDir)
	if workDir == "" {
		var err error
		workDir, err = os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("resolve working directory: %w", err)
		}
	}
	absDir, err := filepath.Abs(workDir)
	if err != nil {
		return nil, fmt.Errorf("resolve directory %s: %w", workDir, err)
	}

	// Attempt to discover an existing .pebble/config.yaml upward without failing yet.
	var fileCfg model.Config
	repoRoot := absDir
	hasPebbleDir := false
	if root, cfg, ok, err := findConfigUpward(absDir); err != nil {
		return nil, err
	} else if ok {
		fileCfg = cfg
		repoRoot = root
		hasPebbleDir = true
	} else if gitRoot := findGitRootUpward(absDir); gitRoot != "" {
		repoRoot = gitRoot
	}

	// Precedence: CLI override > env var > .pebble/config.yaml.
	dbURL := firstNonEmpty(
		opts.DatabaseURLOverride,
		getenv(EnvDatabaseURL),
		fileCfg.DatabaseURL,
	)

	project := firstNonEmpty(
		opts.ProjectOverride,
		getenv(EnvProject),
		fileCfg.Project,
	)

	explicitBackend := strings.ToLower(firstNonEmpty(
		opts.BackendOverride,
		getenv(EnvBackend),
		fileCfg.Backend,
	))

	backendName := explicitBackend
	if backendName == "" {
		if dbURL != "" {
			backendName = model.BackendPostgres
		} else {
			backendName = model.BackendMarkdown
		}
	}

	switch backendName {
	case model.BackendMarkdown, model.BackendPostgres:
	default:
		return nil, model.ErrValidation("invalid pebble backend %q (must be %q or %q)", backendName, model.BackendMarkdown, model.BackendPostgres)
	}

	if backendName == model.BackendMarkdown {
		if !hasPebbleDir {
			return nil, model.ErrNotFound("pebble repository not found from %s. Run 'pb init' to initialize one.", absDir)
		}
		cfg := applyConfigDefaults(fileCfg, repoRoot)
		cfg.Backend = model.BackendMarkdown
		return &ResolvedConfig{
			Backend:      model.BackendMarkdown,
			DatabaseURL:  dbURL,
			Project:      firstNonEmpty(project, cfg.Prefix),
			WorkDir:      absDir,
			RepoRoot:     repoRoot,
			HasPebbleDir: true,
			Config:       cfg,
		}, nil
	}

	// PostgreSQL backend: allowed even when HasPebbleDir is false (ephemeral clones).
	if dbURL == "" {
		if pgHost := strings.TrimSpace(getenv("PGHOST")); pgHost != "" {
			dbURL = "host=" + pgHost
			if pgDB := strings.TrimSpace(getenv("PGDATABASE")); pgDB != "" {
				dbURL += " dbname=" + pgDB
			}
		}
	}
	if dbURL == "" {
		return nil, model.ErrValidation("postgres backend requires %s (or database_url in .pebble/config.yaml)", EnvDatabaseURL)
	}

	if project == "" {
		project = firstNonEmpty(fileCfg.Prefix, model.Slugify(filepath.Base(repoRoot)))
	}

	cfg := applyConfigDefaults(fileCfg, repoRoot)
	cfg.Backend = model.BackendPostgres
	cfg.DatabaseURL = dbURL
	cfg.Project = project
	if fileCfg.Prefix == "" && project != "" {
		cfg.Prefix = project
	}

	return &ResolvedConfig{
		Backend:      model.BackendPostgres,
		DatabaseURL:  dbURL,
		Project:      project,
		WorkDir:      absDir,
		RepoRoot:     repoRoot,
		HasPebbleDir: hasPebbleDir,
		Config:       cfg,
	}, nil
}

// ParsePGXPoolConfig parses a PostgreSQL DSN (URI or libpq keyword/value string) for pgxpool,
// with first-class support for Unix domain socket paths (e.g. host=/var/run/postgresql or
// /run/postgresql) and OS current-user defaults for Linux peer (SO_PEERCRED) authentication.
func ParsePGXPoolConfig(dsn string) (*pgxpool.Config, error) {
	raw := strings.TrimSpace(dsn)
	if raw == "" {
		return nil, model.ErrValidation("empty PostgreSQL database URL")
	}

	// Convenience: if a caller passes a bare Unix socket directory like "/var/run/postgresql",
	// normalize it to a valid libpq keyword DSN.
	if strings.HasPrefix(raw, "/") && !strings.ContainsAny(raw, " \t=") {
		raw = "host=" + raw
	}

	cfg, err := pgxpool.ParseConfig(raw)
	if err != nil {
		return nil, model.ErrValidation("invalid PostgreSQL database URL: %v", err)
	}

	// Ensure Unix domain socket connections default User to the current OS service account
	// so PostgreSQL kernel peer (SO_PEERCRED) auth works with zero passwords or secret files.
	if cfg.ConnConfig.User == "" {
		if u := currentOSUsername(); u != "" {
			cfg.ConnConfig.User = u
		}
	}

	// For Unix domain sockets, ensure TLS is disabled (peer auth runs over local AF_UNIX).
	if IsUnixSocketConfig(cfg) {
		cfg.ConnConfig.TLSConfig = nil
	}

	return cfg, nil
}

// IsUnixSocketConfig reports whether the parsed pgxpool config connects over a Unix domain socket.
func IsUnixSocketConfig(cfg *pgxpool.Config) bool {
	if cfg == nil || cfg.ConnConfig == nil {
		return false
	}
	if strings.HasPrefix(cfg.ConnConfig.Host, "/") {
		return true
	}
	for _, fb := range cfg.ConnConfig.Fallbacks {
		if strings.HasPrefix(fb.Host, "/") {
			return true
		}
	}
	return false
}

func currentOSUsername() string {
	if u, err := user.Current(); err == nil && strings.TrimSpace(u.Username) != "" {
		return strings.TrimSpace(u.Username)
	}
	if v := strings.TrimSpace(os.Getenv("USER")); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("USERNAME")); v != "" {
		return v
	}
	return ""
}

func findConfigUpward(startDir string) (string, model.Config, bool, error) {
	cur := startDir
	for {
		cfgPath := filepath.Join(cur, store.PebbleDirName, store.ConfigFile)
		if info, err := os.Stat(cfgPath); err == nil && !info.IsDir() {
			raw, err := os.ReadFile(cfgPath)
			if err != nil {
				return "", model.Config{}, false, fmt.Errorf("read %s: %w", cfgPath, err)
			}
			var cfg model.Config
			if err := yaml.Unmarshal(raw, &cfg); err != nil {
				return "", model.Config{}, false, fmt.Errorf("parse %s: %w", cfgPath, err)
			}
			return cur, cfg, true, nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return "", model.Config{}, false, nil
}

func findGitRootUpward(startDir string) string {
	cur := startDir
	for {
		if _, err := os.Stat(filepath.Join(cur, ".git")); err == nil {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return ""
}

func applyConfigDefaults(cfg model.Config, repoRoot string) model.Config {
	if cfg.Prefix == "" {
		cfg.Prefix = store.DerivePrefix(repoRoot)
	}
	if cfg.ADRDir == "" {
		cfg.ADRDir = "docs/adr"
	}
	if cfg.DefaultLeaseTTL == "" {
		cfg.DefaultLeaseTTL = "2h"
	}
	if cfg.TokenBudget <= 0 {
		cfg.TokenBudget = model.DefaultShowContextTokens
	}
	return cfg
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
