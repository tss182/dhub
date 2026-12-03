package mongodb

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"dhub/internal/driver"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

func TestStripCollectionAndFieldQuotes(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{`"users"`, "users"},
		{"`users`", "users"},
		{"[users]", "users"},
		{`'users'`, "users"},
		{`mydb."users"`, "users"},
		{"mydb.users", "users"},
	}

	for _, tt := range tests {
		got := stripCollectionName(tt.input)
		if got != tt.expected {
			t.Errorf("stripCollectionName(%q) = %q; want %q", tt.input, got, tt.expected)
		}
	}
}

func TestParseWhereClause(t *testing.T) {
	w1, err := parseWhereClause("name = 'Alice'")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if w1["name"] != "Alice" {
		t.Errorf("expected Alice, got %v", w1["name"])
	}

	w2, err := parseWhereClause("age = 25")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if w2["age"] != int64(25) {
		t.Errorf("expected 25, got %v", w2["age"])
	}

	w3, err := parseWhereClause(`{"status": "active"}`)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if w3["status"] != "active" {
		t.Errorf("expected active, got %v", w3["status"])
	}

	// OR / IN / IS NOT NULL / BETWEEN
	w4, err := parseWhereClause("status IN ('active', 'pending') AND deleted_at IS NULL")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := w4["status"].(bson.M); !ok {
		t.Fatalf("expected bson.M for IN clause, got %T", w4["status"])
	}
	if _, hasDeleted := w4["deleted_at"]; !hasDeleted {
		t.Errorf("expected deleted_at key in parsed filter")
	}

	w5, err := parseWhereClause("(role = 'admin' OR role = 'owner')")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := w5["$or"]; !ok {
		t.Errorf("expected $or branch, got %v", w5)
	}

	w6, err := parseWhereClause("score BETWEEN 10 AND 50")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cond, ok := w6["score"].(bson.M); !ok || cond["$gte"] != int64(10) || cond["$lte"] != int64(50) {
		t.Errorf("unexpected BETWEEN filter: %v", w6)
	}
}

func TestParseOrderByClause(t *testing.T) {
	sortDoc := parseOrderByClause("profile.age DESC, name ASC")
	if len(sortDoc) != 2 {
		t.Fatalf("expected 2 sort keys, got %d", len(sortDoc))
	}
	if sortDoc[0].Key != "profile.age" || sortDoc[0].Value != int32(-1) {
		t.Errorf("unexpected first sort key: %+v", sortDoc[0])
	}
	if sortDoc[1].Key != "name" || sortDoc[1].Value != int32(1) {
		t.Errorf("unexpected second sort key: %+v", sortDoc[1])
	}
}

func TestParseID(t *testing.T) {
	hex := "507f1f77bcf86cd799439011"
	oid := parseID(hex)
	if _, ok := oid.(primitive.ObjectID); !ok {
		t.Errorf("expected primitive.ObjectID, got %T", oid)
	}

	withWrapper := `ObjectId("507f1f77bcf86cd799439011")`
	oid2 := parseID(withWrapper)
	if _, ok := oid2.(primitive.ObjectID); !ok {
		t.Errorf("expected primitive.ObjectID, got %T", oid2)
	}

	normalStr := "user_123"
	s := parseID(normalStr)
	if s != "user_123" {
		t.Errorf("expected user_123, got %v", s)
	}

	dec, _ := primitive.ParseDecimal128("123.45")
	if got := parseID(dec); got != dec {
		t.Errorf("expected Decimal128 preserved, got %T", got)
	}
	if got := parseID(int64(9007199254740993)); got != int64(9007199254740993) {
		t.Errorf("expected int64 preserved, got %T", got)
	}
}

func TestResolveIDFilterValueLosslessTypes(t *testing.T) {
	// ObjectId
	oidVal := resolveIDFilterValue("507f1f77bcf86cd799439011", "objectId")
	if _, ok := oidVal.(primitive.ObjectID); !ok {
		t.Errorf("expected primitive.ObjectID, got %T", oidVal)
	}

	// UUID via typeHint and via wrapper
	uuidStr := "550e8400-e29b-41d4-a716-446655440000"
	uuidVal := resolveIDFilterValue(uuidStr, "uuid")
	if bin, ok := uuidVal.(primitive.Binary); !ok || bin.Subtype != 4 || len(bin.Data) != 16 {
		t.Errorf("expected UUID primitive.Binary(subtype=4, len=16), got %T(%+v)", uuidVal, uuidVal)
	}
	uuidWrapped := resolveIDFilterValue(`UUID("550e8400-e29b-41d4-a716-446655440000")`, "")
	if bin, ok := uuidWrapped.(primitive.Binary); !ok || bin.Subtype != 4 || len(bin.Data) != 16 {
		t.Errorf("expected wrapped UUID primitive.Binary, got %T(%+v)", uuidWrapped, uuidWrapped)
	}

	// Int64 (beyond JS safe integer)
	longVal := resolveIDFilterValue("9007199254740993", "long")
	if n, ok := longVal.(int64); !ok || n != 9007199254740993 {
		t.Errorf("expected int64(9007199254740993), got %T(%v)", longVal, longVal)
	}
	longFromFloat := resolveIDFilterValue(float64(42), "long")
	if n, ok := longFromFloat.(int64); !ok || n != 42 {
		t.Errorf("expected int64(42), got %T(%v)", longFromFloat, longFromFloat)
	}

	// Decimal128
	decVal := resolveIDFilterValue("99.95", "decimal")
	if _, ok := decVal.(primitive.Decimal128); !ok {
		t.Errorf("expected primitive.Decimal128, got %T", decVal)
	}

	// String (even 24-hex when typeHint is explicitly string)
	strVal := resolveIDFilterValue("507f1f77bcf86cd799439011", "string")
	if s, ok := strVal.(string); !ok || s != "507f1f77bcf86cd799439011" {
		t.Errorf("expected string preserved when typeHint=string, got %T(%v)", strVal, strVal)
	}
}

func TestBsonValueToCleanValue(t *testing.T) {
	nestedD := primitive.D{
		{Key: "city", Value: "Jakarta"},
		{Key: "zip", Value: int32(10110)},
	}
	cleaned := bsonValueToCleanValue(nestedD)
	m, ok := cleaned.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any, got %T", cleaned)
	}
	if m["city"] != "Jakarta" || m["zip"] != int32(10110) {
		t.Errorf("unexpected cleaned primitive.D: %v", m)
	}

	if bsonValueToCleanValue(math.NaN()) != "NaN" {
		t.Errorf("expected NaN string for math.NaN()")
	}
	if bsonValueToCleanValue(math.Inf(1)) != "Infinity" {
		t.Errorf("expected Infinity string for +Inf")
	}
}

func TestCoerceValueForBson(t *testing.T) {
	dt := coerceValueForBson("2026-01-15T10:00:00Z", "date")
	if _, ok := dt.(primitive.DateTime); !ok {
		t.Errorf("expected primitive.DateTime, got %T", dt)
	}
	dec := coerceValueForBson("123.45", "decimal")
	if _, ok := dec.(primitive.Decimal128); !ok {
		t.Errorf("expected primitive.Decimal128, got %T", dec)
	}
	num := coerceValueForBson("42", "int")
	if n32, ok := num.(int32); !ok || n32 != 42 {
		t.Errorf("expected int32(42), got %T(%v)", num, num)
	}
}

func TestNormalizeMongoShellJSON(t *testing.T) {
	in := `{ _id: ObjectId('507f1f77bcf86cd799439011'), name: 'Alice', createdAt: ISODate("2026-01-01T00:00:00Z"), tag: /^admin/i, }`
	out := normalizeMongoShellJSON(in)
	var doc bson.M
	if err := bson.UnmarshalExtJSON([]byte(out), false, &doc); err != nil {
		t.Fatalf("normalized shell JSON failed UnmarshalExtJSON: %v (output=%s)", err, out)
	}
	if doc["name"] != "Alice" {
		t.Errorf("expected name Alice, got %v", doc["name"])
	}
	if _, ok := doc["_id"].(primitive.ObjectID); !ok {
		t.Errorf("expected ObjectID, got %T", doc["_id"])
	}
	if _, ok := doc["createdAt"].(primitive.DateTime); !ok {
		t.Errorf("expected DateTime, got %T", doc["createdAt"])
	}
}

func TestShellParser(t *testing.T) {
	script := `
use analytics;
show collections;
db.getCollection("user.events").find({ active: true }).sort({ ts: -1 }).limit(10);
`
	stmts := splitMongoShellStatements(script)
	if len(stmts) != 3 {
		t.Fatalf("expected 3 statements, got %d: %v", len(stmts), stmts)
	}

	p0, err := parseMongoStatement(stmts[0])
	if err != nil || p0.kind != stmtUseDB || p0.target != "analytics" {
		t.Fatalf("unexpected stmt 0: %+v, err=%v", p0, err)
	}

	p1, err := parseMongoStatement(stmts[1])
	if err != nil || p1.kind != stmtShow || p1.target != "collections" {
		t.Fatalf("unexpected stmt 1: %+v, err=%v", p1, err)
	}

	p2, err := parseMongoStatement(stmts[2])
	if err != nil || p2.kind != stmtCollMethod || p2.target != "user.events" || len(p2.calls) != 3 {
		t.Fatalf("unexpected stmt 2: %+v, err=%v", p2, err)
	}
}

func TestDocsToQueryResult(t *testing.T) {
	oid, _ := primitive.ObjectIDFromHex("507f1f77bcf86cd799439011")
	doc1 := bson.M{
		"_id":     oid,
		"name":    "Alice",
		"age":     int32(28),
		"profile": primitive.D{{Key: "tier", Value: "pro"}},
	}
	doc2 := bson.M{
		"_id":   "custom_id",
		"name":  "Bob",
		"email": "bob@example.com",
	}

	qr := docsToQueryResult([]bson.M{doc1, doc2}, 10*time.Millisecond, true)
	if len(qr.Rows) != 2 {
		t.Fatalf("expected 2 rows, got %d", len(qr.Rows))
	}
	if !qr.HasMore {
		t.Errorf("expected HasMore=true")
	}
	if qr.Columns[0].Name != "_id" || !qr.Columns[0].IsPrimaryKey {
		t.Errorf("expected first column to be _id PK, got %+v", qr.Columns[0])
	}
	if qr.Rows[0][0] != "507f1f77bcf86cd799439011" {
		t.Errorf("expected hex id string, got %v", qr.Rows[0][0])
	}
}

func TestGenerateDMLPreview(t *testing.T) {
	drv := &MongoDBDriver{}

	changes := []driver.RowChange{
		{
			Type: "insert",
			Changes: map[string]any{
				"name": "Charlie",
				"age":  35,
			},
		},
		{
			Type: "update",
			PrimaryKey: map[string]any{
				"_id": "507f1f77bcf86cd799439011",
			},
			Changes: map[string]any{
				"name":       "Charlie Updated",
				"deprecated": nil,
			},
		},
		{
			Type: "delete",
			PrimaryKey: map[string]any{
				"_id": "507f1f77bcf86cd799439011",
			},
		},
	}

	stmts, err := drv.GenerateDMLPreview("mydb", "mydb", "users", changes)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(stmts) != 3 {
		t.Fatalf("expected 3 statements, got %d", len(stmts))
	}
	if !strings.HasPrefix(stmts[0], "db.users.insertOne(") {
		t.Errorf("statement 0 mismatch: %s", stmts[0])
	}
	if !strings.HasPrefix(stmts[1], "db.users.updateOne(") || !strings.Contains(stmts[1], "deprecated: null") {
		t.Errorf("statement 1 mismatch (expected deprecated: null): %s", stmts[1])
	}
	if !strings.HasPrefix(stmts[2], "db.users.deleteOne(") {
		t.Errorf("statement 2 mismatch: %s", stmts[2])
	}
}

func TestReadShellStringUnicodeAndHex(t *testing.T) {
	got, next := readShellString(`"\u0024out \x41 \uD83D\uDE00\b\f"`, 0)
	want := "$out A 😀\b\f"
	if got != want {
		t.Fatalf("readShellString = %q, want %q (next=%d)", got, want, next)
	}
}

func TestMongoReadOnlyBypassVectors(t *testing.T) {
	for _, stmt := range []string{
		`db.orders.aggregate([{ "\u0024out": "dump" }])`,
		`db.runCommand({ explain: { findAndModify: "users", remove: true } })`,
	} {
		if driver.IsReadOnlySafeMongoQuery(stmt) {
			t.Errorf("expected IsReadOnlySafeMongoQuery to block %q", stmt)
		}
	}
}

func TestMongoPseudoSQLRejectsJoinAndGroupBy(t *testing.T) {
	drv := &MongoDBDriver{defaultDB: "test"}
	for _, q := range []string{
		"SELECT * FROM users JOIN orders ON users.id = orders.uid",
		"SELECT dept, COUNT(*) FROM users GROUP BY dept",
	} {
		if _, err := drv.executePseudoSQL(context.Background(), "test", driver.QueryRequest{SQL: q}, time.Now()); err == nil {
			t.Errorf("expected executePseudoSQL to reject %q", q)
		}
	}
}

func TestRegexLiteralsInParenAndArgParsing(t *testing.T) {
	s := `db.users.find({ name: /foo(bar,baz)/i }, { _id: 1 })`
	openIdx := strings.IndexByte(s, '(')
	closeIdx := findMatchingParen(s, openIdx)
	if closeIdx != len(s)-1 {
		t.Fatalf("findMatchingParen = %d, want %d", closeIdx, len(s)-1)
	}

	args := splitTopLevelArgs(s[openIdx+1 : closeIdx])
	if len(args) != 2 {
		t.Fatalf("splitTopLevelArgs got %d args: %v", len(args), args)
	}
	if args[0] != `{ name: /foo(bar,baz)/i }` {
		t.Errorf("args[0] = %q", args[0])
	}
	if args[1] != `{ _id: 1 }` {
		t.Errorf("args[1] = %q", args[1])
	}

	// Top-level regex argument containing parens and commas, plus division operator
	rawArgs := `/foo(bar,baz)/i, [/a(1,2)/g, /b(3)/], 10 / 2`
	parts := splitTopLevelArgs(rawArgs)
	if len(parts) != 3 {
		t.Fatalf("splitTopLevelArgs(%q) got %d parts: %v", rawArgs, len(parts), parts)
	}
	if parts[0] != `/foo(bar,baz)/i` || parts[1] != `[/a(1,2)/g, /b(3)/]` || parts[2] != `10 / 2` {
		t.Errorf("unexpected parts: %v", parts)
	}

	// Unbalanced paren inside regex must not confuse findMatchingParen
	unbalanced := `find(/unclosed(paren,here/i)`
	uOpen := strings.IndexByte(unbalanced, '(')
	uClose := findMatchingParen(unbalanced, uOpen)
	if uClose != len(unbalanced)-1 {
		t.Fatalf("findMatchingParen(%q) = %d, want %d", unbalanced, uClose, len(unbalanced)-1)
	}
}

func TestAggregateLimitPlusOneHasMore(t *testing.T) {
	basePipeline := bson.A{bson.D{{Key: "$match", Value: bson.D{{Key: "active", Value: true}}}}}
	withLimit := prepareAggregatePipeline(basePipeline, 2)
	if len(withLimit) != 2 {
		t.Fatalf("expected 2 stages, got %d", len(withLimit))
	}
	if len(basePipeline) != 1 {
		t.Fatalf("prepareAggregatePipeline mutated input pipeline")
	}

	outPipeline := bson.A{bson.D{{Key: "$out", Value: "target"}}}
	if got := prepareAggregatePipeline(outPipeline, 2); len(got) != 1 {
		t.Fatalf("expected $out pipeline not to append $limit, got %d stages", len(got))
	}

	// 3 docs returned when limit=2 -> 2 docs + HasMore=true
	curMore, err := mongo.NewCursorFromDocuments([]any{
		bson.M{"_id": int32(1)},
		bson.M{"_id": int32(2)},
		bson.M{"_id": int32(3)},
	}, nil, nil)
	if err != nil {
		t.Fatalf("NewCursorFromDocuments failed: %v", err)
	}
	docs, hasMore, err := readCursorWithLimit(context.Background(), curMore, 2)
	if err != nil {
		t.Fatalf("readCursorWithLimit failed: %v", err)
	}
	if len(docs) != 2 || !hasMore {
		t.Errorf("got len=%d hasMore=%v; want len=2 hasMore=true", len(docs), hasMore)
	}

	// 2 docs returned when limit=2 -> 2 docs + HasMore=false
	curExact, err := mongo.NewCursorFromDocuments([]any{
		bson.M{"_id": int32(1)},
		bson.M{"_id": int32(2)},
	}, nil, nil)
	if err != nil {
		t.Fatalf("NewCursorFromDocuments failed: %v", err)
	}
	docs, hasMore, err = readCursorWithLimit(context.Background(), curExact, 2)
	if err != nil {
		t.Fatalf("readCursorWithLimit failed: %v", err)
	}
	if len(docs) != 2 || hasMore {
		t.Errorf("got len=%d hasMore=%v; want len=2 hasMore=false", len(docs), hasMore)
	}
}

func TestParseWhereClause_NeverFailsOpen(t *testing.T) {
	malformed := []string{
		"{ bad",
		`{ "role": "admin"`,
		`{ "role": }`,
		"status ===",
		"a = 1 OR",
		"a = 1 AND",
		"???",
		"(role = 'admin'",
		"role = 'admin')",
		"status IN ('a', 'b'",
		"score BETWEEN 10",
		"name IS",
		"= 'Alice'",
		"a = 1 b = 2",
	}
	for _, expr := range malformed {
		filter, err := parseWhereClause(expr)
		if err == nil {
			t.Errorf("parseWhereClause(%q) unexpectedly succeeded with %v; want error", expr, filter)
		}
	}
}

func TestSplitMongoShellStatements_Comments(t *testing.T) {
	// Standard JS // and /* */ comments
	stmts1 := splitMongoShellStatements("// header comment\n/* block\n   comment */\nshow collections;\n")
	if len(stmts1) != 1 || stmts1[0] != "show collections" {
		t.Fatalf("unexpected statements for JS comments: %#v", stmts1)
	}

	// Legacy SQL-style -- comments from older saved consoles
	stmts2 := splitMongoShellStatements("-- MongoDB Query Console\n  -- indented comment\n--\nshow collections;\n")
	if len(stmts2) != 1 || stmts2[0] != "show collections" {
		t.Fatalf("unexpected statements for legacy -- comments: %#v", stmts2)
	}

	// Ensure -- inside strings or JS decrement --x is not treated as comment
	stmts3 := splitMongoShellStatements("db.items.find({ note: \"-- not a comment\" });\n")
	if len(stmts3) != 1 || !strings.Contains(stmts3[0], "-- not a comment") {
		t.Fatalf("string with -- was corrupted: %#v", stmts3)
	}
}
