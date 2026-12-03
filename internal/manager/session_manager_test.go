package manager

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dhub/internal/store"
	"github.com/microsoft/go-mssqldb/msdsn"
	_ "modernc.org/sqlite"
)

func setupTestStore(t *testing.T) (*store.LocalStore, func()) {
	t.Helper()
	tmpDir, err := os.MkdirTemp("", "dhub-mgr-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}

	t.Setenv("DHUB_CONFIG_DIR", tmpDir)

	s, err := store.NewLocalStore()
	if err != nil {
		os.RemoveAll(tmpDir)
		t.Fatalf("failed to create store: %v", err)
	}

	cleanup := func() {
		s.Close()
		os.RemoveAll(tmpDir)
	}
	return s, cleanup
}

func TestSessionManager_SQLiteLifecycle(t *testing.T) {
	st, cleanup := setupTestStore(t)
	defer cleanup()

	tmpDir := t.TempDir()
	dbFile := filepath.Join(tmpDir, "session_test.db")

	cfg := store.ConnectionConfig{
		ID:           "test-sqlite-session",
		Name:         "Session Test DB",
		Driver:       "sqlite",
		FilePath:     dbFile,
		DatabaseName: "main",
	}

	ctx := context.Background()
	mgr := NewSessionManager(st)

	// 1. TestConnection
	if err := mgr.TestConnection(ctx, cfg); err != nil {
		t.Fatalf("TestConnection failed: %v", err)
	}

	// 2. Save connection to store
	if _, err := st.SaveConnection(ctx, cfg); err != nil {
		t.Fatalf("failed to save connection: %v", err)
	}

	// 3. GetOrConnect
	drv1, err := mgr.GetOrConnect(ctx, cfg.ID)
	if err != nil {
		t.Fatalf("GetOrConnect failed: %v", err)
	}
	if drv1 == nil {
		t.Fatal("expected driver, got nil")
	}

	// 4. Repeated GetOrConnect returns same driver instance
	drv2, err := mgr.GetOrConnect(ctx, cfg.ID)
	if err != nil {
		t.Fatalf("second GetOrConnect failed: %v", err)
	}
	if drv1 != drv2 {
		t.Error("expected same driver instance from cache")
	}

	// 5. Disconnect removes session
	mgr.Disconnect(cfg.ID)

	// 6. Verify session map is empty
	mgr.mu.RLock()
	_, exists := mgr.sessions[cfg.ID]
	mgr.mu.RUnlock()
	if exists {
		t.Error("expected session to be removed after disconnect")
	}
}

func TestSessionManager_MariaDBDriver(t *testing.T) {
	st, cleanup := setupTestStore(t)
	defer cleanup()

	mgr := NewSessionManager(st)
	cfg := store.ConnectionConfig{
		ID:           "test-mariadb-driver",
		Driver:       "mariadb",
		Host:         "127.0.0.1",
		Port:         3306,
		Username:     "root",
		DatabaseName: "testdb",
	}

	drv, err := mgr.createDriver(cfg, cfg.Host, cfg.Port)
	if err != nil {
		t.Fatalf("unexpected error creating mariadb driver: %v", err)
	}
	if drv == nil {
		t.Fatal("expected driver to be created, got nil")
	}
}

func TestSessionManager_RedisDriver(t *testing.T) {
	st, cleanup := setupTestStore(t)
	defer cleanup()

	mgr := NewSessionManager(st)
	cfg := store.ConnectionConfig{
		ID:           "test-redis-driver",
		Driver:       "redis",
		Host:         "127.0.0.1",
		Port:         6379,
		Password:     "secret",
		DatabaseName: "0",
	}

	drv, err := mgr.createDriver(cfg, cfg.Host, cfg.Port)
	if err != nil {
		t.Fatalf("unexpected error creating redis driver: %v", err)
	}
	if drv == nil {
		t.Fatal("expected driver to be created, got nil")
	}
}

func TestSessionManager_MSSQLDriver(t *testing.T) {
	st, cleanup := setupTestStore(t)
	defer cleanup()

	mgr := NewSessionManager(st)
	cfg := store.ConnectionConfig{
		ID:           "test-mssql-driver",
		Driver:       "mssql",
		Host:         "127.0.0.1",
		Port:         1433,
		Username:     "sa",
		Password:     "secret",
		DatabaseName: "master",
	}

	drv, err := mgr.createDriver(cfg, cfg.Host, cfg.Port)
	if err != nil {
		t.Fatalf("unexpected error creating mssql driver: %v", err)
	}
	if drv == nil {
		t.Fatal("expected driver to be created, got nil")
	}
}

func TestSessionManager_MongoDBDriver(t *testing.T) {
	st, cleanup := setupTestStore(t)
	defer cleanup()

	mgr := NewSessionManager(st)
	cfg := store.ConnectionConfig{
		ID:           "test-mongodb-driver",
		Driver:       "mongodb",
		Host:         "127.0.0.1",
		Port:         27017,
		Username:     "admin",
		Password:     "secret",
		DatabaseName: "admin",
	}

	drv, err := mgr.createDriver(cfg, cfg.Host, cfg.Port)
	if err != nil {
		t.Fatalf("unexpected error creating mongodb driver: %v", err)
	}
	if drv == nil {
		t.Fatal("expected driver to be created, got nil")
	}
}

func TestSessionManager_ClickHouseDriver(t *testing.T) {
	st, cleanup := setupTestStore(t)
	defer cleanup()

	mgr := NewSessionManager(st)
	cfg := store.ConnectionConfig{
		ID:           "test-clickhouse-driver",
		Driver:       "clickhouse",
		Host:         "127.0.0.1",
		Port:         9000,
		Username:     "default",
		Password:     "secret",
		DatabaseName: "default",
	}

	drv, err := mgr.createDriver(cfg, cfg.Host, cfg.Port)
	if err != nil {
		t.Fatalf("unexpected error creating clickhouse driver: %v", err)
	}
	if drv == nil {
		t.Fatal("expected driver to be created, got nil")
	}
}

func TestSessionManager_UnsupportedDriver(t *testing.T) {
	st, cleanup := setupTestStore(t)
	defer cleanup()

	mgr := NewSessionManager(st)
	cfg := store.ConnectionConfig{
		ID:     "invalid-driver",
		Driver: "oracle",
	}

	err := mgr.TestConnection(context.Background(), cfg)
	if err == nil {
		t.Fatal("expected error for unsupported driver, got nil")
	}
}

func TestMSSQLDSN_DefaultSSLKeepsLoginEncrypted(t *testing.T) {
	for _, sslMode := range []string{"", "disable"} {
		cfg := store.ConnectionConfig{
			Driver:       "mssql",
			Host:         "127.0.0.1",
			Port:         1433,
			Username:     "sa",
			Password:     "secret",
			DatabaseName: "master",
			SSLMode:      sslMode,
		}
		dsn, err := buildMSSQLDSN(cfg, cfg.Host, cfg.Port)
		if err != nil {
			t.Fatalf("SSLMode=%q: buildMSSQLDSN failed: %v", sslMode, err)
		}
		if !strings.Contains(dsn, "encrypt=false") {
			t.Errorf("SSLMode=%q: expected DSN %q to contain encrypt=false", sslMode, dsn)
		}
		if strings.Contains(dsn, "encrypt=disable") {
			t.Errorf("SSLMode=%q: expected DSN %q not to contain encrypt=disable", sslMode, dsn)
		}
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatalf("SSLMode=%q: url.Parse(%q) failed: %v", sslMode, dsn, err)
		}
		if u.Query().Has("trustservercertificate") {
			t.Errorf("SSLMode=%q: expected trustservercertificate not to be set in DSN %q", sslMode, dsn)
		}
	}
}

func TestMSSQLDSN_Strict(t *testing.T) {
	cfg := store.ConnectionConfig{
		Driver:       "mssql",
		Host:         "127.0.0.1",
		Port:         1433,
		Username:     "sa",
		Password:     "secret",
		DatabaseName: "master",
		SSLMode:      "strict",
	}
	dsn, err := buildMSSQLDSN(cfg, cfg.Host, cfg.Port)
	if err != nil {
		t.Fatalf("buildMSSQLDSN failed: %v", err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("url.Parse(%q) failed: %v", dsn, err)
	}
	if got := u.Query().Get("encrypt"); got != "strict" {
		t.Errorf("encrypt = %q, want %q", got, "strict")
	}
	if got := u.Query().Get("trustservercertificate"); got != "false" {
		t.Errorf("trustservercertificate = %q, want %q", got, "false")
	}
}

func TestBuildMSSQLDSN(t *testing.T) {
	t.Run("named instance without port", func(t *testing.T) {
		cfg := store.ConnectionConfig{
			Driver:       "mssql",
			Host:         `srv\SQLEXPRESS`,
			Port:         0,
			Username:     "sa",
			Password:     "secret",
			DatabaseName: "appdb",
		}
		dsn, err := buildMSSQLDSN(cfg, cfg.Host, cfg.Port)
		if err != nil {
			t.Fatalf("buildMSSQLDSN failed: %v", err)
		}
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatalf("url.Parse(%q) failed: %v", dsn, err)
		}
		if u.Host != "srv" {
			t.Errorf("Host = %q, want %q", u.Host, "srv")
		}
		if u.Path != "/SQLEXPRESS" {
			t.Errorf("Path = %q, want %q", u.Path, "/SQLEXPRESS")
		}
		if _, err := msdsn.Parse(dsn); err != nil {
			t.Errorf("msdsn.Parse(%q) failed: %v", dsn, err)
		}
	})

	t.Run("ipv6 unbracketed and bracketed", func(t *testing.T) {
		for _, host := range []string{"::1", "[::1]"} {
			cfg := store.ConnectionConfig{
				Driver:       "mssql",
				Host:         host,
				Port:         1433,
				Username:     "sa",
				Password:     "secret",
				DatabaseName: "master",
			}
			dsn, err := buildMSSQLDSN(cfg, cfg.Host, cfg.Port)
			if err != nil {
				t.Fatalf("host=%q: buildMSSQLDSN failed: %v", host, err)
			}
			u, err := url.Parse(dsn)
			if err != nil {
				t.Fatalf("host=%q: url.Parse(%q) failed: %v", host, dsn, err)
			}
			if u.Host != "[::1]:1433" {
				t.Errorf("host=%q: u.Host = %q, want %q", host, u.Host, "[::1]:1433")
			}
			if _, err := msdsn.Parse(dsn); err != nil {
				t.Errorf("host=%q: msdsn.Parse(%q) failed: %v", host, dsn, err)
			}
		}
	})

	t.Run("explicit port", func(t *testing.T) {
		cfg := store.ConnectionConfig{
			Driver:       "mssql",
			Host:         "db.local",
			Port:         1500,
			Username:     "sa",
			Password:     "secret",
			DatabaseName: "master",
		}
		dsn, err := buildMSSQLDSN(cfg, cfg.Host, cfg.Port)
		if err != nil {
			t.Fatalf("buildMSSQLDSN failed: %v", err)
		}
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatalf("url.Parse(%q) failed: %v", dsn, err)
		}
		if u.Host != "db.local:1500" {
			t.Errorf("u.Host = %q, want %q", u.Host, "db.local:1500")
		}
		if _, err := msdsn.Parse(dsn); err != nil {
			t.Errorf("msdsn.Parse(%q) failed: %v", dsn, err)
		}
	})

	t.Run("named instance via SSH without explicit port errors", func(t *testing.T) {
		cfg := store.ConnectionConfig{
			Driver:       "mssql",
			Host:         `srv\SQLEXPRESS`,
			Port:         0,
			SSHEnabled:   true,
			Username:     "sa",
			Password:     "secret",
			DatabaseName: "master",
		}
		_, err := buildMSSQLDSN(cfg, "127.0.0.1", 54321)
		if err == nil {
			t.Fatal("expected error for named instance via SSH without explicit port, got nil")
		}
	})
}

func TestResolveSSHRemoteTargetOracle(t *testing.T) {
	tests := []struct {
		name     string
		cfg      store.ConnectionConfig
		wantHost string
		wantPort int
	}{
		{
			name:     "oracle URL without port",
			cfg:      store.ConnectionConfig{Driver: "oracle", Host: "oracle://u:p@db.internal/FREEPDB1", Port: 0},
			wantHost: "db.internal",
			wantPort: 1521,
		},
		{
			name:     "oracle host without port",
			cfg:      store.ConnectionConfig{Driver: "oracle", Host: "db.internal", Port: 0},
			wantHost: "db.internal",
			wantPort: 1521,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotHost, gotPort := resolveSSHRemoteTarget(tc.cfg)
			if gotHost != tc.wantHost || gotPort != tc.wantPort {
				t.Errorf("resolveSSHRemoteTarget() = (%q, %d), want (%q, %d)", gotHost, gotPort, tc.wantHost, tc.wantPort)
			}
		})
	}
}

func TestBuildOracleDSN_URLWithSSHAndSSL(t *testing.T) {
	cfg := store.ConnectionConfig{
		Driver:       "oracle",
		Host:         "oracle://hr:secret@db.internal/FREEPDB1",
		Port:         0,
		SSHEnabled:   true,
		SSLMode:      "verify-full",
		SSLCAPath:    "/etc/oracle/wallet",
		DatabaseName: "FREEPDB1",
	}
	dsn, dbName := buildOracleDSN(cfg, "127.0.0.1", 49152)
	if dbName != "FREEPDB1" {
		t.Errorf("dbName = %q, want %q", dbName, "FREEPDB1")
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("url.Parse(%q) failed: %v", dsn, err)
	}
	if u.Host != "127.0.0.1:49152" {
		t.Errorf("u.Host = %q, want %q", u.Host, "127.0.0.1:49152")
	}
	q := u.Query()
	if got := q.Get("SSL"); got != "true" {
		t.Errorf("SSL = %q, want %q", got, "true")
	}
	if got := q.Get("SSL Verify"); got != "true" {
		t.Errorf("SSL Verify = %q, want %q", got, "true")
	}
	if got := q.Get("WALLET"); got != "/etc/oracle/wallet" {
		t.Errorf("WALLET = %q, want %q", got, "/etc/oracle/wallet")
	}

	// Existing query params on URL must not be overwritten.
	cfgExisting := cfg
	cfgExisting.Host = "oracle://hr:secret@db.internal/FREEPDB1?ssl=true&SSL+Verify=false"
	cfgExisting.SSLMode = "verify-full"
	dsn2, _ := buildOracleDSN(cfgExisting, "127.0.0.1", 49152)
	u2, err := url.Parse(dsn2)
	if err != nil {
		t.Fatalf("url.Parse(%q) failed: %v", dsn2, err)
	}
	if got := u2.Query().Get("SSL Verify"); got != "false" {
		t.Errorf("existing SSL Verify overwritten: got %q, want %q", got, "false")
	}
	if u2.Query().Has("SSL") {
		t.Errorf("existing lowercase ssl should not be duplicated with uppercase SSL in %q", dsn2)
	}
}

func TestResolveSSHRemoteTarget_Redis(t *testing.T) {
	tests := []struct {
		name     string
		cfg      store.ConnectionConfig
		wantHost string
		wantPort int
	}{
		{
			name:     "redis host without port",
			cfg:      store.ConnectionConfig{Driver: "redis", Host: "cache.internal", Port: 0},
			wantHost: "cache.internal",
			wantPort: 6379,
		},
		{
			name:     "rediss URL without port",
			cfg:      store.ConnectionConfig{Driver: "redis", Host: "rediss://cache.internal/2", Port: 0},
			wantHost: "cache.internal",
			wantPort: 6379,
		},
		{
			name:     "redis URL with auth without port",
			cfg:      store.ConnectionConfig{Driver: "redis", Host: "redis://:secret@cache.internal/0", Port: 0},
			wantHost: "cache.internal",
			wantPort: 6379,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotHost, gotPort := resolveSSHRemoteTarget(tc.cfg)
			if gotHost != tc.wantHost || gotPort != tc.wantPort {
				t.Errorf("resolveSSHRemoteTarget() = (%q, %d), want (%q, %d)", gotHost, gotPort, tc.wantHost, tc.wantPort)
			}
		})
	}
}
