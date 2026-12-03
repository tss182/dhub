package manager

import (
	"strings"
	"testing"

	"dhub/internal/store"
	"go.mongodb.org/mongo-driver/x/mongo/driver/connstring"
)

func TestResolveSSHRemoteTargetMongoDB(t *testing.T) {
	cfg := store.ConnectionConfig{
		Driver: "mongodb",
		Host:   "mongo-internal.corp",
	}
	h, p := resolveSSHRemoteTarget(cfg)
	if h != "mongo-internal.corp" || p != 27017 {
		t.Fatalf("expected mongo-internal.corp:27017, got %s:%d", h, p)
	}

	cfgURI := store.ConnectionConfig{
		Driver: "mongodb",
		Host:   "mongodb://user:pass@db.internal:27018/analytics?replicaSet=rs0",
	}
	h2, p2 := resolveSSHRemoteTarget(cfgURI)
	if h2 != "db.internal" || p2 != 27018 {
		t.Fatalf("expected db.internal:27018, got %s:%d", h2, p2)
	}

	cfgMulti := store.ConnectionConfig{
		Driver: "mongodb",
		Host:   "mongodb://user:pass@node1.internal:27019,node2.internal:27020/analytics?replicaSet=rs0",
	}
	h3, p3 := resolveSSHRemoteTarget(cfgMulti)
	if h3 != "node1.internal" || p3 != 27019 {
		t.Fatalf("expected node1.internal:27019, got %s:%d", h3, p3)
	}

	cfgMultiNoPort := store.ConnectionConfig{
		Driver: "mongodb",
		Host:   "mongodb://node1.internal,node2.internal/analytics",
	}
	h4, p4 := resolveSSHRemoteTarget(cfgMultiNoPort)
	if h4 != "node1.internal" || p4 != 27017 {
		t.Fatalf("expected node1.internal:27017, got %s:%d", h4, p4)
	}
}

func TestBuildMongoConnectionSpec_X509WithoutUsername(t *testing.T) {
	cfg := store.ConnectionConfig{
		Driver:       "mongodb",
		Host:         "mongo.internal",
		Port:         27017,
		DatabaseName: "app",
		Username:     "",
		Password:     "should-not-appear",
		OptionsJSON:  `{"authMechanism":"MONGODB-X509","authSource":"admin"}`,
	}
	finalURI, clientOpts, err := buildMongoConnectionSpec(cfg, "mongo.internal", 27017)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(finalURI, "should-not-appear") {
		t.Fatalf("X509 URI must not contain password: %s", finalURI)
	}
	if clientOpts.Auth == nil {
		t.Fatal("expected clientOpts.Auth to be set for MONGODB-X509")
	}
	if clientOpts.Auth.AuthMechanism != "MONGODB-X509" {
		t.Fatalf("expected AuthMechanism=MONGODB-X509, got %q", clientOpts.Auth.AuthMechanism)
	}
	if clientOpts.Auth.AuthSource != "$external" {
		t.Fatalf("expected AuthSource=$external, got %q", clientOpts.Auth.AuthSource)
	}
	if clientOpts.Auth.Username != "" || clientOpts.Auth.Password != "" {
		t.Fatalf("expected empty username/password, got user=%q pass=%q", clientOpts.Auth.Username, clientOpts.Auth.Password)
	}
	cs, err := connstring.ParseAndValidate(finalURI)
	if err != nil {
		t.Fatalf("generated URI invalid: %v (%s)", err, finalURI)
	}
	if cs.AuthSource != "$external" || cs.AuthMechanism != "MONGODB-X509" {
		t.Fatalf("unexpected parsed URI auth: mech=%q src=%q", cs.AuthMechanism, cs.AuthSource)
	}
}

func TestBuildMongoConnectionSpec_PLAINDefaultsExternal(t *testing.T) {
	cfg := store.ConnectionConfig{
		Driver:       "mongodb",
		Host:         "ldap-mongo.internal",
		Port:         27017,
		DatabaseName: "app",
		Username:     "ldapuser",
		Password:     "ldappass",
		OptionsJSON:  `{"authMechanism":"PLAIN"}`,
	}
	finalURI, _, err := buildMongoConnectionSpec(cfg, "ldap-mongo.internal", 27017)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	cs, err := connstring.ParseAndValidate(finalURI)
	if err != nil {
		t.Fatalf("generated URI invalid: %v (%s)", err, finalURI)
	}
	if cs.AuthMechanism != "PLAIN" {
		t.Fatalf("expected AuthMechanism=PLAIN, got %q", cs.AuthMechanism)
	}
	if cs.AuthSource != "$external" {
		t.Fatalf("expected AuthSource=$external, got %q", cs.AuthSource)
	}
}

func TestBuildMongoConnectionSpec_PreservesURIOptions(t *testing.T) {
	cfg := store.ConnectionConfig{
		Driver:      "mongodb",
		Host:        "mongodb://u:p@cluster.example.net:27017/mydb?authSource=%24external&readPreference=secondary&replicaSet=rsProd",
		OptionsJSON: `{"authSource":"admin","readPreference":"primaryPreferred","replicaSet":"rsUI"}`,
	}
	finalURI, clientOpts, err := buildMongoConnectionSpec(cfg, "", 0)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	cs, err := connstring.ParseAndValidate(finalURI)
	if err != nil {
		t.Fatalf("generated URI invalid: %v (%s)", err, finalURI)
	}
	if cs.AuthSource != "$external" {
		t.Fatalf("expected URI authSource=$external to be preserved, got %q", cs.AuthSource)
	}
	if cs.ReplicaSet != "rsProd" {
		t.Fatalf("expected URI replicaSet=rsProd to be preserved, got %q", cs.ReplicaSet)
	}
	if cs.ReadPreference != "secondary" {
		t.Fatalf("expected URI readPreference=secondary to be preserved, got %q", cs.ReadPreference)
	}
	if clientOpts.ReadPreference != nil {
		t.Fatalf("expected clientOpts.ReadPreference to remain nil so URI readPreference is not overridden, got %v", clientOpts.ReadPreference)
	}
}

func TestBuildMongoConnectionSpec_MultiHostSSHRewriteAndDirect(t *testing.T) {
	cfg := store.ConnectionConfig{
		Driver:     "mongodb",
		Host:       "mongodb://u:p@node1.internal:27017,node2.internal:27018/app?replicaSet=rs0",
		SSHEnabled: true,
	}
	finalURI, clientOpts, err := buildMongoConnectionSpec(cfg, "127.0.0.1", 54321)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	cs, err := connstring.ParseAndValidate(finalURI)
	if err != nil {
		t.Fatalf("generated URI invalid: %v (%s)", err, finalURI)
	}
	if len(cs.Hosts) != 1 || cs.Hosts[0] != "127.0.0.1:54321" {
		t.Fatalf("expected rewritten host [127.0.0.1:54321], got %v", cs.Hosts)
	}
	if !cs.DirectConnection {
		t.Fatalf("expected directConnection=true in URI")
	}
	if clientOpts.Direct == nil || !*clientOpts.Direct {
		t.Fatalf("expected clientOpts.Direct == true")
	}

	// Explicit directConnection=false in OptionsJSON should not be overridden
	cfgNoDirect := cfg
	cfgNoDirect.OptionsJSON = `{"directConnection":false}`
	finalURI2, clientOpts2, err := buildMongoConnectionSpec(cfgNoDirect, "127.0.0.1", 54321)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	cs2, err := connstring.ParseAndValidate(finalURI2)
	if err != nil {
		t.Fatalf("generated URI invalid: %v", err)
	}
	if cs2.DirectConnection {
		t.Fatalf("expected directConnection=false to be respected")
	}
	if clientOpts2.Direct != nil && *clientOpts2.Direct {
		t.Fatalf("expected clientOpts.Direct not to be forced true")
	}

	// SRV URI over SSH should fail clearly
	cfgSRV := store.ConnectionConfig{
		Driver:     "mongodb",
		Host:       "mongodb+srv://u:p@cluster.mongodb.net/app",
		SSHEnabled: true,
	}
	if _, _, err := buildMongoConnectionSpec(cfgSRV, "127.0.0.1", 54321); err == nil {
		t.Fatal("expected error for mongodb+srv:// with SSH tunnel")
	}
}

func TestBuildMongoConnectionSpec_RedactsPasswordOnInvalidURI(t *testing.T) {
	cfg := store.ConnectionConfig{
		Driver: "mongodb",
		Host:   "mongodb://alice:SuperSecret123@host1:badport/db",
	}
	_, _, err := buildMongoConnectionSpec(cfg, "", 0)
	if err == nil {
		t.Fatal("expected error for malformed MongoDB URI")
	}
	if strings.Contains(err.Error(), "SuperSecret123") {
		t.Fatalf("error leaked raw password: %v", err)
	}

	// X509 URI with password must also never leak the password.
	cfgX509 := store.ConnectionConfig{
		Driver: "mongodb",
		Host:   "mongodb://alice:SuperSecret123@host1:27017/db?authMechanism=MONGODB-X509",
	}
	_, _, errX509 := buildMongoConnectionSpec(cfgX509, "", 0)
	if errX509 == nil {
		t.Fatal("expected error for X509 URI with password")
	}
	if strings.Contains(errX509.Error(), "SuperSecret123") {
		t.Fatalf("error leaked raw password: %v", errX509)
	}

	// Verify redactMongoURI masks passwords in both mongodb:// and mongodb+srv:// error strings.
	redacted := redactMongoURI(`parse "mongodb://alice:SuperSecret123@host1:27017/db" and "mongodb+srv://bob:OtherSecret@cluster.net/app": failed`)
	if strings.Contains(redacted, "SuperSecret123") || strings.Contains(redacted, "OtherSecret") {
		t.Fatalf("redactMongoURI leaked secret: %s", redacted)
	}
	if !strings.Contains(redacted, "mongodb://alice:***@host1:27017/db") || !strings.Contains(redacted, "mongodb+srv://bob:***@cluster.net/app") {
		t.Fatalf("unexpected redacted output: %s", redacted)
	}
}
