 package elasticsearch

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"dhub/internal/driver"
)

// ElasticsearchDriver implements driver.DatabaseDriver over Elasticsearch/OpenSearch's HTTP REST API.
type ElasticsearchDriver struct {
	baseURL    string
	username   string
	password   string
	hostHeader string
	readOnly   bool
	client     *http.Client

	mu                 sync.Mutex
	distro             string // "elasticsearch" | "opensearch"
	version            string
	keywordSubfieldMap map[string]map[string]bool // index -> field -> has .keyword subfield
}

// SetHostHeader overrides the HTTP Host header (used when connecting through an SSH local port forward).
func (e *ElasticsearchDriver) SetHostHeader(host string) {
	e.mu.Lock()
	e.hostHeader = strings.TrimSpace(host)
	e.mu.Unlock()
}

// SetReadOnly marks the driver as read-only, blocking write operations at the driver layer.
func (e *ElasticsearchDriver) SetReadOnly(ro bool) {
	e.mu.Lock()
	e.readOnly = ro
	e.mu.Unlock()
}

// NewElasticsearchDriver creates an Elasticsearch driver targeting baseURL (e.g. http://127.0.0.1:9200).
func NewElasticsearchDriver(baseURL, username, password string, tlsCfg *tls.Config) (*ElasticsearchDriver, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return nil, fmt.Errorf("elasticsearch base URL cannot be empty")
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext
	transport.TLSHandshakeTimeout = 15 * time.Second
	if tlsCfg != nil {
		transport.TLSClientConfig = tlsCfg
	}

	return &ElasticsearchDriver{
		baseURL:  baseURL,
		username: username,
		password: password,
		client: &http.Client{
			// Rely on request context deadlines instead of a hardcoded 30s timeout
			// so long exports, _reindex, _delete_by_query, and heavy aggregations can complete.
			Transport: transport,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				// Prevent leaking Authorization/ApiKey across origins or downgrading HTTPS -> HTTP.
				return http.ErrUseLastResponse
			},
		},
		keywordSubfieldMap: make(map[string]map[string]bool),
	}, nil
}

func isNDJSONPath(path string) bool {
	cleanPath := strings.SplitN(path, "?", 2)[0]
	cleanPath = strings.TrimRight(strings.ToLower(cleanPath), "/")
	return cleanPath == "/_bulk" ||
		cleanPath == "/_msearch" ||
		strings.HasSuffix(cleanPath, "/_bulk") ||
		strings.HasSuffix(cleanPath, "/_msearch")
}

func decodeJSONUseNumber(data []byte, target any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return dec.Decode(target)
}

func hasUnsafeESPath(rawPath string) bool {
	if strings.Contains(rawPath, "\\") {
		return true
	}
	clean := strings.SplitN(strings.SplitN(rawPath, "?", 2)[0], "#", 2)[0]
	for _, seg := range strings.Split(strings.Trim(clean, "/"), "/") {
		if seg == "." || seg == ".." {
			return true
		}
		if unesc, err := url.PathUnescape(seg); err == nil && (unesc == "." || unesc == ".." || strings.Contains(unesc, "\\")) {
			return true
		}
	}
	return false
}

const esPlainHTTPToHTTPSHint = "(hint: Elasticsearch 8+ enables HTTPS by default on port 9200; enable SSL/TLS in the SSL tab or use https://)"

func (e *ElasticsearchDriver) doRequest(ctx context.Context, method, path string, body any) ([]byte, int, error) {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if hasUnsafeESPath(path) {
		return nil, 0, fmt.Errorf("unsafe elasticsearch request path %q", path)
	}
	ndjson := isNDJSONPath(path)

	var bodyReader io.Reader
	if body != nil {
		switch b := body.(type) {
		case []byte:
			if ndjson && len(b) > 0 && b[len(b)-1] != '\n' {
				b = append(append([]byte(nil), b...), '\n')
			}
			bodyReader = bytes.NewReader(b)
		case string:
			if ndjson && b != "" && !strings.HasSuffix(b, "\n") {
				b += "\n"
			}
			bodyReader = strings.NewReader(b)
		default:
			raw, err := json.Marshal(b)
			if err != nil {
				return nil, 0, fmt.Errorf("marshal request body: %w", err)
			}
			if ndjson && len(raw) > 0 && raw[len(raw)-1] != '\n' {
				raw = append(raw, '\n')
			}
			bodyReader = bytes.NewReader(raw)
		}
	}

	req, err := http.NewRequestWithContext(ctx, method, e.baseURL+path, bodyReader)
	if err != nil {
		return nil, 0, err
	}
	e.mu.Lock()
	hostHeader := e.hostHeader
	e.mu.Unlock()
	if hostHeader != "" {
		req.Host = hostHeader
	}
	if body != nil {
		if ndjson {
			req.Header.Set("Content-Type", "application/x-ndjson")
		} else {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	uTrim := strings.TrimSpace(e.username)
	pTrim := strings.TrimSpace(e.password)
	switch {
	case strings.EqualFold(uTrim, "__apikey__"):
		if pTrim != "" {
			if strings.HasPrefix(pTrim, "ApiKey ") {
				req.Header.Set("Authorization", pTrim)
			} else if strings.Contains(pTrim, ":") {
				req.Header.Set("Authorization", "ApiKey "+base64.StdEncoding.EncodeToString([]byte(pTrim)))
			} else {
				req.Header.Set("Authorization", "ApiKey "+pTrim)
			}
		}
	case strings.EqualFold(uTrim, "__bearer__"):
		if pTrim != "" {
			if strings.HasPrefix(pTrim, "Bearer ") {
				req.Header.Set("Authorization", pTrim)
			} else {
				req.Header.Set("Authorization", "Bearer "+pTrim)
			}
		}
	case uTrim != "":
		req.SetBasicAuth(uTrim, e.password)
	case pTrim != "":
		if strings.HasPrefix(pTrim, "ApiKey ") || strings.HasPrefix(pTrim, "Bearer ") {
			req.Header.Set("Authorization", pTrim)
		} else if strings.Contains(pTrim, ":") {
			req.Header.Set("Authorization", "ApiKey "+base64.StdEncoding.EncodeToString([]byte(pTrim)))
		} else {
			req.Header.Set("Authorization", "ApiKey "+pTrim)
		}
	}

	resp, err := e.client.Do(req)
	if err != nil {
		if strings.Contains(err.Error(), "malformed HTTP response") || (strings.HasPrefix(strings.ToLower(e.baseURL), "http://") && errors.Is(err, io.EOF)) {
			return nil, 0, fmt.Errorf("%w %s", err, esPlainHTTPToHTTPSHint)
		}
		return nil, 0, err
	}
	defer resp.Body.Close()

	const maxESResponseBytes = 64 << 20 // 64 MiB safety cap against OOM
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxESResponseBytes+1))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if len(respBytes) > maxESResponseBytes {
		return nil, resp.StatusCode, fmt.Errorf("elasticsearch response exceeds %d MiB safety limit", maxESResponseBytes>>20)
	}

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return respBytes, resp.StatusCode, fmt.Errorf("elasticsearch HTTP %d redirect to %q (update connection URL directly; redirects are not followed to protect credentials)", resp.StatusCode, resp.Header.Get("Location"))
	}

	if resp.StatusCode >= 400 {
		var errEnv struct {
			Error struct {
				Type      string `json:"type"`
				Reason    string `json:"reason"`
				RootCause []struct {
					Type   string `json:"type"`
					Reason string `json:"reason"`
				} `json:"root_cause"`
				CausedBy *struct {
					Type   string `json:"type"`
					Reason string `json:"reason"`
				} `json:"caused_by"`
			} `json:"error"`
		}
		if json.Unmarshal(respBytes, &errEnv) == nil && (errEnv.Error.Reason != "" || len(errEnv.Error.RootCause) > 0) {
			errType := errEnv.Error.Type
			reason := errEnv.Error.Reason
			if len(errEnv.Error.RootCause) > 0 && errEnv.Error.RootCause[0].Reason != "" {
				rc := errEnv.Error.RootCause[0]
				if reason == "" || strings.EqualFold(reason, "all shards failed") {
					reason = rc.Reason
					if rc.Type != "" {
						errType = rc.Type
					}
				} else if rc.Reason != reason && !strings.Contains(reason, rc.Reason) {
					reason = fmt.Sprintf("%s (root cause: %s)", reason, rc.Reason)
				}
			}
			if errEnv.Error.CausedBy != nil && errEnv.Error.CausedBy.Reason != "" && !strings.Contains(reason, errEnv.Error.CausedBy.Reason) {
				reason = fmt.Sprintf("%s (caused by: %s)", reason, errEnv.Error.CausedBy.Reason)
			}
			return respBytes, resp.StatusCode, fmt.Errorf("elasticsearch error (%d %s): %s", resp.StatusCode, errType, reason)
		}
		var strErrEnv struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(respBytes, &strErrEnv) == nil && strErrEnv.Error != "" {
			return respBytes, resp.StatusCode, fmt.Errorf("elasticsearch error (%d): %s", resp.StatusCode, strErrEnv.Error)
		}
		msg := strings.TrimSpace(string(respBytes))
		if strings.HasPrefix(strings.ToLower(e.baseURL), "http://") && strings.Contains(msg, "HTTP request to an HTTPS server") {
			return respBytes, resp.StatusCode, fmt.Errorf("elasticsearch HTTP %d: %s %s", resp.StatusCode, msg, esPlainHTTPToHTTPSHint)
		}
		return respBytes, resp.StatusCode, fmt.Errorf("elasticsearch HTTP %d: %s", resp.StatusCode, msg)
	}

	return respBytes, resp.StatusCode, nil
}

func (e *ElasticsearchDriver) Ping(ctx context.Context) error {
	_, err := e.ServerVersion(ctx)
	return err
}

// ServerVersion fetches the Elasticsearch or OpenSearch server version via GET /.
func (e *ElasticsearchDriver) ServerVersion(ctx context.Context) (string, error) {
	raw, _, err := e.doRequest(ctx, http.MethodGet, "/", nil)
	if err != nil {
		return "", err
	}
	var root struct {
		ClusterName string `json:"cluster_name"`
		Tagline     string `json:"tagline"`
		Version     struct {
			Number       string `json:"number"`
			Distribution string `json:"distribution"`
		} `json:"version"`
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		return "", fmt.Errorf("invalid Elasticsearch response from GET /: not valid JSON (%w)", err)
	}
	if root.Version.Number == "" && root.ClusterName == "" {
		return "", fmt.Errorf("endpoint did not return an Elasticsearch or OpenSearch cluster banner")
	}
	e.mu.Lock()
	if strings.EqualFold(root.Version.Distribution, "opensearch") {
		e.distro = "opensearch"
	} else {
		e.distro = "elasticsearch"
	}
	e.version = root.Version.Number
	e.mu.Unlock()

	if strings.EqualFold(root.Version.Distribution, "opensearch") && root.Version.Number != "" {
		return "OpenSearch " + root.Version.Number, nil
	}
	return root.Version.Number, nil
}

func (e *ElasticsearchDriver) isOpenSearch() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.distro == "opensearch"
}

func (e *ElasticsearchDriver) Close() error {
	if e.client != nil {
		e.client.CloseIdleConnections()
	}
	return nil
}

func (e *ElasticsearchDriver) ListDatabases(ctx context.Context) ([]string, error) {
	return []string{"default"}, nil
}

func (e *ElasticsearchDriver) ListSchemas(ctx context.Context, database string) ([]string, error) {
	return []string{"default"}, nil
}

type catIndexEntry struct {
	Index     string `json:"index"`
	DocsCount string `json:"docs.count"`
	StoreSize string `json:"store.size"`
	Health    string `json:"health"`
	Status    string `json:"status"`
}

func (e *ElasticsearchDriver) ListObjects(ctx context.Context, database, schema string) ([]driver.ObjectSummary, error) {
	raw, _, err := e.doRequest(ctx, http.MethodGet, "/_cat/indices?format=json&h=index,docs.count,store.size,health,status", nil)
	if err != nil {
		return nil, err
	}

	var entries []catIndexEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, fmt.Errorf("decode indices: %w", err)
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Index < entries[j].Index
	})

	objects := make([]driver.ObjectSummary, 0, len(entries))
	seenNames := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if strings.HasPrefix(entry.Index, ".") {
			continue
		}
		seenNames[entry.Index] = true
		rowEst := int64(-1)
		if entry.DocsCount != "" {
			if n, perr := strconv.ParseInt(entry.DocsCount, 10, 64); perr == nil {
				rowEst = n
			}
		}
		comment := strings.TrimSpace(entry.Health)
		if entry.Status != "" {
			if comment != "" {
				comment += " (" + entry.Status + ")"
			} else {
				comment = entry.Status
			}
		}

		objects = append(objects, driver.ObjectSummary{
			Schema:      "default",
			Name:        entry.Index,
			Type:        "table",
			RowEstimate: rowEst,
			SizePretty:  entry.StoreSize,
			Comment:     comment,
		})
	}

	// Best-effort: include aliases (as views) and data streams (as tables)
	if aliasRaw, _, aErr := e.doRequest(ctx, http.MethodGet, "/_cat/aliases?format=json&h=alias,index", nil); aErr == nil {
		var aliases []struct {
			Alias string `json:"alias"`
			Index string `json:"index"`
		}
		if json.Unmarshal(aliasRaw, &aliases) == nil {
			aliasTargets := make(map[string][]string)
			for _, a := range aliases {
				if a.Alias == "" || strings.HasPrefix(a.Alias, ".") || seenNames[a.Alias] {
					continue
				}
				aliasTargets[a.Alias] = append(aliasTargets[a.Alias], a.Index)
			}
			aliasNames := make([]string, 0, len(aliasTargets))
			for name := range aliasTargets {
				aliasNames = append(aliasNames, name)
			}
			sort.Strings(aliasNames)
			for _, name := range aliasNames {
				seenNames[name] = true
				objects = append(objects, driver.ObjectSummary{
					Schema:      "default",
					Name:        name,
					Type:        "view",
					RowEstimate: -1,
					Comment:     "Alias -> " + strings.Join(aliasTargets[name], ", "),
				})
			}
		}
	}

	if dsRaw, _, dsErr := e.doRequest(ctx, http.MethodGet, "/_data_stream", nil); dsErr == nil {
		var dsResp struct {
			DataStreams []struct {
				Name   string `json:"name"`
				Status string `json:"status"`
			} `json:"data_streams"`
		}
		if json.Unmarshal(dsRaw, &dsResp) == nil {
			for _, ds := range dsResp.DataStreams {
				if ds.Name == "" || strings.HasPrefix(ds.Name, ".") || seenNames[ds.Name] {
					continue
				}
				seenNames[ds.Name] = true
				objects = append(objects, driver.ObjectSummary{
					Schema:      "default",
					Name:        ds.Name,
					Type:        "table",
					RowEstimate: -1,
					Comment:     "Data stream (" + ds.Status + ")",
				})
			}
		}
	}

	return objects, nil
}

type esMappingProp struct {
	Type       string                   `json:"type"`
	Dims       int                      `json:"dims"`
	Similarity string                   `json:"similarity"`
	Dimension  int                      `json:"dimension"` // OpenSearch knn_vector
	Method     *struct {
		Name      string `json:"name"`
		SpaceType string `json:"space_type"`
	} `json:"method"`
	Properties map[string]esMappingProp `json:"properties"`
	Fields     map[string]esMappingProp `json:"fields"`
}

func flattenMappingProps(prefix string, props map[string]esMappingProp, out *[]driver.ColumnMeta, keywordSubfields map[string]bool) {
	names := make([]string, 0, len(props))
	for k := range props {
		names = append(names, k)
	}
	sort.Strings(names)

	for _, name := range names {
		p := props[name]
		fullName := name
		if prefix != "" {
			fullName = prefix + "." + name
		}

		if len(p.Properties) > 0 && p.Type != "dense_vector" && p.Type != "knn_vector" {
			flattenMappingProps(fullName, p.Properties, out, keywordSubfields)
			continue
		}

		dataType := p.Type
		rawType := rawTypeFromESType(p.Type)
		switch p.Type {
		case "dense_vector":
			if p.Dims > 0 && p.Similarity != "" {
				dataType = fmt.Sprintf("dense_vector(%d, %s)", p.Dims, p.Similarity)
			} else if p.Dims > 0 {
				dataType = fmt.Sprintf("dense_vector(%d)", p.Dims)
			}
			rawType = "vector"
		case "knn_vector":
			dims := p.Dimension
			if dims <= 0 {
				dims = p.Dims
			}
			space := ""
			if p.Method != nil && p.Method.SpaceType != "" {
				space = p.Method.SpaceType
			}
			if dims > 0 && space != "" {
				dataType = fmt.Sprintf("dense_vector(%d, %s)", dims, space)
			} else if dims > 0 {
				dataType = fmt.Sprintf("dense_vector(%d)", dims)
			} else {
				dataType = "dense_vector"
			}
			rawType = "vector"
		}
		if dataType == "" {
			dataType = "object"
		}

		comment := ""
		if kwField, hasKw := p.Fields["keyword"]; hasKw && (kwField.Type == "keyword" || kwField.Type == "") {
			if keywordSubfields != nil && p.Type == "text" {
				keywordSubfields[fullName] = true
			}
			comment = "multi-field: .keyword"
		}

		*out = append(*out, driver.ColumnMeta{
			Name:       fullName,
			DataType:   dataType,
			RawType:    rawType,
			IsNullable: true,
			Comment:    comment,
		})
	}
}

func rawTypeFromESType(t string) string {
	t = strings.ToLower(strings.TrimSpace(t))
	switch {
	case t == "long" || t == "integer" || t == "short" || t == "byte" || t == "unsigned_long" ||
		t == "double" || t == "float" || t == "half_float" || t == "scaled_float" || t == "number":
		return "number"
	case t == "boolean" || t == "bool":
		return "boolean"
	case t == "date" || t == "date_nanos" || t == "datetime":
		return "date"
	case strings.HasPrefix(t, "dense_vector") || strings.HasPrefix(t, "knn_vector") || t == "vector":
		return "vector"
	case t == "object" || t == "nested" || t == "flattened" || t == "json" || t == "array":
		return "json"
	default:
		return "string"
	}
}

func (e *ElasticsearchDriver) GetTableStructure(ctx context.Context, database, schema, table string) (*driver.TableStructure, error) {
	raw, _, err := e.doRequest(ctx, http.MethodGet, "/"+url.PathEscape(table)+"/_mapping", nil)
	if err != nil {
		return nil, err
	}

	var mappingMap map[string]struct {
		Mappings struct {
			Properties map[string]esMappingProp `json:"properties"`
		} `json:"mappings"`
	}
	if err := json.Unmarshal(raw, &mappingMap); err != nil {
		return nil, fmt.Errorf("decode mapping: %w", err)
	}

	structure := &driver.TableStructure{
		Schema:      "default",
		Name:        table,
		Columns:     []driver.ColumnMeta{{Name: "_id", DataType: "keyword", RawType: "string", IsPrimaryKey: true, IsNullable: false}},
		PrimaryKeys: []string{"_id"},
		ForeignKeys: []driver.ForeignKeyMeta{},
		Indexes:     []driver.IndexMeta{},
	}

	kwSubfields := make(map[string]bool)
	if idxData, ok := mappingMap[table]; ok {
		flattenMappingProps("", idxData.Mappings.Properties, &structure.Columns, kwSubfields)
	} else {
		for _, idxData := range mappingMap {
			flattenMappingProps("", idxData.Mappings.Properties, &structure.Columns, kwSubfields)
			break
		}
	}

	e.mu.Lock()
	e.keywordSubfieldMap[table] = kwSubfields
	e.mu.Unlock()

	var pretty any
	if json.Unmarshal(raw, &pretty) == nil {
		if formatted, merr := json.MarshalIndent(pretty, "", "  "); merr == nil {
			structure.DDL = string(formatted)
		}
	}

	return structure, nil
}

func (e *ElasticsearchDriver) resolveSortField(ctx context.Context, indexName, col string) string {
	if col == "_id" || col == "_index" || col == "_score" || col == "_doc" || strings.HasSuffix(col, ".keyword") {
		return col
	}
	e.mu.Lock()
	kwMap, ok := e.keywordSubfieldMap[indexName]
	e.mu.Unlock()
	if !ok && indexName != "" {
		_, _ = e.GetTableStructure(ctx, "default", "default", indexName)
		e.mu.Lock()
		kwMap = e.keywordSubfieldMap[indexName]
		e.mu.Unlock()
	}
	if kwMap != nil && kwMap[col] {
		return col + ".keyword"
	}
	return col
}

type esSearchHit struct {
	Index  string         `json:"_index"`
	ID     string         `json:"_id"`
	Score  *float64       `json:"_score"`
	Sort   []any          `json:"sort,omitempty"`
	Source map[string]any `json:"_source"`
}

type esSearchResponse struct {
	ScrollID string `json:"_scroll_id,omitempty"`
	Hits     struct {
		Total json.RawMessage `json:"total"`
		Hits  []esSearchHit   `json:"hits"`
	} `json:"hits"`
	Aggregations map[string]any `json:"aggregations,omitempty"`
}

func parseESTotalHits(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return -1
	}
	var obj struct {
		Value *int64 `json:"value"`
	}
	if json.Unmarshal(raw, &obj) == nil && obj.Value != nil {
		return *obj.Value
	}
	var n int64
	if json.Unmarshal(raw, &n) == nil {
		return n
	}
	return -1
}

func inferESValueType(v any) (dataType string, rawType string) {
	if v == nil {
		return "keyword", "string"
	}
	switch val := v.(type) {
	case bool:
		return "boolean", "boolean"
	case json.Number:
		if _, err := val.Int64(); err == nil {
			return "long", "number"
		}
		return "double", "number"
	case float64:
		if val == float64(int64(val)) {
			return "long", "number"
		}
		return "double", "number"
	case int, int64:
		return "long", "number"
	case []any:
		if len(val) > 0 {
			allNum := true
			for _, elem := range val {
				switch elem.(type) {
				case float64, int, int64, json.Number:
				default:
					allNum = false
				}
				if !allNum {
					break
				}
			}
			if allNum && len(val) >= 2 {
				return fmt.Sprintf("dense_vector(%d)", len(val)), "vector"
			}
		}
		return "array", "json"
	case map[string]any:
		return "object", "json"
	default:
		return "text", "string"
	}
}

func formatESCellValue(v any) any {
	if v == nil {
		return nil
	}
	switch val := v.(type) {
	case []any, map[string]any:
		if b, err := json.Marshal(val); err == nil {
			return string(b)
		}
		return fmt.Sprintf("%v", val)
	case json.Number:
		if iv, err := val.Int64(); err == nil {
			if iv > 9007199254740991 || iv < -9007199254740991 {
				return val.String()
			}
			return iv
		}
		if uv, err := strconv.ParseUint(val.String(), 10, 64); err == nil {
			if uv > 9007199254740991 {
				return val.String()
			}
			return int64(uv)
		}
		if fv, err := val.Float64(); err == nil {
			return fv
		}
		return val.String()
	case float64:
		if val == float64(int64(val)) {
			return int64(val)
		}
		return val
	default:
		return val
	}
}

func (e *ElasticsearchDriver) buildEmptyIndexColumns(ctx context.Context, indexName string, selectedCols []string) []driver.ColumnMeta {
	if len(selectedCols) > 0 {
		cols := make([]driver.ColumnMeta, 0, len(selectedCols))
		for _, c := range selectedCols {
			if c == "_id" {
				cols = append(cols, driver.ColumnMeta{Name: "_id", DataType: "keyword", RawType: "string", IsPrimaryKey: true, IsNullable: false})
			} else {
				cols = append(cols, driver.ColumnMeta{Name: c, DataType: "text", RawType: "string", IsNullable: true})
			}
		}
		return cols
	}
	if indexName != "" {
		if st, err := e.GetTableStructure(ctx, "default", "default", indexName); err == nil && st != nil && len(st.Columns) > 0 {
			return st.Columns
		}
	}
	return []driver.ColumnMeta{
		{Name: "_id", DataType: "keyword", RawType: "string", IsPrimaryKey: true, IsNullable: false},
	}
}

func (e *ElasticsearchDriver) hitsToQueryResult(ctx context.Context, execID, indexName string, resp esSearchResponse, offset, limit int, elapsedMs int64, isEditable bool, selectedCols []string) *driver.QueryResult {
	totalHits := parseESTotalHits(resp.Hits.Total)
	hitCount := len(resp.Hits.Hits)
	hasMore := false
	if totalHits >= 0 {
		hasMore = int64(offset+hitCount) < totalHits
	} else if limit > 0 {
		hasMore = hitCount >= limit
	}

	if hitCount == 0 {
		return &driver.QueryResult{
			ExecutionID:  execID,
			Columns:      e.buildEmptyIndexColumns(ctx, indexName, selectedCols),
			Rows:         [][]any{},
			RowsAffected: 0,
			ElapsedMs:    elapsedMs,
			HasMore:      false,
			IsEditable:   isEditable && indexName != "",
			SourceSchema: "default",
			SourceTable:  indexName,
			PrimaryKeys:  []string{"_id"},
		}
	}

	hasScore := false
	includeIndex := false
	firstHitIdx := ""
	multiIndex := false
	differsFromTarget := false
	fieldSet := make(map[string]bool)
	inferredDT := make(map[string]string)
	inferredRT := make(map[string]string)

	for _, hit := range resp.Hits.Hits {
		if hit.Score != nil {
			hasScore = true
		}
		if hit.Index != "" {
			if firstHitIdx == "" {
				firstHitIdx = hit.Index
			} else if hit.Index != firstHitIdx {
				multiIndex = true
			}
			if indexName != "" && hit.Index != indexName {
				differsFromTarget = true
			}
		}
		for k, v := range hit.Source {
			fieldSet[k] = true
			if v != nil {
				if _, exists := inferredDT[k]; !exists {
					dt, rt := inferESValueType(v)
					inferredDT[k] = dt
					inferredRT[k] = rt
				}
			}
		}
	}
	if firstHitIdx != "" && (multiIndex || differsFromTarget || indexName == "" || strings.ContainsAny(indexName, ",*")) {
		includeIndex = true
	}

	var columns []driver.ColumnMeta
	var fieldNames []string

	if len(selectedCols) > 0 {
		seen := make(map[string]bool)
		for _, sc := range selectedCols {
			if sc == "" || seen[sc] {
				continue
			}
			seen[sc] = true
			switch sc {
			case "_id":
				columns = append(columns, driver.ColumnMeta{Name: "_id", DataType: "keyword", RawType: "string", IsPrimaryKey: true, IsNullable: false})
			case "_index":
				columns = append(columns, driver.ColumnMeta{Name: "_index", DataType: "keyword", RawType: "string", IsNullable: false})
			case "_score":
				hasScore = true
				columns = append(columns, driver.ColumnMeta{Name: "_score", DataType: "float", RawType: "number", IsNullable: true})
			default:
				dt := inferredDT[sc]
				rt := inferredRT[sc]
				if dt == "" {
					dt, rt = "text", "string"
				}
				columns = append(columns, driver.ColumnMeta{Name: sc, DataType: dt, RawType: rt, IsNullable: true})
				fieldNames = append(fieldNames, sc)
			}
		}
	} else {
		columns = []driver.ColumnMeta{
			{Name: "_id", DataType: "keyword", RawType: "string", IsPrimaryKey: true, IsNullable: false},
		}
		if includeIndex {
			columns = append(columns, driver.ColumnMeta{Name: "_index", DataType: "keyword", RawType: "string", IsNullable: false})
		}
		if hasScore {
			columns = append(columns, driver.ColumnMeta{Name: "_score", DataType: "float", RawType: "number", IsNullable: true})
		}

		fieldNames = make([]string, 0, len(fieldSet))
		for k := range fieldSet {
			fieldNames = append(fieldNames, k)
		}
		sort.Strings(fieldNames)
		for _, fn := range fieldNames {
			dt := inferredDT[fn]
			rt := inferredRT[fn]
			if dt == "" {
				dt, rt = "text", "string"
			}
			columns = append(columns, driver.ColumnMeta{Name: fn, DataType: dt, RawType: rt, IsNullable: true})
		}
	}

	rows := make([][]any, hitCount)
	for rIdx, hit := range resp.Hits.Hits {
		rows[rIdx] = extractRowForColumns(hit, columns)
	}

	return &driver.QueryResult{
		ExecutionID:  execID,
		Columns:      columns,
		Rows:         rows,
		RowsAffected: int64(len(rows)),
		ElapsedMs:    elapsedMs,
		HasMore:      hasMore,
		IsEditable:   isEditable && indexName != "",
		SourceSchema: "default",
		SourceTable:  indexName,
		PrimaryKeys:  []string{"_id"},
	}
}

func extractRowForColumns(hit esSearchHit, columns []driver.ColumnMeta) []any {
	row := make([]any, 0, len(columns))
	for _, col := range columns {
		switch col.Name {
		case "_id":
			row = append(row, hit.ID)
		case "_index":
			row = append(row, hit.Index)
		case "_score":
			if hit.Score != nil {
				row = append(row, *hit.Score)
			} else {
				row = append(row, nil)
			}
		default:
			if hit.Source != nil {
				row = append(row, formatESCellValue(lookupNestedField(hit.Source, col.Name)))
			} else {
				row = append(row, nil)
			}
		}
	}
	return row
}

func lookupNestedField(m map[string]any, path string) any {
	if m == nil || path == "" {
		return nil
	}
	if v, ok := m[path]; ok {
		return v
	}
	parts := strings.Split(path, ".")
	var cur any = m
	for _, p := range parts {
		cm, ok := cur.(map[string]any)
		if !ok || cm == nil {
			return nil
		}
		v, exists := cm[p]
		if !exists {
			return nil
		}
		cur = v
	}
	return cur
}

var (
	sqlSelectCountRegex = regexp.MustCompile(`(?is)^\s*SELECT\s+COUNT\(\*\)\s+FROM\s+([^\s;]+)(?:\s+WHERE\s+(.+?))?\s*;?\s*$`)
	sqlSelectRegex      = regexp.MustCompile(`(?is)^\s*SELECT\s+(.+?)\s+FROM\s+([^\s;]+)(?:\s+WHERE\s+(.+?))?(?:\s+ORDER\s+BY\s+(.+?))?(?:\s+LIMIT\s+(\d+))?(?:\s+OFFSET\s+(\d+))?\s*;?\s*$`)
	sqlTruncateRegex    = regexp.MustCompile(`(?i)^\s*TRUNCATE\s+(?:TABLE\s+)?([^\s;]+)\s*;?\s*$`)
	sqlDeleteRegex      = regexp.MustCompile(`(?is)^\s*DELETE\s+FROM\s+([^\s;]+)(?:\s+WHERE\s+(.+?))?\s*;?\s*$`)
	httpCmdRegex        = regexp.MustCompile(`(?i)^(GET|POST|PUT|DELETE|PATCH|HEAD)\s+(\S+)(?:\s+([\s\S]*))?$`)
)

func stripIdentQuotes(s string) string {
	s = strings.TrimSpace(s)
	lower := strings.ToLower(s)
	for _, prefix := range []string{"default.", `"default".`, "`default`.", "[default]."} {
		if strings.HasPrefix(lower, prefix) {
			s = s[len(prefix):]
			break
		}
	}
	return strings.Trim(s, "\"`'[]")
}

func parseScalarLiteral(rawVal string) any {
	rawVal = strings.TrimSpace(rawVal)
	if (strings.HasPrefix(rawVal, "'") && strings.HasSuffix(rawVal, "'") && len(rawVal) >= 2) ||
		(strings.HasPrefix(rawVal, `"`) && strings.HasSuffix(rawVal, `"`) && len(rawVal) >= 2) {
		return rawVal[1 : len(rawVal)-1]
	}
	if strings.EqualFold(rawVal, "true") {
		return true
	}
	if strings.EqualFold(rawVal, "false") {
		return false
	}
	if iv, err := strconv.ParseInt(rawVal, 10, 64); err == nil {
		return iv
	}
	if fv, err := strconv.ParseFloat(rawVal, 64); err == nil {
		return fv
	}
	return rawVal
}

func splitKeywordTopLevel(s, kw string) []string {
	var parts []string
	var buf strings.Builder
	inSingle := false
	inDouble := false
	parenDepth := 0
	kwUpper := strings.ToUpper(kw)
	kwLen := len(kwUpper)

	i := 0
	for i < len(s) {
		ch := s[i]
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			buf.WriteByte(ch)
			i++
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			buf.WriteByte(ch)
			i++
			continue
		}
		if !inSingle && !inDouble {
			if ch == '(' {
				parenDepth++
			} else if ch == ')' && parenDepth > 0 {
				parenDepth--
			} else if parenDepth == 0 && i+kwLen <= len(s) {
				prevSpace := i > 0 && (s[i-1] == ' ' || s[i-1] == '\t' || s[i-1] == '\n' || s[i-1] == ')')
				nextIdx := i + kwLen
				nextSpace := nextIdx < len(s) && (s[nextIdx] == ' ' || s[nextIdx] == '\t' || s[nextIdx] == '\n' || s[nextIdx] == '(')
				if prevSpace && nextSpace && strings.EqualFold(s[i:nextIdx], kwUpper) {
					parts = append(parts, strings.TrimSpace(buf.String()))
					buf.Reset()
					i = nextIdx
					continue
				}
			}
		}
		buf.WriteByte(ch)
		i++
	}
	if last := strings.TrimSpace(buf.String()); last != "" {
		parts = append(parts, last)
	}
	return parts
}

func (e *ElasticsearchDriver) parseWhereToESQuery(ctx context.Context, indexName, where string) map[string]any {
	return parseWhereToESQueryWithResolver(where, func(col string) string {
		return e.resolveSortField(ctx, indexName, col)
	})
}

func parseSimpleWhereToESQuery(where string) map[string]any {
	return parseWhereToESQueryWithResolver(where, nil)
}

func parseWhereToESQueryWithResolver(where string, resolveExactField func(string) string) map[string]any {
	where = strings.TrimSpace(where)
	if where == "" {
		return map[string]any{"match_all": map[string]any{}}
	}
	if strings.HasPrefix(where, "(") && strings.HasSuffix(where, ")") {
		inner := strings.TrimSpace(where[1 : len(where)-1])
		if inner != "" {
			where = inner
		}
	}

	// Allow raw Elasticsearch Query DSL JSON directly in WHERE (e.g. {"term":{"status":"active"}} or {"query":{...}})
	if strings.HasPrefix(where, "{") && strings.HasSuffix(where, "}") {
		var rawQuery map[string]any
		if json.Unmarshal([]byte(where), &rawQuery) == nil && len(rawQuery) > 0 {
			if innerQ, ok := rawQuery["query"].(map[string]any); ok && len(rawQuery) == 1 {
				return innerQ
			}
			return rawQuery
		}
	}

	orBranches := splitKeywordTopLevel(where, "OR")
	if len(orBranches) > 1 {
		should := make([]map[string]any, 0, len(orBranches))
		for _, br := range orBranches {
			should = append(should, parseWhereToESQueryWithResolver(br, resolveExactField))
		}
		return map[string]any{
			"bool": map[string]any{
				"should":               should,
				"minimum_should_match": 1,
			},
		}
	}

	betweenProtectRe := regexp.MustCompile(`(?i)(\b(?:NOT\s+)?BETWEEN\s+(?:'[^']*'|"[^"]*"|\S+))\s+AND\s+('[^']*'|"[^"]*"|\S+)`)
	protectedWhere := betweenProtectRe.ReplaceAllString(where, "$1 \x00 $2")

	parts := splitKeywordTopLevel(protectedWhere, "AND")
	var must []map[string]any
	var mustNot []map[string]any

	isNullRe := regexp.MustCompile(`(?i)^\s*([a-zA-Z0-9_."` + "`" + `-]+)\s+IS\s+(NOT\s+)?NULL\s*$`)
	inRe := regexp.MustCompile(`(?i)^\s*([a-zA-Z0-9_."` + "`" + `-]+)\s+(NOT\s+)?IN\s*\((.+)\)\s*$`)
	betweenRe := regexp.MustCompile(`(?i)^\s*([a-zA-Z0-9_."` + "`" + `-]+)\s+(NOT\s+)?BETWEEN\s+(.+?)\s*\x00\s*(.+?)\s*$`)
	likeRe := regexp.MustCompile(`(?i)^\s*([a-zA-Z0-9_."` + "`" + `-]+)\s+(NOT\s+)?(I?LIKE|CONTAINS)\s+(.+?)\s*$`)
	cmpRe := regexp.MustCompile(`^\s*([a-zA-Z0-9_."` + "`" + `-]+)\s*(!=|<>|>=|<=|=|>|<)\s*(.+?)\s*$`)

	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if strings.HasPrefix(p, "(") && strings.HasSuffix(p, ")") {
			inner := strings.TrimSpace(p[1 : len(p)-1])
			if inner != "" {
				if len(splitKeywordTopLevel(inner, "OR")) > 1 || len(splitKeywordTopLevel(inner, "AND")) > 1 {
					must = append(must, parseWhereToESQueryWithResolver(strings.ReplaceAll(inner, "\x00", "AND"), resolveExactField))
					continue
				}
				p = inner
			}
		}

		if m := isNullRe.FindStringSubmatch(p); len(m) == 3 {
			key := strings.Trim(m[1], "\"`")
			existsQ := map[string]any{"exists": map[string]any{"field": key}}
			if strings.TrimSpace(m[2]) != "" {
				must = append(must, existsQ)
			} else {
				mustNot = append(mustNot, existsQ)
			}
			continue
		}

		if m := betweenRe.FindStringSubmatch(p); len(m) == 5 {
			key := strings.Trim(m[1], "\"`")
			v1 := parseScalarLiteral(m[3])
			v2 := parseScalarLiteral(m[4])
			rangeQ := map[string]any{
				"range": map[string]any{
					key: map[string]any{"gte": v1, "lte": v2},
				},
			}
			if strings.TrimSpace(m[2]) != "" {
				mustNot = append(mustNot, rangeQ)
			} else {
				must = append(must, rangeQ)
			}
			continue
		}

		if m := likeRe.FindStringSubmatch(p); len(m) == 5 {
			key := strings.Trim(m[1], "\"`")
			rawLit := fmt.Sprintf("%v", parseScalarLiteral(m[4]))
			pattern := strings.ReplaceAll(rawLit, "%", "*")
			pattern = strings.ReplaceAll(pattern, "_", "?")
			var q map[string]any
			if strings.ContainsAny(pattern, "*?") {
				q = map[string]any{
					"wildcard": map[string]any{
						key: map[string]any{"value": pattern, "case_insensitive": true},
					},
				}
			} else {
				q = map[string]any{
					"match": map[string]any{key: rawLit},
				}
			}
			if strings.TrimSpace(m[2]) != "" {
				mustNot = append(mustNot, q)
			} else {
				must = append(must, q)
			}
			continue
		}

		if m := inRe.FindStringSubmatch(p); len(m) == 4 {
			key := strings.Trim(m[1], "\"`")
			isNot := strings.TrimSpace(m[2]) != ""
			rawItems := strings.Split(m[3], ",")
			var vals []any
			var strVals []string
			for _, item := range rawItems {
				item = strings.TrimSpace(item)
				if item == "" {
					continue
				}
				v := parseScalarLiteral(item)
				vals = append(vals, v)
				strVals = append(strVals, fmt.Sprintf("%v", v))
			}
			var q map[string]any
			if key == "_id" {
				q = map[string]any{"ids": map[string]any{"values": strVals}}
			} else {
				queryKey := key
				if resolveExactField != nil {
					queryKey = resolveExactField(key)
				}
				shouldTerms := make([]map[string]any, 0, len(vals))
				for _, v := range vals {
					shouldTerms = append(shouldTerms, map[string]any{"match_phrase": map[string]any{queryKey: v}})
				}
				q = map[string]any{
					"bool": map[string]any{
						"should":               shouldTerms,
						"minimum_should_match": 1,
					},
				}
			}
			if isNot {
				mustNot = append(mustNot, q)
			} else {
				must = append(must, q)
			}
			continue
		}

		m := cmpRe.FindStringSubmatch(p)
		if len(m) != 4 {
			return map[string]any{"query_string": map[string]any{"query": strings.ReplaceAll(where, "\x00", "AND")}}
		}
		key := strings.Trim(m[1], "\"`")
		op := m[2]
		val := parseScalarLiteral(m[3])

		if key == "_id" {
			idQ := map[string]any{"ids": map[string]any{"values": []string{fmt.Sprintf("%v", val)}}}
			if op == "!=" || op == "<>" {
				mustNot = append(mustNot, idQ)
			} else {
				must = append(must, idQ)
			}
			continue
		}

		switch op {
		case "=":
			queryKey := key
			if resolveExactField != nil {
				queryKey = resolveExactField(key)
			}
			must = append(must, map[string]any{
				"match": map[string]any{queryKey: val},
			})
		case "!=", "<>":
			queryKey := key
			if resolveExactField != nil {
				queryKey = resolveExactField(key)
			}
			mustNot = append(mustNot, map[string]any{
				"match": map[string]any{queryKey: val},
			})
		case ">", ">=", "<", "<=":
			rangeKey := map[string]string{
				">":  "gt",
				">=": "gte",
				"<":  "lt",
				"<=": "lte",
			}[op]
			must = append(must, map[string]any{
				"range": map[string]any{
					key: map[string]any{rangeKey: val},
				},
			})
		}
	}

	if len(must) == 0 && len(mustNot) == 0 {
		return map[string]any{"query_string": map[string]any{"query": where}}
	}
	boolMap := make(map[string]any)
	if len(must) > 0 {
		boolMap["must"] = must
	}
	if len(mustNot) > 0 {
		boolMap["must_not"] = mustNot
	}
	return map[string]any{"bool": boolMap}
}

func parseESSelectProjection(selectExpr string) (selectedCols []string, sourceFields []string) {
	trimmed := strings.TrimSpace(selectExpr)
	if trimmed == "" || trimmed == "*" {
		return nil, nil
	}
	parts := strings.Split(trimmed, ",")
	for _, p := range parts {
		col := stripIdentQuotes(p)
		if col == "" {
			continue
		}
		if col == "*" {
			return nil, nil
		}
		selectedCols = append(selectedCols, col)
		if col != "_id" && col != "_score" {
			sourceFields = append(sourceFields, col)
		}
	}
	return selectedCols, sourceFields
}

func jsonArrayToQueryResult(execID string, arr []map[string]any, elapsedMs int64) *driver.QueryResult {
	colSet := make(map[string]bool)
	var colNames []string
	for _, item := range arr {
		for k := range item {
			if !colSet[k] {
				colSet[k] = true
				colNames = append(colNames, k)
			}
		}
	}
	sort.Strings(colNames)
	cols := make([]driver.ColumnMeta, len(colNames))
	for i, k := range colNames {
		cols[i] = driver.ColumnMeta{Name: k, DataType: "string", RawType: "string", IsNullable: true}
	}
	rows := make([][]any, len(arr))
	for rIdx, item := range arr {
		row := make([]any, len(colNames))
		for cIdx, k := range colNames {
			row[cIdx] = formatESCellValue(item[k])
		}
		rows[rIdx] = row
	}
	return &driver.QueryResult{
		ExecutionID:  execID,
		Columns:      cols,
		Rows:         rows,
		RowsAffected: int64(len(rows)),
		ElapsedMs:    elapsedMs,
	}
}

var esqlStartRegex = regexp.MustCompile(`(?is)^\s*(?:FROM|ROW|SHOW\s+INFO)\b`)

func parseESQLOrSQLColumnsResult(execID string, respBytes []byte, elapsedMs int64) (*driver.QueryResult, bool) {
	var sqlResp struct {
		Columns []struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"columns"`
		Schema []struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"schema"`
		Values   [][]any `json:"values"`   // ES|QL /_query format
		Rows     [][]any `json:"rows"`     // ES /_sql format
		Datarows [][]any `json:"datarows"` // OpenSearch /_plugins/_sql format
	}
	if err := decodeJSONUseNumber(respBytes, &sqlResp); err != nil {
		return nil, false
	}
	colDefs := sqlResp.Columns
	if len(colDefs) == 0 && len(sqlResp.Schema) > 0 {
		colDefs = sqlResp.Schema
	}
	if len(colDefs) == 0 {
		return nil, false
	}
	rowData := sqlResp.Rows
	if len(rowData) == 0 && len(sqlResp.Values) > 0 {
		rowData = sqlResp.Values
	}
	if len(rowData) == 0 && len(sqlResp.Datarows) > 0 {
		rowData = sqlResp.Datarows
	}
	cols := make([]driver.ColumnMeta, len(colDefs))
	for i, c := range colDefs {
		cols[i] = driver.ColumnMeta{
			Name:     c.Name,
			DataType: c.Type,
			RawType:  rawTypeFromESType(c.Type),
		}
	}
	for rIdx := range rowData {
		for cIdx := range rowData[rIdx] {
			rowData[rIdx][cIdx] = formatESCellValue(rowData[rIdx][cIdx])
		}
	}
	return &driver.QueryResult{
		ExecutionID:  execID,
		Columns:      cols,
		Rows:         rowData,
		RowsAffected: int64(len(rowData)),
		ElapsedMs:    elapsedMs,
	}, true
}

func parseESAggregationsToQueryResult(execID string, aggs map[string]any, elapsedMs int64) *driver.QueryResult {
	var items []map[string]any
	aggNames := make([]string, 0, len(aggs))
	for name := range aggs {
		aggNames = append(aggNames, name)
	}
	sort.Strings(aggNames)

	for _, name := range aggNames {
		aggObj, ok := aggs[name].(map[string]any)
		if !ok {
			continue
		}
		if bucketsRaw, hasB := aggObj["buckets"]; hasB {
			switch bList := bucketsRaw.(type) {
			case []any:
				for _, bItem := range bList {
					if bMap, ok := bItem.(map[string]any); ok {
						row := map[string]any{"aggregation": name}
						for k, v := range bMap {
							if subMap, isSub := v.(map[string]any); isSub {
								if val, hasVal := subMap["value"]; hasVal && len(subMap) <= 2 {
									row[k] = val
									continue
								}
							}
							row[k] = v
						}
						items = append(items, row)
					}
				}
			case map[string]any:
				bKeys := make([]string, 0, len(bList))
				for k := range bList {
					bKeys = append(bKeys, k)
				}
				sort.Strings(bKeys)
				for _, bk := range bKeys {
					if bMap, ok := bList[bk].(map[string]any); ok {
						row := map[string]any{"aggregation": name, "bucket_key": bk}
						for k, v := range bMap {
							row[k] = v
						}
						items = append(items, row)
					}
				}
			}
		} else if len(aggObj) > 0 {
			row := map[string]any{"aggregation": name}
			for k, v := range aggObj {
				row[k] = v
			}
			items = append(items, row)
		}
	}

	if len(items) == 0 {
		return nil
	}
	return jsonArrayToQueryResult(execID, items, elapsedMs)
}

func parseESBulkResponseToQueryResult(execID string, respBytes []byte, elapsedMs int64) (*driver.QueryResult, bool) {
	var bulkResp struct {
		Took   int64             `json:"took"`
		Errors bool              `json:"errors"`
		Items  []map[string]any  `json:"items"`
	}
	if err := decodeJSONUseNumber(respBytes, &bulkResp); err != nil || len(bulkResp.Items) == 0 {
		return nil, false
	}
	rows := make([]map[string]any, 0, len(bulkResp.Items))
	var okCount int64
	for _, item := range bulkResp.Items {
		for action, rawDetails := range item {
			details, ok := rawDetails.(map[string]any)
			if !ok {
				continue
			}
			row := map[string]any{
				"action": action,
				"_index": details["_index"],
				"_id":    details["_id"],
				"status": details["status"],
				"result": details["result"],
			}
			if errObj, hasErr := details["error"].(map[string]any); hasErr && errObj != nil {
				row["error"] = fmt.Sprintf("%v: %v", errObj["type"], errObj["reason"])
			} else {
				row["error"] = nil
				okCount++
			}
			rows = append(rows, row)
		}
	}
	if len(rows) == 0 {
		return nil, false
	}
	res := jsonArrayToQueryResult(execID, rows, elapsedMs)
	res.RowsAffected = okCount
	return res, true
}


func (e *ElasticsearchDriver) executeDeepSearch(ctx context.Context, idxName string, baseBody map[string]any, offset, limit int) ([]byte, error) {
	// Deep pagination beyond index.max_result_window (10,000) using PIT + search_after (with _doc fallback for OpenSearch)
	var pitID string
	pitRespBytes, _, pitErr := e.doRequest(ctx, http.MethodPost, "/"+url.PathEscape(idxName)+"/_pit?keep_alive=1m", nil)
	if pitErr == nil {
		var pitEnv struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(pitRespBytes, &pitEnv) == nil && pitEnv.ID != "" {
			pitID = pitEnv.ID
			defer func() {
				_, _, _ = e.doRequest(ctx, http.MethodDelete, "/_pit", map[string]any{"id": pitID})
			}()
		}
	}

	var baseSorts []map[string]any
	if existing, ok := baseBody["sort"].([]map[string]any); ok {
		baseSorts = append(baseSorts, existing...)
	}
	if pitID != "" {
		baseSorts = append(baseSorts, map[string]any{"_shard_doc": "asc"})
	} else {
		baseSorts = append(baseSorts, map[string]any{"_doc": "asc"})
	}

	var searchAfter []any
	remaining := offset
	for remaining > 0 {
		step := remaining
		if step > 1000 {
			step = 1000
		}
		stepBody := map[string]any{
			"size":             step,
			"sort":             baseSorts,
			"_source":          false,
			"track_total_hits": false,
		}
		if q, ok := baseBody["query"]; ok {
			stepBody["query"] = q
		}
		if len(searchAfter) > 0 {
			stepBody["search_after"] = searchAfter
		}
		endpoint := "/" + url.PathEscape(idxName) + "/_search"
		if pitID != "" {
			stepBody["pit"] = map[string]any{"id": pitID, "keep_alive": "1m"}
			endpoint = "/_search"
		}
		rawStep, _, err := e.doRequest(ctx, http.MethodPost, endpoint, stepBody)
		if err != nil {
			return nil, err
		}
		var stepResp struct {
			Hits struct {
				Hits []struct {
					Sort []any `json:"sort"`
				} `json:"hits"`
			} `json:"hits"`
		}
		if err := decodeJSONUseNumber(rawStep, &stepResp); err != nil {
			return nil, err
		}
		if len(stepResp.Hits.Hits) == 0 {
			return rawStep, nil
		}
		lastSort := stepResp.Hits.Hits[len(stepResp.Hits.Hits)-1].Sort
		if len(lastSort) == 0 {
			break
		}
		searchAfter = lastSort
		remaining -= len(stepResp.Hits.Hits)
		if len(stepResp.Hits.Hits) < step {
			break
		}
	}

	finalBody := make(map[string]any, len(baseBody))
	for k, v := range baseBody {
		if k == "from" {
			continue
		}
		finalBody[k] = v
	}
	finalBody["size"] = limit
	finalBody["sort"] = baseSorts
	if len(searchAfter) > 0 {
		finalBody["search_after"] = searchAfter
	}
	endpoint := "/" + url.PathEscape(idxName) + "/_search"
	if pitID != "" {
		finalBody["pit"] = map[string]any{"id": pitID, "keep_alive": "1m"}
		endpoint = "/_search"
	}
	finalBytes, _, err := e.doRequest(ctx, http.MethodPost, endpoint, finalBody)
	return finalBytes, err
}

var _ driver.RowStreamer = (*ElasticsearchDriver)(nil)

func (e *ElasticsearchDriver) buildESSorts(ctx context.Context, idxName, orderByExpr string) []map[string]any {
	if strings.TrimSpace(orderByExpr) == "" {
		return nil
	}
	var sorts []map[string]any
	for _, part := range strings.Split(orderByExpr, ",") {
		fields := strings.Fields(strings.TrimSpace(part))
		if len(fields) == 0 {
			continue
		}
		col := stripIdentQuotes(fields[0])
		if col == "_id" {
			// ES 7/8 disallows sorting on _id by default unless fielddata or _doc is used; skip _id sort if unmapped
			continue
		}
		sortField := e.resolveSortField(ctx, idxName, col)
		dir := "asc"
		if len(fields) > 1 && strings.EqualFold(fields[1], "DESC") {
			dir = "desc"
		}
		sorts = append(sorts, map[string]any{sortField: map[string]any{"order": dir}})
	}
	return sorts
}

// StreamQuery streams query rows without OFFSET paging using Point-In-Time + search_after
// for Elasticsearch, falling back to scroll when PIT is unsupported (e.g. OpenSearch or older ES).
func (e *ElasticsearchDriver) StreamQuery(ctx context.Context, req driver.QueryRequest, onRow func(cols []driver.ColumnMeta, row []any) error) error {
	stmts := driver.SplitHTTPOrSQLStatements(req.SQL)
	if len(stmts) == 0 {
		return nil
	}
	for _, stmt := range stmts {
		subReq := req
		subReq.SQL = stmt
		if err := e.streamSingle(ctx, subReq, onRow); err != nil {
			return err
		}
	}
	return nil
}

func (e *ElasticsearchDriver) streamSingle(ctx context.Context, req driver.QueryRequest, onRow func(cols []driver.ColumnMeta, row []any) error) error {
	rawSQL := strings.TrimSpace(req.SQL)
	if rawSQL == "" {
		return nil
	}

	match := sqlSelectRegex.FindStringSubmatch(rawSQL)
	if len(match) <= 2 || strings.Contains(strings.ToUpper(rawSQL), " GROUP BY ") {
		res, err := e.executeSingle(ctx, req)
		if err != nil {
			return err
		}
		for _, row := range res.Rows {
			if err := onRow(res.Columns, row); err != nil {
				return err
			}
		}
		return nil
	}

	selectedCols, sourceFields := parseESSelectProjection(match[1])
	idxName := stripIdentQuotes(match[2])
	limit := 0
	if match[5] != "" {
		if l, err := strconv.Atoi(match[5]); err == nil && l > 0 {
			limit = l
		}
	} else if req.Limit > 0 {
		limit = req.Limit
	}
	offset := 0
	if match[6] != "" {
		if o, err := strconv.Atoi(match[6]); err == nil && o >= 0 {
			offset = o
		}
	} else if req.Offset > 0 {
		offset = req.Offset
	}

	query := e.parseWhereToESQuery(ctx, idxName, match[3])
	sorts := e.buildESSorts(ctx, idxName, match[4])

	var pitID string
	if !e.isOpenSearch() {
		pitRespBytes, _, pitErr := e.doRequest(ctx, http.MethodPost, "/"+url.PathEscape(idxName)+"/_pit?keep_alive=2m", nil)
		if pitErr == nil {
			var pitEnv struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(pitRespBytes, &pitEnv) == nil && pitEnv.ID != "" {
				pitID = pitEnv.ID
				defer func() {
					cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					_, _, _ = e.doRequest(cleanCtx, http.MethodDelete, "/_pit", map[string]any{"id": pitID})
				}()
			}
		}
	}

	const defaultStreamBatchSize = 1000
	var cols []driver.ColumnMeta
	seenTotal := 0
	emitted := 0

	emitBatch := func(searchResp esSearchResponse) (int, error) {
		if len(searchResp.Hits.Hits) == 0 {
			return 0, nil
		}
		if cols == nil {
			res := e.hitsToQueryResult(ctx, req.ExecutionID, idxName, searchResp, 0, len(searchResp.Hits.Hits), 0, false, selectedCols)
			cols = res.Columns
		}
		for _, hit := range searchResp.Hits.Hits {
			if seenTotal < offset {
				seenTotal++
				continue
			}
			seenTotal++
			if limit > 0 && emitted >= limit {
				return len(searchResp.Hits.Hits), nil
			}
			row := extractRowForColumns(hit, cols)
			if err := onRow(cols, row); err != nil {
				return 0, err
			}
			emitted++
			if limit > 0 && emitted >= limit {
				return len(searchResp.Hits.Hits), nil
			}
		}
		return len(searchResp.Hits.Hits), nil
	}

	nextBatchSize := func() int {
		bs := defaultStreamBatchSize
		if limit > 0 {
			rem := (offset + limit) - seenTotal
			if rem <= 0 {
				return 0
			}
			if rem < bs {
				bs = rem
			}
		}
		return bs
	}

	if pitID != "" {
		pitSorts := make([]map[string]any, 0, len(sorts)+1)
		pitSorts = append(pitSorts, sorts...)
		pitSorts = append(pitSorts, map[string]any{"_shard_doc": "asc"})

		var searchAfter []any
		for {
			batchSize := nextBatchSize()
			if batchSize <= 0 {
				break
			}
			stepBody := map[string]any{
				"size":             batchSize,
				"sort":             pitSorts,
				"track_total_hits": false,
				"query":            query,
				"pit":              map[string]any{"id": pitID, "keep_alive": "2m"},
			}
			if len(selectedCols) > 0 {
				if len(sourceFields) > 0 {
					stepBody["_source"] = sourceFields
				} else {
					stepBody["_source"] = false
				}
			}
			if len(searchAfter) > 0 {
				stepBody["search_after"] = searchAfter
			}

			respBytes, _, err := e.doRequest(ctx, http.MethodPost, "/_search", stepBody)
			if err != nil {
				return err
			}
			var searchResp esSearchResponse
			if err := decodeJSONUseNumber(respBytes, &searchResp); err != nil {
				return err
			}
			n, err := emitBatch(searchResp)
			if err != nil {
				return err
			}
			if n == 0 || n < batchSize || (limit > 0 && emitted >= limit) {
				break
			}
			lastSort := searchResp.Hits.Hits[n-1].Sort
			if len(lastSort) == 0 {
				break
			}
			searchAfter = lastSort
		}
		return nil
	}

	// Fallback to scroll API when PIT is unsupported (e.g. OpenSearch or older Elasticsearch).
	scrollSorts := make([]map[string]any, 0, len(sorts)+1)
	if len(sorts) > 0 {
		scrollSorts = append(scrollSorts, sorts...)
	} else {
		scrollSorts = append(scrollSorts, map[string]any{"_doc": "asc"})
	}

	var scrollID string
	defer func() {
		if scrollID != "" {
			cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _, _ = e.doRequest(cleanCtx, http.MethodDelete, "/_search/scroll", map[string]any{"scroll_id": scrollID})
		}
	}()

	batchSize := nextBatchSize()
	if batchSize <= 0 {
		return nil
	}
	initBody := map[string]any{
		"size":             batchSize,
		"sort":             scrollSorts,
		"track_total_hits": false,
		"query":            query,
	}
	if len(selectedCols) > 0 {
		if len(sourceFields) > 0 {
			initBody["_source"] = sourceFields
		} else {
			initBody["_source"] = false
		}
	}

	respBytes, _, err := e.doRequest(ctx, http.MethodPost, "/"+url.PathEscape(idxName)+"/_search?scroll=2m", initBody)
	if err != nil {
		return err
	}
	var searchResp esSearchResponse
	if err := decodeJSONUseNumber(respBytes, &searchResp); err != nil {
		return err
	}
	scrollID = searchResp.ScrollID
	n, err := emitBatch(searchResp)
	if err != nil {
		return err
	}
	if n == 0 || n < batchSize || scrollID == "" || (limit > 0 && emitted >= limit) {
		return nil
	}

	for {
		if limit > 0 && emitted >= limit {
			break
		}
		scrollReq := map[string]any{
			"scroll":    "2m",
			"scroll_id": scrollID,
		}
		respBytes, _, err := e.doRequest(ctx, http.MethodPost, "/_search/scroll", scrollReq)
		if err != nil {
			return err
		}
		var pageResp esSearchResponse
		if err := decodeJSONUseNumber(respBytes, &pageResp); err != nil {
			return err
		}
		if pageResp.ScrollID != "" {
			scrollID = pageResp.ScrollID
		}
		n, err := emitBatch(pageResp)
		if err != nil {
			return err
		}
		if n == 0 || n < batchSize || (limit > 0 && emitted >= limit) {
			break
		}
	}
	return nil
}

func (e *ElasticsearchDriver) Execute(ctx context.Context, req driver.QueryRequest) (*driver.QueryResult, error) {
	start := time.Now()
	stmts := driver.SplitHTTPOrSQLStatements(req.SQL)
	if len(stmts) == 0 {
		return &driver.QueryResult{
			ExecutionID: req.ExecutionID,
			Columns:     []driver.ColumnMeta{},
			Rows:        [][]any{},
		}, nil
	}
	if len(stmts) == 1 {
		singleReq := req
		singleReq.SQL = stmts[0]
		return e.executeSingle(ctx, singleReq)
	}

	allResults := make([]driver.StatementResult, 0, len(stmts))
	var lastRes *driver.QueryResult
	var lastErr string

	for _, stmt := range stmts {
		stmtStart := time.Now()
		subReq := req
		subReq.SQL = stmt
		res, err := e.executeSingle(ctx, subReq)
		if err != nil {
			errMsg := err.Error()
			allResults = append(allResults, driver.StatementResult{
				SQL:       stmt,
				Columns:   []driver.ColumnMeta{},
				Rows:      [][]any{},
				ElapsedMs: time.Since(stmtStart).Milliseconds(),
				Error:     errMsg,
			})
			lastErr = errMsg
			continue
		}
		allResults = append(allResults, driver.StatementResult{
			SQL:          stmt,
			Columns:      res.Columns,
			Rows:         res.Rows,
			RowsAffected: res.RowsAffected,
			ElapsedMs:    res.ElapsedMs,
			HasMore:      res.HasMore,
		})
		lastRes = res
		lastErr = ""
	}

	out := &driver.QueryResult{
		ExecutionID: req.ExecutionID,
		Columns:     []driver.ColumnMeta{},
		Rows:        [][]any{},
		ElapsedMs:   time.Since(start).Milliseconds(),
		Error:       lastErr,
		Results:     allResults,
	}
	if lastRes != nil {
		out.Columns = lastRes.Columns
		out.Rows = lastRes.Rows
		out.RowsAffected = lastRes.RowsAffected
		out.HasMore = lastRes.HasMore
		out.IsEditable = lastRes.IsEditable
		out.SourceSchema = lastRes.SourceSchema
		out.SourceTable = lastRes.SourceTable
		out.PrimaryKeys = lastRes.PrimaryKeys
	}
	return out, nil
}

func (e *ElasticsearchDriver) executeSingle(ctx context.Context, req driver.QueryRequest) (*driver.QueryResult, error) {
	start := time.Now()
	rawSQL := strings.TrimSpace(driver.StripLeadingComments(req.SQL))
	if rawSQL == "" {
		return &driver.QueryResult{
			ExecutionID: req.ExecutionID,
			Columns:     []driver.ColumnMeta{},
			Rows:        [][]any{},
		}, nil
	}

	// 1. SHOW INDICES / SHOW TABLES / SHOW COLLECTIONS / SHOW DATABASES
	if strings.EqualFold(rawSQL, "SHOW DATABASES") || strings.EqualFold(rawSQL, "SHOW DATABASES;") {
		return &driver.QueryResult{
			ExecutionID: req.ExecutionID,
			Columns:     []driver.ColumnMeta{{Name: "database", DataType: "string", RawType: "string"}},
			Rows:        [][]any{{"default"}},
			ElapsedMs:   time.Since(start).Milliseconds(),
		}, nil
	}
	if strings.EqualFold(rawSQL, "SHOW INDICES") || strings.EqualFold(rawSQL, "SHOW TABLES") || strings.EqualFold(rawSQL, "SHOW COLLECTIONS") ||
		strings.EqualFold(rawSQL, "SHOW INDICES;") || strings.EqualFold(rawSQL, "SHOW TABLES;") || strings.EqualFold(rawSQL, "SHOW COLLECTIONS;") {
		objs, err := e.ListObjects(ctx, "default", "default")
		if err != nil {
			return nil, err
		}
		rows := make([][]any, len(objs))
		for i, o := range objs {
			rows[i] = []any{o.Name, o.RowEstimate, o.SizePretty, o.Comment}
		}
		return &driver.QueryResult{
			ExecutionID: req.ExecutionID,
			Columns: []driver.ColumnMeta{
				{Name: "index", DataType: "string", RawType: "string"},
				{Name: "docs_count", DataType: "int64", RawType: "number"},
				{Name: "store_size", DataType: "string", RawType: "string"},
				{Name: "health", DataType: "string", RawType: "string"},
			},
			Rows:      rows,
			ElapsedMs: time.Since(start).Milliseconds(),
		}, nil
	}

	// 1b. Pseudo-SQL TRUNCATE [TABLE] <index>
	if match := sqlTruncateRegex.FindStringSubmatch(rawSQL); len(match) > 1 {
		idxName := stripIdentQuotes(match[1])
		body := map[string]any{"query": map[string]any{"match_all": map[string]any{}}}
		respBytes, _, err := e.doRequest(ctx, http.MethodPost, "/"+url.PathEscape(idxName)+"/_delete_by_query?refresh=true&conflicts=proceed", body)
		if err != nil {
			return nil, err
		}
		var delResp struct {
			Deleted int64 `json:"deleted"`
		}
		_ = json.Unmarshal(respBytes, &delResp)
		return &driver.QueryResult{
			ExecutionID:  req.ExecutionID,
			Columns:      []driver.ColumnMeta{},
			Rows:         [][]any{},
			RowsAffected: delResp.Deleted,
			ElapsedMs:    time.Since(start).Milliseconds(),
		}, nil
	}

	// 1c. Pseudo-SQL DELETE FROM <index> [WHERE ...]
	if match := sqlDeleteRegex.FindStringSubmatch(rawSQL); len(match) > 1 {
		idxName := stripIdentQuotes(match[1])
		whereStr := ""
		if len(match) > 2 {
			whereStr = strings.TrimSpace(match[2])
		}
		body := map[string]any{"query": e.parseWhereToESQuery(ctx, idxName, whereStr)}
		respBytes, _, err := e.doRequest(ctx, http.MethodPost, "/"+url.PathEscape(idxName)+"/_delete_by_query?refresh=true&conflicts=proceed", body)
		if err != nil {
			return nil, err
		}
		var delResp struct {
			Deleted int64 `json:"deleted"`
		}
		_ = json.Unmarshal(respBytes, &delResp)
		return &driver.QueryResult{
			ExecutionID:  req.ExecutionID,
			Columns:      []driver.ColumnMeta{},
			Rows:         [][]any{},
			RowsAffected: delResp.Deleted,
			ElapsedMs:    time.Since(start).Milliseconds(),
		}, nil
	}

	// 2. Pseudo-SQL SELECT COUNT(*) FROM <index>
	if match := sqlSelectCountRegex.FindStringSubmatch(rawSQL); len(match) > 1 {
		idxName := stripIdentQuotes(match[1])
		body := map[string]any{}
		if len(match) > 2 && strings.TrimSpace(match[2]) != "" {
			body["query"] = e.parseWhereToESQuery(ctx, idxName, match[2])
		}
		respBytes, _, err := e.doRequest(ctx, http.MethodPost, "/"+url.PathEscape(idxName)+"/_count", body)
		if err != nil {
			return nil, err
		}
		var countResp struct {
			Count int64 `json:"count"`
		}
		if err := json.Unmarshal(respBytes, &countResp); err != nil {
			return nil, err
		}
		return &driver.QueryResult{
			ExecutionID:  req.ExecutionID,
			Columns:      []driver.ColumnMeta{{Name: "count", DataType: "int64", RawType: "number"}},
			Rows:         [][]any{{countResp.Count}},
			RowsAffected: 1,
			ElapsedMs:    time.Since(start).Milliseconds(),
			SourceSchema: "default",
			SourceTable:  idxName,
		}, nil
	}

	// 3. Pseudo-SQL SELECT ... FROM <index>
	if match := sqlSelectRegex.FindStringSubmatch(rawSQL); len(match) > 2 && !strings.Contains(strings.ToUpper(rawSQL), " GROUP BY ") {
		selectedCols, sourceFields := parseESSelectProjection(match[1])
		idxName := stripIdentQuotes(match[2])
		limit := 100
		if match[5] != "" {
			if l, err := strconv.Atoi(match[5]); err == nil && l > 0 {
				limit = l
			}
		} else if req.Limit > 0 {
			limit = req.Limit
		}

		offset := 0
		if match[6] != "" {
			if o, err := strconv.Atoi(match[6]); err == nil && o >= 0 {
				offset = o
			}
		} else if req.Offset > 0 {
			offset = req.Offset
		}

		body := map[string]any{
			"from":             offset,
			"size":             limit,
			"track_total_hits": true,
			"query":            e.parseWhereToESQuery(ctx, idxName, match[3]),
		}
		if len(selectedCols) > 0 {
			if len(sourceFields) > 0 {
				body["_source"] = sourceFields
			} else {
				body["_source"] = false
			}
		}

		if sorts := e.buildESSorts(ctx, idxName, match[4]); len(sorts) > 0 {
			body["sort"] = sorts
		}

		var respBytes []byte
		var err error
		if offset+limit > 10000 {
			respBytes, err = e.executeDeepSearch(ctx, idxName, body, offset, limit)
		} else {
			respBytes, _, err = e.doRequest(ctx, http.MethodPost, "/"+url.PathEscape(idxName)+"/_search", body)
		}
		if err != nil {
			return nil, err
		}
		var searchResp esSearchResponse
		if err := decodeJSONUseNumber(respBytes, &searchResp); err != nil {
			return nil, err
		}
		return e.hitsToQueryResult(ctx, req.ExecutionID, idxName, searchResp, offset, limit, time.Since(start).Milliseconds(), true, selectedCols), nil
	}

	// 4. Complex SQL -> Elasticsearch /_sql?format=json (or OpenSearch /_plugins/_sql?format=json)
	if strings.HasPrefix(strings.ToUpper(rawSQL), "SELECT ") {
		sqlPayload := map[string]any{
			"query": strings.TrimRight(rawSQL, ";"),
		}
		sqlEndpoint := "/_sql?format=json"
		if e.isOpenSearch() {
			sqlEndpoint = "/_plugins/_sql?format=json"
		}
		respBytes, statusCode, err := e.doRequest(ctx, http.MethodPost, sqlEndpoint, sqlPayload)
		if err != nil && !e.isOpenSearch() && (statusCode == http.StatusNotFound || statusCode == http.StatusBadRequest || statusCode == http.StatusMethodNotAllowed) {
			if fallbackBytes, _, fallbackErr := e.doRequest(ctx, http.MethodPost, "/_plugins/_sql?format=json", sqlPayload); fallbackErr == nil {
				respBytes = fallbackBytes
				err = nil
			}
		}
		if err != nil {
			return nil, err
		}
		if res, ok := parseESQLOrSQLColumnsResult(req.ExecutionID, respBytes, time.Since(start).Milliseconds()); ok {
			return res, nil
		}
	}

	// 4b. ES|QL piped query syntax: FROM <index> | WHERE ... | STATS ... | SORT ... | LIMIT ...
	if esqlStartRegex.MatchString(rawSQL) {
		esqlPayload := map[string]any{
			"query": strings.TrimRight(rawSQL, ";"),
		}
		respBytes, _, err := e.doRequest(ctx, http.MethodPost, "/_query?format=json", esqlPayload)
		if err != nil {
			return nil, err
		}
		if res, ok := parseESQLOrSQLColumnsResult(req.ExecutionID, respBytes, time.Since(start).Milliseconds()); ok {
			return res, nil
		}
	}

	// 5. Kibana DevTools HTTP syntax: GET/POST/PUT/DELETE/PATCH/HEAD /path [\n {json}]
	if match := httpCmdRegex.FindStringSubmatch(rawSQL); len(match) >= 3 {
		method := strings.ToUpper(match[1])
		path := match[2]
		bodyStr := strings.TrimSpace(match[3])
		var bodyArg any
		if bodyStr != "" {
			bodyArg = bodyStr
		}
		respBytes, statusCode, err := e.doRequest(ctx, method, path, bodyArg)
		if err != nil {
			return nil, err
		}
		if method == http.MethodHead {
			return &driver.QueryResult{
				ExecutionID:  req.ExecutionID,
				Columns:      []driver.ColumnMeta{{Name: "status", DataType: "string", RawType: "string"}},
				Rows:         [][]any{{fmt.Sprintf("HTTP %d OK", statusCode)}},
				RowsAffected: 1,
				ElapsedMs:    time.Since(start).Milliseconds(),
			}, nil
		}

		// Render JSON array responses (e.g. GET /_cat/indices?format=json) as tabular rows
		var arrResp []map[string]any
		if decodeJSONUseNumber(respBytes, &arrResp) == nil && len(arrResp) > 0 {
			return jsonArrayToQueryResult(req.ExecutionID, arrResp, time.Since(start).Milliseconds()), nil
		}

		// Render ES|QL or /_sql REST responses as tabular rows
		cleanPathLower := strings.ToLower(strings.SplitN(path, "?", 2)[0])
		if cleanPathLower == "/_query" || cleanPathLower == "/_sql" || cleanPathLower == "/_plugins/_sql" {
			if res, ok := parseESQLOrSQLColumnsResult(req.ExecutionID, respBytes, time.Since(start).Milliseconds()); ok {
				return res, nil
			}
		}

		// Render /_bulk responses as tabular action summary rows
		if isNDJSONPath(path) && strings.HasSuffix(cleanPathLower, "/_bulk") {
			if res, ok := parseESBulkResponseToQueryResult(req.ExecutionID, respBytes, time.Since(start).Milliseconds()); ok {
				return res, nil
			}
		}

		var searchResp esSearchResponse
		if decodeJSONUseNumber(respBytes, &searchResp) == nil && searchResp.Hits.Hits != nil {
			if len(searchResp.Hits.Hits) > 0 || len(searchResp.Aggregations) == 0 {
				idxName := ""
				cleanPath := strings.SplitN(strings.TrimPrefix(path, "/"), "?", 2)[0]
				segs := strings.Split(cleanPath, "/")
				if len(segs) >= 2 && segs[1] == "_search" {
					idxName = segs[0]
				}
				return e.hitsToQueryResult(ctx, req.ExecutionID, idxName, searchResp, 0, 0, time.Since(start).Milliseconds(), idxName != "" && !strings.Contains(idxName, ","), nil), nil
			}
			if len(searchResp.Aggregations) > 0 {
				if aggRes := parseESAggregationsToQueryResult(req.ExecutionID, searchResp.Aggregations, time.Since(start).Milliseconds()); aggRes != nil {
					return aggRes, nil
				}
			}
		}

		var pretty any
		display := string(respBytes)
		if decodeJSONUseNumber(respBytes, &pretty) == nil {
			if b, merr := json.MarshalIndent(pretty, "", "  "); merr == nil {
				display = string(b)
			}
		}
		return &driver.QueryResult{
			ExecutionID:  req.ExecutionID,
			Columns:      []driver.ColumnMeta{{Name: "response", DataType: "json", RawType: "json"}},
			Rows:         [][]any{{display}},
			RowsAffected: 1,
			ElapsedMs:    time.Since(start).Milliseconds(),
		}, nil
	}

	return nil, fmt.Errorf("unsupported Elasticsearch command (use SQL SELECT, SHOW INDICES, or HTTP syntax like 'POST /<index>/_search {...}')")
}

func parseESFieldValue(v any) any {
	if s, ok := v.(string); ok {
		trimmed := strings.TrimSpace(s)
		if (strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]")) ||
			(strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}")) {
			dec := json.NewDecoder(strings.NewReader(trimmed))
			dec.UseNumber()
			var parsed any
			if dec.Decode(&parsed) == nil {
				var trailing any
				if dec.Decode(&trailing) == io.EOF {
					return parsed
				}
			}
		}
	}
	return v
}

func cleanIDValue(v any) string {
	if v == nil {
		return ""
	}
	s := strings.TrimSpace(fmt.Sprintf("%v", v))
	if s == "" || s == "<nil>" {
		return ""
	}
	return s
}

func validateESPathSegment(seg, label string) error {
	if seg == "" || seg == "." || seg == ".." || strings.ContainsAny(seg, `/\`) {
		return fmt.Errorf("invalid Elasticsearch %s %q", label, seg)
	}
	return nil
}

func (e *ElasticsearchDriver) GenerateDMLPreview(database, schema, table string, changes []driver.RowChange) ([]string, error) {
	var statements []string
	for _, c := range changes {
		switch c.Type {
		case "insert":
			doc := make(map[string]any)
			var docID string
			for k, v := range c.Changes {
				if k == "_score" {
					continue
				}
				if k == "_id" {
					docID = cleanIDValue(v)
				} else {
					doc[k] = parseESFieldValue(v)
				}
			}
			b, _ := json.Marshal(doc)
			if docID != "" {
				if err := validateESPathSegment(table, "index"); err != nil {
					return nil, err
				}
				if err := validateESPathSegment(docID, "document _id"); err != nil {
					return nil, err
				}
				statements = append(statements, fmt.Sprintf("PUT /%s/_doc/%s?refresh=wait_for\n%s", url.PathEscape(table), url.PathEscape(docID), string(b)))
			} else {
				if err := validateESPathSegment(table, "index"); err != nil {
					return nil, err
				}
				statements = append(statements, fmt.Sprintf("POST /%s/_doc?refresh=wait_for\n%s", url.PathEscape(table), string(b)))
			}
		case "update":
			docID := cleanIDValue(c.PrimaryKey["_id"])
			if err := validateESPathSegment(table, "index"); err != nil {
				return nil, err
			}
			if err := validateESPathSegment(docID, "document _id"); err != nil {
				return nil, err
			}
			doc := make(map[string]any)
			for k, v := range c.Changes {
				if k != "_id" && k != "_score" {
					doc[k] = parseESFieldValue(v)
				}
			}
			b, _ := json.Marshal(map[string]any{"doc": doc})
			statements = append(statements, fmt.Sprintf("POST /%s/_update/%s?refresh=wait_for\n%s", url.PathEscape(table), url.PathEscape(docID), string(b)))
		case "delete":
			docID := cleanIDValue(c.PrimaryKey["_id"])
			if err := validateESPathSegment(table, "index"); err != nil {
				return nil, err
			}
			if err := validateESPathSegment(docID, "document _id"); err != nil {
				return nil, err
			}
			statements = append(statements, fmt.Sprintf("DELETE /%s/_doc/%s?refresh=wait_for", url.PathEscape(table), url.PathEscape(docID)))
		}
	}
	return statements, nil
}

func resolveChangeTargetIndex(defaultTable string, c driver.RowChange) (targetIdx string, explicit bool, err error) {
	idx := cleanIDValue(c.PrimaryKey["_index"])
	if idx == "" {
		idx = cleanIDValue(c.Changes["_index"])
	}
	if idx != "" {
		if err := validateESPathSegment(idx, "index"); err != nil {
			return "", false, err
		}
		return idx, true, nil
	}
	return defaultTable, false, nil
}

func (e *ElasticsearchDriver) ApplyChanges(ctx context.Context, database, schema, table string, changes []driver.RowChange) (int64, error) {
	e.mu.Lock()
	ro := e.readOnly
	e.mu.Unlock()
	if ro {
		return 0, fmt.Errorf("connection is in read-only mode")
	}
	if len(changes) == 0 {
		return 0, nil
	}
	if err := validateESPathSegment(table, "index"); err != nil {
		return 0, err
	}

	// Use Elasticsearch Bulk API when applying multiple row changes for high performance
	if len(changes) > 1 {
		var ndjson bytes.Buffer
		var expectedOps int64
		allExplicitIndex := true
		for _, c := range changes {
			targetIdx, explicitIdx, err := resolveChangeTargetIndex(table, c)
			if err != nil {
				return 0, err
			}
			if !explicitIdx {
				allExplicitIndex = false
			}
			switch c.Type {
			case "insert":
				doc := make(map[string]any)
				var docID string
				for k, v := range c.Changes {
					if k == "_score" || k == "_index" {
						continue
					}
					if k == "_id" {
						docID = cleanIDValue(v)
					} else {
						doc[k] = parseESFieldValue(v)
					}
				}
				meta := map[string]any{}
				if explicitIdx {
					meta["_index"] = targetIdx
				}
				if docID != "" {
					if err := validateESPathSegment(docID, "document _id"); err != nil {
						return 0, err
					}
					meta["_id"] = docID
				}
				metaLine, _ := json.Marshal(map[string]any{"index": meta})
				docLine, _ := json.Marshal(doc)
				ndjson.Write(metaLine)
				ndjson.WriteByte('\n')
				ndjson.Write(docLine)
				ndjson.WriteByte('\n')
				expectedOps++

			case "update":
				docID := cleanIDValue(c.PrimaryKey["_id"])
				if err := validateESPathSegment(docID, "document _id"); err != nil {
					return 0, err
				}
				doc := make(map[string]any)
				for k, v := range c.Changes {
					if k != "_id" && k != "_score" && k != "_index" {
						doc[k] = parseESFieldValue(v)
					}
				}
				if len(doc) == 0 {
					continue
				}
				meta := map[string]any{"_id": docID}
				if explicitIdx {
					meta["_index"] = targetIdx
				}
				metaLine, _ := json.Marshal(map[string]any{"update": meta})
				docLine, _ := json.Marshal(map[string]any{"doc": doc})
				ndjson.Write(metaLine)
				ndjson.WriteByte('\n')
				ndjson.Write(docLine)
				ndjson.WriteByte('\n')
				expectedOps++

			case "delete":
				docID := cleanIDValue(c.PrimaryKey["_id"])
				if err := validateESPathSegment(docID, "document _id"); err != nil {
					return 0, err
				}
				meta := map[string]any{"_id": docID}
				if explicitIdx {
					meta["_index"] = targetIdx
				}
				metaLine, _ := json.Marshal(map[string]any{"delete": meta})
				ndjson.Write(metaLine)
				ndjson.WriteByte('\n')
				expectedOps++
			}
		}

		if expectedOps == 0 {
			return 0, nil
		}

		bulkPath := fmt.Sprintf("/%s/_bulk?refresh=wait_for", url.PathEscape(table))
		if allExplicitIndex && strings.ContainsAny(table, ",*") {
			bulkPath = "/_bulk?refresh=wait_for"
		}
		respBytes, _, err := e.doRequest(ctx, http.MethodPost, bulkPath, ndjson.Bytes())
		if err != nil {
			return 0, err
		}

		var bulkResp struct {
			Errors bool `json:"errors"`
			Items  []map[string]struct {
				ID     string `json:"_id"`
				Status int    `json:"status"`
				Result string `json:"result"`
				Error  *struct {
					Type   string `json:"type"`
					Reason string `json:"reason"`
				} `json:"error,omitempty"`
			} `json:"items"`
		}
		if json.Unmarshal(respBytes, &bulkResp) == nil {
			var succeeded int64
			var firstErr string
			for _, item := range bulkResp.Items {
				for action, opRes := range item {
					switch {
					case opRes.Error != nil:
						if firstErr == "" {
							firstErr = fmt.Sprintf("%s: %s", opRes.Error.Type, opRes.Error.Reason)
						}
					case opRes.Status == http.StatusNotFound || opRes.Result == "not_found":
						if firstErr == "" {
							firstErr = fmt.Sprintf("%s %q: document not found in index %q (404)", action, opRes.ID, table)
						}
					case opRes.Status >= 400:
						if firstErr == "" {
							firstErr = fmt.Sprintf("%s %q failed with status %d", action, opRes.ID, opRes.Status)
						}
					default:
						succeeded++
					}
				}
			}
			if firstErr != "" {
				return succeeded, fmt.Errorf("elasticsearch bulk error: %s", firstErr)
			}
			if bulkResp.Errors {
				return succeeded, fmt.Errorf("elasticsearch bulk request reported errors")
			}
		}
		return expectedOps, nil
	}

	var totalAffected int64
	for _, c := range changes {
		targetIdx, _, err := resolveChangeTargetIndex(table, c)
		if err != nil {
			return totalAffected, err
		}
		switch c.Type {
		case "insert":
			doc := make(map[string]any)
			var docID string
			for k, v := range c.Changes {
				if k == "_score" || k == "_index" {
					continue
				}
				if k == "_id" {
					docID = cleanIDValue(v)
				} else {
					doc[k] = parseESFieldValue(v)
				}
			}
			if docID != "" {
				if err := validateESPathSegment(docID, "document _id"); err != nil {
					return totalAffected, err
				}
				path := fmt.Sprintf("/%s/_doc/%s?refresh=wait_for", url.PathEscape(targetIdx), url.PathEscape(docID))
				if _, _, err := e.doRequest(ctx, http.MethodPut, path, doc); err != nil {
					return totalAffected, err
				}
			} else {
				path := fmt.Sprintf("/%s/_doc?refresh=wait_for", url.PathEscape(targetIdx))
				if _, _, err := e.doRequest(ctx, http.MethodPost, path, doc); err != nil {
					return totalAffected, err
				}
			}
			totalAffected++

		case "update":
			docID := cleanIDValue(c.PrimaryKey["_id"])
			if err := validateESPathSegment(docID, "document _id"); err != nil {
				return totalAffected, err
			}
			doc := make(map[string]any)
			for k, v := range c.Changes {
				if k != "_id" && k != "_score" && k != "_index" {
					doc[k] = parseESFieldValue(v)
				}
			}
			if len(doc) > 0 {
				path := fmt.Sprintf("/%s/_update/%s?refresh=wait_for", url.PathEscape(targetIdx), url.PathEscape(docID))
				respBytes, status, err := e.doRequest(ctx, http.MethodPost, path, map[string]any{"doc": doc})
				if err != nil {
					if status == http.StatusNotFound {
						return totalAffected, fmt.Errorf("document %q not found in index %q: %w", docID, targetIdx, err)
					}
					return totalAffected, err
				}
				var res struct {
					Result string `json:"result"`
				}
				if json.Unmarshal(respBytes, &res) == nil && res.Result == "not_found" {
					return totalAffected, fmt.Errorf("document %q not found in index %q", docID, targetIdx)
				}
				totalAffected++
			}

		case "delete":
			docID := cleanIDValue(c.PrimaryKey["_id"])
			if err := validateESPathSegment(docID, "document _id"); err != nil {
				return totalAffected, err
			}
			path := fmt.Sprintf("/%s/_doc/%s?refresh=wait_for", url.PathEscape(targetIdx), url.PathEscape(docID))
			respBytes, status, err := e.doRequest(ctx, http.MethodDelete, path, nil)
			if err != nil {
				if status == http.StatusNotFound {
					return totalAffected, fmt.Errorf("document %q not found in index %q: %w", docID, targetIdx, err)
				}
				return totalAffected, err
			}
			var res struct {
				Result string `json:"result"`
			}
			if json.Unmarshal(respBytes, &res) == nil && res.Result == "not_found" {
				return totalAffected, fmt.Errorf("document %q not found in index %q", docID, targetIdx)
			}
			totalAffected++
		}
	}
	return totalAffected, nil
}
