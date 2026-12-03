package elasticsearch

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"dhub/internal/driver"
)

func TestElasticsearchDriverLifecycleAndQueries(t *testing.T) {
	var lastAuth, lastPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastAuth = r.Header.Get("Authorization")
		lastPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/":
			_, _ = w.Write([]byte(`{"name":"es-node","cluster_name":"test"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/_cat/indices":
			_, _ = w.Write([]byte(`[
				{"index":"articles","docs.count":"120","store.size":"45kb","health":"green","status":"open"},
				{"index":".kibana_1","docs.count":"5","store.size":"10kb","health":"green","status":"open"}
			]`))
		case r.Method == http.MethodGet && r.URL.Path == "/articles/_mapping":
			_, _ = w.Write([]byte(`{
				"articles": {
					"mappings": {
						"properties": {
							"title": {"type": "text"},
							"embedding": {"type": "dense_vector", "dims": 768, "similarity": "cosine"}
						}
					}
				}
			}`))
		case r.Method == http.MethodPost && r.URL.Path == "/articles/_search":
			_, _ = w.Write([]byte(`{
				"hits": {
					"hits": [
						{"_id": "doc-1", "_score": 0.92, "_source": {"title": "Vector DB", "embedding": [0.1, 0.2, 0.3]}}
					]
				}
			}`))
		case r.Method == http.MethodPost && r.URL.Path == "/articles/_count":
			_, _ = w.Write([]byte(`{"count": 120}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	drv, err := NewElasticsearchDriver(srv.URL, "elastic", "changeme", nil)
	if err != nil {
		t.Fatalf("NewElasticsearchDriver: %v", err)
	}
	defer drv.Close()

	ctx := context.Background()
	if err := drv.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if !strings.HasPrefix(lastAuth, "Basic ") {
		t.Fatalf("expected Basic auth header, got %q", lastAuth)
	}

	objs, err := drv.ListObjects(ctx, "default", "default")
	if err != nil || len(objs) != 1 || objs[0].Name != "articles" || objs[0].RowEstimate != 120 {
		t.Fatalf("unexpected ListObjects (system indices should be filtered): %+v, err=%v", objs, err)
	}

	st, err := drv.GetTableStructure(ctx, "default", "default", "articles")
	if err != nil {
		t.Fatalf("GetTableStructure: %v", err)
	}
	foundVec := false
	for _, col := range st.Columns {
		if col.Name == "embedding" && col.DataType == "dense_vector(768, cosine)" && col.RawType == "vector" {
			foundVec = true
		}
	}
	if !foundVec {
		t.Fatalf("expected dense_vector(768, cosine) column, got %+v", st.Columns)
	}

	// Pseudo-SQL SELECT *
	res, err := drv.Execute(ctx, driver.QueryRequest{SQL: `SELECT * FROM articles WHERE title = 'Vector' LIMIT 10`})
	if err != nil || len(res.Rows) != 1 || !res.IsEditable {
		t.Fatalf("unexpected SELECT result: %+v, err=%v", res, err)
	}

	// Kibana HTTP kNN search
	knnRes, err := drv.Execute(ctx, driver.QueryRequest{
		SQL: "POST /articles/_search\n" + `{"knn":{"field":"embedding","query_vector":[0.1,0.2,0.3],"k":5}}`,
	})
	if err != nil || !strings.HasSuffix(lastPath, "/articles/_search") || len(knnRes.Rows) != 1 {
		t.Fatalf("unexpected kNN result: %+v, err=%v", knnRes, err)
	}

	// Pseudo-SQL COUNT
	cntRes, err := drv.Execute(ctx, driver.QueryRequest{SQL: `SELECT COUNT(*) FROM articles`})
	if err != nil || len(cntRes.Rows) != 1 {
		t.Fatalf("Execute COUNT: %+v, err=%v", cntRes, err)
	}
	if got, _ := json.Marshal(cntRes.Rows[0][0]); string(got) != "120" {
		t.Fatalf("expected count 120, got %s", got)
	}
}

func TestElasticsearchAdvancedQueriesAndBulk(t *testing.T) {
	var bulkBody string
	var bulkContentType string
	var lastSearchBody map[string]any
	isOpenSearch := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/":
			if isOpenSearch {
				_, _ = w.Write([]byte(`{"name":"os-node","version":{"number":"2.11.0","distribution":"opensearch"}}`))
			} else {
				_, _ = w.Write([]byte(`{"name":"es-node","version":{"number":"8.12.0"}}`))
			}
		case r.Method == http.MethodGet && r.URL.Path == "/logs-2026.11.23/_mapping":
			_, _ = w.Write([]byte(`{
				"logs-2026.11.23": {
					"mappings": {
						"properties": {
							"status": {"type": "text", "fields": {"keyword": {"type": "keyword"}}},
							"views": {"type": "long"},
							"vec": {"type": "knn_vector", "dimension": 3, "method": {"space_type": "l2"}}
						}
					}
				}
			}`))
		case r.Method == http.MethodPost && r.URL.Path == "/logs-2026.11.23/_search":
			_ = json.NewDecoder(r.Body).Decode(&lastSearchBody)
			if _, hasAggs := lastSearchBody["aggs"]; hasAggs {
				_, _ = w.Write([]byte(`{
					"hits": {"total": {"value": 100}, "hits": []},
					"aggregations": {"by_status": {"buckets": [{"key": "ok", "doc_count": 100}]}}
				}`))
				return
			}
			_, _ = w.Write([]byte(`{
				"hits": {
					"total": {"value": 250, "relation": "eq"},
					"hits": [
						{"_id": "1", "_score": 1.0, "_source": {"status": "ok", "views": 9007199254740993}}
					]
				}
			}`))
		case r.Method == http.MethodPost && r.URL.Path == "/logs-2026.11.23/_bulk":
			bulkContentType = r.Header.Get("Content-Type")
			buf := new(strings.Builder)
			b := make([]byte, 4096)
			for {
				n, err := r.Body.Read(b)
				if n > 0 {
					buf.Write(b[:n])
				}
				if err != nil {
					break
				}
			}
			bulkBody = buf.String()
			_, _ = w.Write([]byte(`{"took":5,"errors":false,"items":[{"index":{"_id":"1","status":201}},{"delete":{"_id":"2","status":200}}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/_plugins/_sql":
			_, _ = w.Write([]byte(`{
				"schema": [{"name": "status", "type": "keyword"}],
				"datarows": [["ok"]]
			}`))
		case r.Method == http.MethodPost && r.URL.Path == "/_query":
			_, _ = w.Write([]byte(`{
				"columns": [{"name": "status", "type": "keyword"}, {"name": "cnt", "type": "long"}],
				"values": [["ok", 42]]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	drv, err := NewElasticsearchDriver(srv.URL, "", "", nil)
	if err != nil {
		t.Fatalf("NewElasticsearchDriver: %v", err)
	}
	defer drv.Close()

	ctx := context.Background()
	ver, err := drv.ServerVersion(ctx)
	if err != nil || !strings.Contains(ver, "8.12.0") {
		t.Fatalf("unexpected ServerVersion: %q, err=%v", ver, err)
	}

	// Dotted index name + complex WHERE + keyword sort fallback + int64 precision + HasMore
	res, err := drv.Execute(ctx, driver.QueryRequest{
		SQL: `SELECT status, views FROM "logs-2026.11.23" WHERE status != 'err' AND views >= 10 ORDER BY status DESC LIMIT 1`,
	})
	if err != nil {
		t.Fatalf("Execute on dotted index failed: %v", err)
	}
	if !res.HasMore {
		t.Fatalf("expected HasMore=true, got HasMore=%v", res.HasMore)
	}
	if len(res.Rows) != 1 || res.Rows[0][1] != "9007199254740993" {
		t.Fatalf("expected int64 precision preserved as string above 2^53-1, got %#v", res.Rows)
	}

	// Aggregations with size: 0 (empty hits.hits) must return tabular aggregation bucket rows
	aggRes, err := drv.Execute(ctx, driver.QueryRequest{
		SQL: "POST /logs-2026.11.23/_search\n" + `{"size":0,"aggs":{"by_status":{"terms":{"field":"status.keyword"}}}}`,
	})
	if err != nil || len(aggRes.Rows) != 1 || len(aggRes.Columns) < 3 {
		t.Fatalf("expected tabular aggregation bucket rows when hits is empty, got %+v, err=%v", aggRes, err)
	}

	// Bulk ApplyChanges with NDJSON
	affected, err := drv.ApplyChanges(ctx, "default", "default", "logs-2026.11.23", []driver.RowChange{
		{Type: "insert", Changes: map[string]any{"_id": "1", "status": "ok"}},
		{Type: "delete", PrimaryKey: map[string]any{"_id": "2"}},
	})
	if err != nil || affected != 2 {
		t.Fatalf("ApplyChanges bulk failed: affected=%d, err=%v", affected, err)
	}
	if bulkContentType != "application/x-ndjson" || !strings.HasSuffix(bulkBody, "\n") {
		t.Fatalf("expected application/x-ndjson with trailing newline, got content-type=%q body=%q", bulkContentType, bulkBody)
	}

	// OpenSearch knn_vector mapping & /_plugins/_sql fallback
	isOpenSearch = true
	drv.distro = ""
	if _, err := drv.ServerVersion(ctx); err != nil {
		t.Fatalf("ServerVersion OpenSearch: %v", err)
	}
	st, err := drv.GetTableStructure(ctx, "default", "default", "logs-2026.11.23")
	if err != nil {
		t.Fatalf("GetTableStructure: %v", err)
	}
	foundKNN := false
	for _, col := range st.Columns {
		if col.Name == "vec" && col.RawType == "vector" && strings.Contains(col.DataType, "(3, l2)") {
			foundKNN = true
		}
	}
	if !foundKNN {
		t.Fatalf("expected OpenSearch knn_vector column, got %+v", st.Columns)
	}
	osSQLRes, err := drv.Execute(ctx, driver.QueryRequest{
		SQL: `SELECT status FROM "logs-2026.11.23" GROUP BY status`,
	})
	if err != nil || len(osSQLRes.Rows) != 1 || osSQLRes.Rows[0][0] != "ok" {
		t.Fatalf("expected OpenSearch /_plugins/_sql fallback to succeed, got %+v, err=%v", osSQLRes, err)
	}

	// ES|QL piped query support (FROM ... | STATS ... | LIMIT ...)
	esqlRes, err := drv.Execute(ctx, driver.QueryRequest{
		SQL: `FROM logs-2026.11.23 | STATS cnt = COUNT(*) BY status | LIMIT 10`,
	})
	if err != nil || len(esqlRes.Columns) != 2 || len(esqlRes.Rows) != 1 || esqlRes.Rows[0][1] != int64(42) {
		t.Fatalf("expected ES|QL query result, got %+v, err=%v", esqlRes, err)
	}
}

func TestElasticsearchDeepPaginationAndAuthModes(t *testing.T) {
	var seenAuth []string
	var seenHost string
	var pitCreated, pitDeleted, searchAfterUsed bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = append(seenAuth, r.Header.Get("Authorization"))
		seenHost = r.Host
		w.Header().Set("Content-Type", "application/json")

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/":
			_, _ = w.Write([]byte(`{"name":"es-node","version":{"number":"8.15.0"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/big_idx/_pit":
			pitCreated = true
			_, _ = w.Write([]byte(`{"id":"pit-123"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/_pit":
			pitDeleted = true
			_, _ = w.Write([]byte(`{"succeeded":true}`))
		case r.Method == http.MethodPost && r.URL.Path == "/_search":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if _, hasSA := body["search_after"]; hasSA {
				searchAfterUsed = true
				_, _ = w.Write([]byte(`{
					"hits":{"hits":[{"_id":"doc-10051","_source":{"title":"Deep Doc"}}]}
				}`))
			} else {
				_, _ = w.Write([]byte(`{
					"hits":{"hits":[{"_id":"doc-step","sort":[10050]}]}
				}`))
			}
		case r.Method == http.MethodGet && r.URL.Path == "/big_idx/_mapping":
			_, _ = w.Write([]byte(`{"big_idx":{"mappings":{"properties":{"title":{"type":"text"}}}}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/_cat/indices":
			_, _ = w.Write([]byte(`[{"index":"big_idx","health":"green","docs.count":"20000"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()

	// 1. API Key auth + Host header override (SSH tunnel)
	apiDrv, err := NewElasticsearchDriver(srv.URL, "__apikey__", "id123:secret456", nil)
	if err != nil {
		t.Fatalf("NewElasticsearchDriver apikey: %v", err)
	}
	apiDrv.SetHostHeader("es.internal.example.com")
	if _, err := apiDrv.Execute(ctx, driver.QueryRequest{SQL: `GET /_cat/indices?format=json`}); err != nil {
		t.Fatalf("cat indices failed: %v", err)
	}
	_ = apiDrv.Close()
	if seenHost != "es.internal.example.com" {
		t.Fatalf("expected Host header override es.internal.example.com, got %q", seenHost)
	}
	if len(seenAuth) == 0 || !strings.HasPrefix(seenAuth[0], "ApiKey ") {
		t.Fatalf("expected ApiKey auth header, got %v", seenAuth)
	}

	// 2. Bearer token auth + Deep Pagination (offset > 10000 via PIT + search_after)
	bearerDrv, err := NewElasticsearchDriver(srv.URL, "__bearer__", "my-jwt-token", nil)
	if err != nil {
		t.Fatalf("NewElasticsearchDriver bearer: %v", err)
	}
	defer bearerDrv.Close()
	res, err := bearerDrv.Execute(ctx, driver.QueryRequest{
		SQL:    `SELECT * FROM big_idx`,
		Offset: 10050,
		Limit:  10,
	})
	if err != nil {
		t.Fatalf("Deep pagination failed: %v", err)
	}
	if !pitCreated || !pitDeleted || !searchAfterUsed {
		t.Fatalf("expected PIT lifecycle + search_after, got pitCreated=%v pitDeleted=%v searchAfterUsed=%v", pitCreated, pitDeleted, searchAfterUsed)
	}
	if len(res.Rows) != 1 || res.Rows[0][0] != "doc-10051" {
		t.Fatalf("unexpected deep pagination result: %+v", res.Rows)
	}
}

func TestElasticsearchUnsafePathRejected(t *testing.T) {
	drv, err := NewElasticsearchDriver("http://127.0.0.1:9200", "", "", nil)
	if err != nil {
		t.Fatalf("NewElasticsearchDriver: %v", err)
	}
	for _, p := range []string{"/../_cluster/health", "/idx/%2e%2e/_search", `/idx\foo`} {
		if _, _, err := drv.doRequest(context.Background(), "GET", p, nil); err == nil {
			t.Errorf("expected doRequest to reject unsafe path %q", p)
		}
	}
}

func TestParseESFieldValuePreservesLargeInt64(t *testing.T) {
	objVal := parseESFieldValue(`{"id":9007199254740993,"nested":{"neg":-9007199254740995}}`)
	objMap, ok := objVal.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any, got %T", objVal)
	}
	if num, ok := objMap["id"].(json.Number); !ok || num.String() != "9007199254740993" {
		t.Fatalf("expected json.Number 9007199254740993, got %T (%v)", objMap["id"], objMap["id"])
	}
	rawObj, err := json.Marshal(objVal)
	if err != nil {
		t.Fatalf("json.Marshal(objVal): %v", err)
	}
	if !strings.Contains(string(rawObj), "9007199254740993") || !strings.Contains(string(rawObj), "-9007199254740995") {
		t.Fatalf("int64 precision lost after marshal: %s", rawObj)
	}

	arrVal := parseESFieldValue(`[9007199254740993, 42]`)
	arrSlice, ok := arrVal.([]any)
	if !ok || len(arrSlice) != 2 {
		t.Fatalf("expected []any of len 2, got %T (%v)", arrVal, arrVal)
	}
	if num, ok := arrSlice[0].(json.Number); !ok || num.String() != "9007199254740993" {
		t.Fatalf("expected json.Number 9007199254740993, got %T (%v)", arrSlice[0], arrSlice[0])
	}

	// Trailing garbage should not be parsed as JSON
	trailing := `{"a":1} trailing`
	if got := parseESFieldValue(trailing); got != trailing {
		t.Fatalf("expected trailing garbage string to remain string, got %T (%v)", got, got)
	}
}

func TestElasticsearchApplyChangesMissingDocErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/items/_update/missing-update":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"type":"document_missing_exception","reason":"[missing-update]: document missing"}}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/items/_doc/missing-delete-404":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"_index":"items","_id":"missing-delete-404","result":"not_found"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/items/_doc/missing-delete-200":
			_, _ = w.Write([]byte(`{"_index":"items","_id":"missing-delete-200","result":"not_found"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/items/_bulk":
			// Elasticsearch returns errors:false when a bulk delete hits a missing doc (status 404, result not_found)
			_, _ = w.Write([]byte(`{
				"took": 4,
				"errors": false,
				"items": [
					{"index": {"_id": "1", "status": 201, "result": "created"}},
					{"delete": {"_id": "missing-bulk", "status": 404, "result": "not_found"}}
				]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	drv, err := NewElasticsearchDriver(srv.URL, "", "", nil)
	if err != nil {
		t.Fatalf("NewElasticsearchDriver: %v", err)
	}
	defer drv.Close()
	ctx := context.Background()

	// Single-doc update 404
	if affected, err := drv.ApplyChanges(ctx, "default", "default", "items", []driver.RowChange{
		{Type: "update", PrimaryKey: map[string]any{"_id": "missing-update"}, Changes: map[string]any{"name": "x"}},
	}); err == nil || affected != 0 {
		t.Fatalf("expected error on missing single-doc update, got affected=%d err=%v", affected, err)
	}

	// Single-doc delete 404
	if affected, err := drv.ApplyChanges(ctx, "default", "default", "items", []driver.RowChange{
		{Type: "delete", PrimaryKey: map[string]any{"_id": "missing-delete-404"}},
	}); err == nil || affected != 0 {
		t.Fatalf("expected error on missing single-doc delete (404), got affected=%d err=%v", affected, err)
	}

	// Single-doc delete 200 with result=not_found
	if affected, err := drv.ApplyChanges(ctx, "default", "default", "items", []driver.RowChange{
		{Type: "delete", PrimaryKey: map[string]any{"_id": "missing-delete-200"}},
	}); err == nil || affected != 0 {
		t.Fatalf("expected error on missing single-doc delete (result=not_found), got affected=%d err=%v", affected, err)
	}

	// Bulk delete 404 with errors:false
	affected, err := drv.ApplyChanges(ctx, "default", "default", "items", []driver.RowChange{
		{Type: "insert", Changes: map[string]any{"_id": "1", "name": "ok"}},
		{Type: "delete", PrimaryKey: map[string]any{"_id": "missing-bulk"}},
	})
	if err == nil || affected != 1 {
		t.Fatalf("expected bulk error with affected=1 on missing doc delete, got affected=%d err=%v", affected, err)
	}

	// Bulk delete with empty _id must error rather than silently skip
	if _, err := drv.ApplyChanges(ctx, "default", "default", "items", []driver.RowChange{
		{Type: "insert", Changes: map[string]any{"_id": "1", "name": "ok"}},
		{Type: "delete", PrimaryKey: map[string]any{}},
	}); err == nil {
		t.Fatalf("expected error on bulk delete with empty _id")
	}
}

func TestElasticsearchStreamQueryPITAndScrollFallback(t *testing.T) {
	// 1. Elasticsearch PIT + search_after streaming
	var pitCreated, pitDeleted bool
	var searchBodies []map[string]any

	esSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/events/_pit":
			if r.URL.Query().Get("keep_alive") != "2m" {
				t.Errorf("expected keep_alive=2m, got %q", r.URL.RawQuery)
			}
			pitCreated = true
			_, _ = w.Write([]byte(`{"id":"pit-stream-1"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/_pit":
			pitDeleted = true
			_, _ = w.Write([]byte(`{"succeeded":true}`))
		case r.Method == http.MethodPost && r.URL.Path == "/_search":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			searchBodies = append(searchBodies, body)
			if _, hasSA := body["search_after"]; !hasSA {
				// Return full batch? No, let's test Limit=2 or full page; wait: defaultStreamBatchSize is 1000,
				// so let's verify search_after is used when 1000 hits are returned OR let's return 1000 hits on page 1 and 1 hit on page 2.
				hits := make([]map[string]any, 1000)
				for i := range hits {
					hits[i] = map[string]any{
						"_id":     "id-" + string(rune('a'+i%26)),
						"sort":    []any{i + 1},
						"_source": map[string]any{"msg": "p1"},
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"hits": map[string]any{"hits": hits},
				})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"hits": map[string]any{
						"hits": []map[string]any{
							{"_id": "id-last", "sort": []any{1001}, "_source": map[string]any{"msg": "p2"}},
						},
					},
				})
			}
		case r.Method == http.MethodGet && r.URL.Path == "/events/_mapping":
			_, _ = w.Write([]byte(`{"events":{"mappings":{"properties":{"msg":{"type":"text"}}}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer esSrv.Close()

	esDrv, err := NewElasticsearchDriver(esSrv.URL, "", "", nil)
	if err != nil {
		t.Fatalf("NewElasticsearchDriver: %v", err)
	}
	defer esDrv.Close()

	var streamedCount int
	var lastRowMsg any
	err = esDrv.StreamQuery(context.Background(), driver.QueryRequest{
		SQL: `SELECT msg FROM events`,
	}, func(cols []driver.ColumnMeta, row []any) error {
		streamedCount++
		lastRowMsg = row[0]
		return nil
	})
	if err != nil {
		t.Fatalf("StreamQuery PIT failed: %v", err)
	}
	if !pitCreated || !pitDeleted {
		t.Fatalf("expected PIT create and delete, got pitCreated=%v pitDeleted=%v", pitCreated, pitDeleted)
	}
	if len(searchBodies) != 2 {
		t.Fatalf("expected 2 PIT search pages, got %d", len(searchBodies))
	}
	if _, hasSA := searchBodies[1]["search_after"]; !hasSA {
		t.Fatalf("expected second page to use search_after, got %+v", searchBodies[1])
	}
	if streamedCount != 1001 || lastRowMsg != "p2" {
		t.Fatalf("expected 1001 streamed rows ending with p2, got count=%d last=%v", streamedCount, lastRowMsg)
	}

	// 2. Scroll fallback when PIT is unsupported (404 / OpenSearch)
	var scrollInit, scrollNext, scrollDeleted bool
	scrollSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/legacy/_pit":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no handler found for uri [/legacy/_pit]"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/legacy/_search":
			if r.URL.Query().Get("scroll") != "2m" {
				t.Errorf("expected scroll=2m, got %q", r.URL.RawQuery)
			}
			scrollInit = true
			hits := make([]map[string]any, 1000)
			for i := range hits {
				hits[i] = map[string]any{"_id": "s1", "_source": map[string]any{"v": i}}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"_scroll_id": "scroll-abc",
				"hits":       map[string]any{"hits": hits},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/_search/scroll":
			scrollNext = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"_scroll_id": "scroll-abc",
				"hits": map[string]any{
					"hits": []map[string]any{{"_id": "s2", "_source": map[string]any{"v": 9999}}},
				},
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/_search/scroll":
			scrollDeleted = true
			_, _ = w.Write([]byte(`{"succeeded":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer scrollSrv.Close()

	scrollDrv, err := NewElasticsearchDriver(scrollSrv.URL, "", "", nil)
	if err != nil {
		t.Fatalf("NewElasticsearchDriver scroll: %v", err)
	}
	defer scrollDrv.Close()

	scrollCount := 0
	err = scrollDrv.StreamQuery(context.Background(), driver.QueryRequest{
		SQL: `SELECT v FROM legacy`,
	}, func(cols []driver.ColumnMeta, row []any) error {
		scrollCount++
		return nil
	})
	if err != nil {
		t.Fatalf("StreamQuery scroll fallback failed: %v", err)
	}
	if !scrollInit || !scrollNext || !scrollDeleted {
		t.Fatalf("expected scroll lifecycle, got init=%v next=%v deleted=%v", scrollInit, scrollNext, scrollDeleted)
	}
	if scrollCount != 1001 {
		t.Fatalf("expected 1001 streamed rows via scroll, got %d", scrollCount)
	}
}

func TestElasticsearchWhereKeywordSubfieldRewrite(t *testing.T) {
	var capturedBodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/orders/_mapping":
			_, _ = w.Write([]byte(`{
				"orders": {
					"mappings": {
						"properties": {
							"status": {"type": "text", "fields": {"keyword": {"type": "keyword"}}},
							"title": {"type": "text"},
							"region": {"type": "keyword"}
						}
					}
				}
			}`))
		case r.Method == http.MethodPost && r.URL.Path == "/orders/_search":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			capturedBodies = append(capturedBodies, body)
			_, _ = w.Write([]byte(`{"hits":{"hits":[]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	drv, err := NewElasticsearchDriver(srv.URL, "", "", nil)
	if err != nil {
		t.Fatalf("NewElasticsearchDriver: %v", err)
	}
	defer drv.Close()

	ctx := context.Background()
	queries := []string{
		`SELECT * FROM orders WHERE status = 'shipped'`,
		`SELECT * FROM orders WHERE status != 'cancelled'`,
		`SELECT * FROM orders WHERE status IN ('pending', 'shipped')`,
		`SELECT * FROM orders WHERE status.keyword = 'shipped' AND title = 'hello' AND region = 'us-east'`,
	}
	for _, q := range queries {
		if _, err := drv.Execute(ctx, driver.QueryRequest{SQL: q}); err != nil {
			t.Fatalf("Execute(%q) failed: %v", q, err)
		}
	}

	if len(capturedBodies) != 4 {
		t.Fatalf("expected 4 search requests, got %d", len(capturedBodies))
	}

	raw0, _ := json.Marshal(capturedBodies[0]["query"])
	if !strings.Contains(string(raw0), `"status.keyword":"shipped"`) {
		t.Fatalf("expected = to rewrite status to status.keyword, got %s", raw0)
	}

	raw1, _ := json.Marshal(capturedBodies[1]["query"])
	if !strings.Contains(string(raw1), `"must_not":[{"match":{"status.keyword":"cancelled"}}]`) {
		t.Fatalf("expected != to rewrite status to status.keyword, got %s", raw1)
	}

	raw2, _ := json.Marshal(capturedBodies[2]["query"])
	if !strings.Contains(string(raw2), `"status.keyword":"pending"`) || !strings.Contains(string(raw2), `"status.keyword":"shipped"`) {
		t.Fatalf("expected IN to rewrite status to status.keyword, got %s", raw2)
	}

	raw3, _ := json.Marshal(capturedBodies[3]["query"])
	if strings.Contains(string(raw3), `"status.keyword.keyword"`) {
		t.Fatalf("must not double-append .keyword: %s", raw3)
	}
	if !strings.Contains(string(raw3), `"title":"hello"`) || !strings.Contains(string(raw3), `"region":"us-east"`) {
		t.Fatalf("expected text-without-keyword and keyword fields to remain unchanged, got %s", raw3)
	}
}

func TestElasticsearchMultiIndexConcreteIndexAndApplyChanges(t *testing.T) {
	var updatePath string
	var updateBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/logs-alias/_search":
			_, _ = w.Write([]byte(`{
				"hits": {
					"hits": [
						{"_index": "logs-2026.01", "_id": "d1", "_source": {"msg": "a"}},
						{"_index": "logs-2026.02", "_id": "d2", "_source": {"msg": "b"}}
					]
				}
			}`))
		case r.Method == http.MethodPost && r.URL.Path == "/logs-2026.02/_update/d2":
			updatePath = r.URL.Path
			_ = json.NewDecoder(r.Body).Decode(&updateBody)
			_, _ = w.Write([]byte(`{"_index":"logs-2026.02","_id":"d2","result":"updated"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	drv, err := NewElasticsearchDriver(srv.URL, "", "", nil)
	if err != nil {
		t.Fatalf("NewElasticsearchDriver: %v", err)
	}
	defer drv.Close()

	ctx := context.Background()
	res, err := drv.Execute(ctx, driver.QueryRequest{SQL: `SELECT * FROM "logs-alias"`})
	if err != nil {
		t.Fatalf("Execute alias query failed: %v", err)
	}
	if len(res.Columns) < 2 || res.Columns[0].Name != "_id" || res.Columns[1].Name != "_index" {
		t.Fatalf("expected _index column for multi-index/alias hits, got %+v", res.Columns)
	}
	if res.Rows[0][1] != "logs-2026.01" || res.Rows[1][1] != "logs-2026.02" {
		t.Fatalf("unexpected _index row values: %+v", res.Rows)
	}

	affected, err := drv.ApplyChanges(ctx, "default", "default", "logs-alias", []driver.RowChange{
		{
			Type:       "update",
			PrimaryKey: map[string]any{"_id": "d2", "_index": "logs-2026.02"},
			Changes:    map[string]any{"_index": "logs-2026.02", "msg": "updated"},
		},
	})
	if err != nil || affected != 1 {
		t.Fatalf("ApplyChanges failed: affected=%d err=%v", affected, err)
	}
	if updatePath != "/logs-2026.02/_update/d2" {
		t.Fatalf("expected ApplyChanges to target concrete index, got path %q", updatePath)
	}
	if docMap, _ := updateBody["doc"].(map[string]any); docMap["_index"] != nil {
		t.Fatalf("expected _index to be excluded from _source doc, got %+v", docMap)
	}
}

func TestPing_RejectsHTMLAndRedirectAndNonESJSON(t *testing.T) {
	t.Run("rejects HTML 200", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><body>hello</body></html>`))
		}))
		defer srv.Close()

		drv, err := NewElasticsearchDriver(srv.URL, "", "", nil)
		if err != nil {
			t.Fatalf("NewElasticsearchDriver: %v", err)
		}
		defer drv.Close()

		if err := drv.Ping(context.Background()); err == nil {
			t.Fatal("expected Ping to reject HTML 200 response")
		}
	})

	t.Run("rejects 3xx redirect with Location", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://es.example.com:9200/", http.StatusMovedPermanently)
		}))
		defer srv.Close()

		drv, err := NewElasticsearchDriver(srv.URL, "", "", nil)
		if err != nil {
			t.Fatalf("NewElasticsearchDriver: %v", err)
		}
		defer drv.Close()

		err = drv.Ping(context.Background())
		if err == nil {
			t.Fatal("expected Ping to reject 301 redirect")
		}
		if !strings.Contains(err.Error(), "301") || !strings.Contains(err.Error(), "https://es.example.com:9200/") {
			t.Fatalf("expected redirect error to include status 301 and Location, got: %v", err)
		}
	})

	t.Run("rejects non-Elasticsearch JSON", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"hello":"world"}`))
		}))
		defer srv.Close()

		drv, err := NewElasticsearchDriver(srv.URL, "", "", nil)
		if err != nil {
			t.Fatalf("NewElasticsearchDriver: %v", err)
		}
		defer drv.Close()

		if err := drv.Ping(context.Background()); err == nil {
			t.Fatal("expected Ping to reject non-Elasticsearch JSON response")
		}
	})
}

func TestDoRequest_PlainHTTPToHTTPSHint(t *testing.T) {
	t.Run("TLS server returning 400 HTTP-to-HTTPS", func(t *testing.T) {
		tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"cluster_name":"es","version":{"number":"8.15.0"}}`))
		}))
		defer tlsSrv.Close()

		plainURL := strings.Replace(tlsSrv.URL, "https://", "http://", 1)
		drv, err := NewElasticsearchDriver(plainURL, "", "", nil)
		if err != nil {
			t.Fatalf("NewElasticsearchDriver: %v", err)
		}
		defer drv.Close()

		err = drv.Ping(context.Background())
		if err == nil {
			t.Fatal("expected Ping over http:// to TLS server to fail")
		}
		if !strings.Contains(err.Error(), "Elasticsearch 8+ enables HTTPS by default on port 9200") {
			t.Fatalf("expected HTTPS hint in error, got: %v", err)
		}
	})

	t.Run("EOF on http://", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("net.Listen: %v", err)
		}
		defer ln.Close()
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				_ = conn.Close()
			}
		}()

		drv, err := NewElasticsearchDriver("http://"+ln.Addr().String(), "", "", nil)
		if err != nil {
			t.Fatalf("NewElasticsearchDriver: %v", err)
		}
		defer drv.Close()

		err = drv.Ping(context.Background())
		if err == nil {
			t.Fatal("expected Ping over http:// to closed connection to fail")
		}
		if !strings.Contains(err.Error(), "Elasticsearch 8+ enables HTTPS by default on port 9200") {
			t.Fatalf("expected HTTPS hint in error, got: %v", err)
		}
	})
}

