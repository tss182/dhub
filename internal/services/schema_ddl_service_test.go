package services

import (
	"strings"
	"testing"
)

func TestResolveOracleMetadataObjectType(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"table", "TABLE"},
		{"view", "VIEW"},
		{"mview", "MATERIALIZED_VIEW"},
		{"materialized_view", "MATERIALIZED_VIEW"},
		{"materialized view", "MATERIALIZED_VIEW"},
		{"sequence", "SEQUENCE"},
		{"trigger", "TRIGGER"},
		{"procedure", "PROCEDURE"},
		{"function", "FUNCTION"},
		{"package", "PACKAGE"},
		{"package_body", "PACKAGE_BODY"},
		{"package body", "PACKAGE_BODY"},
		{"type", "TYPE"},
		{"type_body", "TYPE_BODY"},
		{"type body", "TYPE_BODY"},
		{"synonym", "SYNONYM"},
		{"routine", ""},
		{"", ""},
	}

	for _, tc := range tests {
		if got := resolveOracleMetadataObjectType(tc.input); got != tc.want {
			t.Errorf("resolveOracleMetadataObjectType(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestOracleSourceTypeForMetadata(t *testing.T) {
	tests := []struct {
		oraType string
		want    string
	}{
		{"PACKAGE_BODY", "PACKAGE BODY"},
		{"TYPE_BODY", "TYPE BODY"},
		{"FUNCTION", "FUNCTION"},
		{"PROCEDURE", "PROCEDURE"},
		{"PACKAGE", "PACKAGE"},
		{"TYPE", "TYPE"},
		{"TRIGGER", "TRIGGER"},
		{"TABLE", ""},
		{"VIEW", ""},
	}

	for _, tc := range tests {
		if got := oracleSourceTypeForMetadata(tc.oraType); got != tc.want {
			t.Errorf("oracleSourceTypeForMetadata(%q) = %q, want %q", tc.oraType, got, tc.want)
		}
	}
}

func TestBuildOracleMetadataDDLQueryAndSourceFallback(t *testing.T) {
	qWithSchema := buildOracleMetadataDDLQuery("FUNCTION", "HR", "F_ADD")
	if !strings.Contains(qWithSchema, "DBMS_METADATA.SET_TRANSFORM_PARAM") || !strings.Contains(qWithSchema, "'SQLTERMINATOR'") {
		t.Fatalf("expected DBMS_METADATA transform params in query: %s", qWithSchema)
	}
	if !strings.Contains(qWithSchema, `DBMS_METADATA.GET_DDL('FUNCTION', 'F_ADD', 'HR')`) {
		t.Fatalf("expected 3-arg GET_DDL in query: %s", qWithSchema)
	}

	qNoSchema := buildOracleMetadataDDLQuery("PACKAGE", "", "PKG_UTIL")
	if !strings.Contains(qNoSchema, `DBMS_METADATA.GET_DDL('PACKAGE', 'PKG_UTIL')`) {
		t.Fatalf("expected 2-arg GET_DDL in query: %s", qNoSchema)
	}

	allSrc := buildOracleSourceFallbackQuery("PACKAGE BODY", "HR", "PKG_UTIL")
	if !strings.Contains(allSrc, "FROM ALL_SOURCE WHERE OWNER = 'HR' AND NAME = 'PKG_UTIL' AND TYPE = 'PACKAGE BODY'") {
		t.Fatalf("unexpected ALL_SOURCE query: %s", allSrc)
	}

	userSrc := buildOracleSourceFallbackQuery("FUNCTION", "", "F_ADD")
	if !strings.Contains(userSrc, "FROM USER_SOURCE WHERE NAME = 'F_ADD' AND TYPE = 'FUNCTION'") {
		t.Fatalf("unexpected USER_SOURCE query: %s", userSrc)
	}

	formatted := formatOracleSourceLines([]string{"FUNCTION f_add(a NUMBER) RETURN NUMBER IS\n", "BEGIN\n", "  RETURN a + 1;\n", "END;"})
	if !strings.HasPrefix(formatted, "CREATE OR REPLACE FUNCTION f_add") {
		t.Fatalf("expected CREATE OR REPLACE prefix, got: %s", formatted)
	}

	alreadyCreate := formatOracleSourceLines([]string{"CREATE OR REPLACE PROCEDURE p_test AS BEGIN NULL; END;"})
	if strings.HasPrefix(alreadyCreate, "CREATE OR REPLACE CREATE") {
		t.Fatalf("did not expect duplicate CREATE OR REPLACE prefix, got: %s", alreadyCreate)
	}
}
