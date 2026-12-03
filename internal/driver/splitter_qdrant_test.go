package driver

import (
	"strings"
	"testing"
)

func TestQdrantReadOnlyFragmentBypassAndSplitter(t *testing.T) {
	blocked := []string{
		"POST /collections/prod/points/delete#/points\n{\"filter\":{}}",
		"POST /locks#/_search\n{\"write\":true}",
		"POST /collections/aliases#/_count\n{\"actions\":[]}",
		"DELETE /collections/prod",
		"// leading comment\nDELETE /collections/prod",
	}
	for _, cmd := range blocked {
		if IsReadOnlySafeQuery(cmd) {
			t.Fatalf("expected command to be blocked in read-only mode: %q", cmd)
		}
	}

	allowed := []string{
		"POST /collections/docs/points/scroll/\n{\"limit\":10}",
		"// comment\nPOST /collections/docs/points/count\n{\"exact\":true}",
		"GET /snapshots",
	}
	for _, cmd := range allowed {
		if !IsReadOnlySafeQuery(cmd) {
			t.Fatalf("expected command to be allowed in read-only mode: %q", cmd)
		}
	}

	script := "POST /collections/docs/points/count\n{\"exact\":true}\n-- Don't break on { apostrophes\nPOST /collections/docs/points/search\n{\"vector\":[0.1,0.2],\"limit\":5}"
	stmts := SplitHTTPOrSQLStatements(script)
	if len(stmts) != 2 {
		t.Fatalf("expected 2 statements, got %d: %#v", len(stmts), stmts)
	}
	if strings.Contains(stmts[0], "-- Don't") {
		t.Fatalf("trailing comment leaked into preceding REST JSON body: %q", stmts[0])
	}
}

func TestSplitHTTPOrSQLStatements_JSONBodyWithGETAndSELECT(t *testing.T) {
	script := strings.Join([]string{
		"POST /_search",
		"{",
		`  "query": {`,
		`    "match": {`,
		`      "text": "`,
		`SELECT * FROM docs`,
		`GET /collections/docs`,
		`"`,
		`    }`,
		`  }`,
		"}",
		"GET /collections",
	}, "\n")

	stmts := SplitHTTPOrSQLStatements(script)
	if len(stmts) != 2 {
		t.Fatalf("expected 2 statements, got %d: %#v", len(stmts), stmts)
	}
	if !strings.Contains(stmts[0], "SELECT * FROM docs") || !strings.Contains(stmts[0], "GET /collections/docs") {
		t.Fatalf("expected multiline JSON body to remain intact in first statement: %q", stmts[0])
	}
	if stmts[1] != "GET /collections" {
		t.Fatalf("expected second statement to be GET /collections, got %q", stmts[1])
	}

	// Apostrophe in REST URL should not break JSON body brace/quote tracking
	scriptWithApostrophe := strings.Join([]string{
		"GET /search?q=O'Reilly",
		"POST /_search",
		"{",
		`  "query": "`,
		`SELECT * FROM logs`,
		`"`,
		"}",
	}, "\n")
	stmts2 := SplitHTTPOrSQLStatements(scriptWithApostrophe)
	if len(stmts2) != 2 {
		t.Fatalf("expected 2 statements with apostrophe in URL, got %d: %#v", len(stmts2), stmts2)
	}
	if !strings.Contains(stmts2[1], "SELECT * FROM logs") {
		t.Fatalf("expected JSON body to remain intact after REST URL with apostrophe: %q", stmts2[1])
	}
}
