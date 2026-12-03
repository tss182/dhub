package services

import (
	"encoding/json"
	"strings"
	"testing"

	"dhub/internal/driver"
)

func TestSchemaDiffMySQL_BitDefaultAndColumnCollation(t *testing.T) {
	bitCol := driver.ColumnMeta{
		Name:         "is_active",
		DataType:     "bit(1)",
		IsNullable:   false,
		DefaultKind:  "literal",
		DefaultValue: "b'1'",
	}
	def := buildMySQLColumnDefinition("mysql", bitCol)
	if !strings.Contains(def, "DEFAULT b'1'") || strings.Contains(def, "'b''1'''") {
		t.Fatalf("unexpected BIT default DDL: %s", def)
	}

	bit0bCol := driver.ColumnMeta{
		Name:         "flags",
		DataType:     "bit(4)",
		IsNullable:   true,
		DefaultKind:  "literal",
		DefaultValue: "0b1010",
	}
	def0b := buildMySQLColumnDefinition("mariadb", bit0bCol)
	if !strings.Contains(def0b, "DEFAULT 0b1010") {
		t.Fatalf("unexpected 0b BIT default DDL: %s", def0b)
	}

	strCol := driver.ColumnMeta{
		Name:         "note",
		DataType:     "varchar(100)",
		IsNullable:   true,
		DefaultKind:  "literal",
		DefaultValue: "line1\nline2",
		Comment:      "user's\tnote",
	}
	strDef := buildMySQLColumnDefinition("mysql", strCol)
	if !strings.Contains(strDef, `DEFAULT 'line1\nline2'`) {
		t.Fatalf("expected MySQLString escaped newline in default, got: %s", strDef)
	}
	if !strings.Contains(strDef, `COMMENT 'user\'s`) {
		t.Fatalf("expected MySQLString escaped quote in comment, got: %s", strDef)
	}

	// Table default collation should be omitted; cross-engine standard collation should not diff.
	srcCol := driver.ColumnMeta{
		Name:         "title",
		DataType:     "varchar(255)",
		IsNullable:   false,
		CharacterSet: "utf8mb4",
		Collation:    "utf8mb4_0900_ai_ci",
	}
	dstCol := driver.ColumnMeta{
		Name:         "title",
		DataType:     "varchar(255)",
		IsNullable:   false,
		CharacterSet: "utf8mb4",
		Collation:    "utf8mb4_uca1400_ai_ci",
	}
	if columnsDifferWithOpts("mariadb", srcCol, dstCol, "utf8mb4_0900_ai_ci", "utf8mb4_uca1400_ai_ci", true) {
		t.Fatalf("expected cross-engine default collations not to differ")
	}
	crossDef := buildMySQLColumnDefinitionWithOpts("mariadb", srcCol, "", true)
	if strings.Contains(crossDef, "utf8mb4_0900_ai_ci") {
		t.Fatalf("expected cross-engine standard collation to be omitted, got: %s", crossDef)
	}

	// Case-sensitive (_bin) collation must still be preserved and detected.
	binCol := driver.ColumnMeta{
		Name:         "code",
		DataType:     "varchar(64)",
		IsNullable:   false,
		CharacterSet: "utf8mb4",
		Collation:    "utf8mb4_bin",
	}
	binDef := buildMySQLColumnDefinitionWithOpts("mariadb", binCol, "utf8mb4_0900_ai_ci", true)
	if !strings.Contains(binDef, "COLLATE utf8mb4_bin") {
		t.Fatalf("expected case-sensitive _bin collation to be preserved, got: %s", binDef)
	}
}

func TestSchemaDiffMySQL_FulltextPrefixDescAndFunctionalIndexModify(t *testing.T) {
	ftIdx := driver.IndexMeta{
		Name:    "ft_body",
		Columns: []string{"body"},
		Type:    "FULLTEXT",
	}
	ftSQL := buildMySQLCreateIndexSQL("mysql", "`app_db`.`posts`", ftIdx)
	if ftSQL != "CREATE FULLTEXT INDEX `ft_body` ON `app_db`.`posts` (`body`);" {
		t.Fatalf("unexpected FULLTEXT index DDL: %s", ftSQL)
	}

	funcIdx := driver.IndexMeta{
		Name:    "idx_email_lower",
		Columns: []string{"(lower(email))"},
	}
	funcSQL := buildMySQLCreateIndexSQL("mysql", "`app_db`.`users`", funcIdx)
	if funcSQL != "CREATE INDEX `idx_email_lower` ON `app_db`.`users` ((lower(email)));" {
		t.Fatalf("unexpected functional index DDL: %s", funcSQL)
	}

	visible := false
	prefixDescIdx := driver.IndexMeta{
		Name:       "uq_name_desc",
		Columns:    []string{"name", "created_at"},
		IsUnique:   true,
		SubParts:   []int{100, 0},
		Descending: []bool{false, true},
		IsVisible:  &visible,
	}
	mysqlMod := buildMySQLModifyIndexSQL("mysql", "`app_db`.`users`", "uq_name_desc", prefixDescIdx)
	if mysqlMod != "ALTER TABLE `app_db`.`users` DROP INDEX `uq_name_desc`, ADD UNIQUE INDEX `uq_name_desc` (`name`(100), `created_at` DESC) INVISIBLE;" {
		t.Fatalf("unexpected MySQL modified index DDL: %s", mysqlMod)
	}
	mariaMod := buildMySQLModifyIndexSQL("mariadb", "`app_db`.`users`", "uq_name_desc", prefixDescIdx)
	if !strings.HasSuffix(mariaMod, " IGNORED;") {
		t.Fatalf("expected IGNORED for MariaDB invisible index, got: %s", mariaMod)
	}

	if !indexesDiffer("mysql", driver.IndexMeta{Name: "i1", Columns: []string{"name"}, Type: "BTREE"}, ftIdx) {
		t.Fatalf("expected BTREE vs FULLTEXT index to differ")
	}
}

func TestSchemaDiffMySQL_ModifiedViewAddsOrReplace(t *testing.T) {
	raw := "CREATE ALGORITHM=UNDEFINED SQL SECURITY DEFINER VIEW `v_active` AS select 1 AS `a`"
	got := ensureMySQLCreateOrReplaceView(raw)
	if !strings.HasPrefix(got, "CREATE OR REPLACE ALGORITHM=UNDEFINED") {
		t.Fatalf("expected CREATE OR REPLACE prefix, got: %s", got)
	}
	already := "CREATE OR REPLACE VIEW `v_active` AS select 1"
	if got2 := ensureMySQLCreateOrReplaceView(already); got2 != already {
		t.Fatalf("expected idempotent CREATE OR REPLACE, got: %s", got2)
	}
}

func TestSchemaDiffQualifyDiffTable_MySQLMariaDB(t *testing.T) {
	if got := qualifyDiffTable("mysql", "app_db", "users"); got != "`app_db`.`users`" {
		t.Fatalf("unexpected MySQL qualified table: %s", got)
	}
	if got := qualifyDiffTable("mariadb", "app_db", "seq_orders"); got != "`app_db`.`seq_orders`" {
		t.Fatalf("unexpected MariaDB qualified sequence: %s", got)
	}
}

func TestSchemaDiffES_KeywordSubfieldAndNestedProperty(t *testing.T) {
	// 1. text column with .keyword in Comment
	col := driver.ColumnMeta{
		Name:     "title",
		DataType: "text",
		Comment:  "multi-field: .keyword",
	}
	mapping := buildESFieldMappingFromColumn(col)
	fields, ok := mapping["fields"].(map[string]any)
	if !ok || fields["keyword"] == nil {
		t.Fatalf("expected .keyword subfield in ES mapping, got: %+v", mapping)
	}

	// 2. dotted nested field path
	props := make(map[string]any)
	setNestedESProperty(props, "user.name", buildESFieldMappingFromColumn(col))
	userObj, ok := props["user"].(map[string]any)
	if !ok {
		t.Fatalf("expected nested user object, got: %+v", props)
	}
	userProps, ok := userObj["properties"].(map[string]any)
	if !ok || userProps["name"] == nil {
		t.Fatalf("expected user.properties.name, got: %+v", userObj)
	}

	// 3. SQL-to-Elasticsearch migration produces valid PUT /tbl JSON
	sqlCols := []driver.ColumnMeta{
		{Name: "id", DataType: "bigint"},
		{Name: "email", DataType: "varchar(255)", Comment: "multi-field: .keyword"},
		{Name: "created_at", DataType: "timestamptz"},
	}
	mig := buildElasticsearchIndexMigrationFromColumns("users", sqlCols)
	if !strings.HasPrefix(mig, "PUT /users\n") {
		t.Fatalf("expected PUT /users prefix, got: %s", mig)
	}
	jsonPart := strings.TrimPrefix(mig, "PUT /users\n")
	var parsed map[string]any
	if err := json.Unmarshal([]byte(jsonPart), &parsed); err != nil {
		t.Fatalf("expected valid JSON body, got error %v: %s", err, jsonPart)
	}
	mappings := parsed["mappings"].(map[string]any)
	mProps := mappings["properties"].(map[string]any)
	if mProps["id"].(map[string]any)["type"] != "long" {
		t.Fatalf("expected bigint -> long, got: %+v", mProps["id"])
	}
	if mProps["created_at"].(map[string]any)["type"] != "date" {
		t.Fatalf("expected timestamptz -> date, got: %+v", mProps["created_at"])
	}
}

func TestFormatColumnDefAndFKOracle(t *testing.T) {
	col := driver.ColumnMeta{
		Name:         "STATUS",
		DataType:     "VARCHAR2(10)",
		IsNullable:   false,
		DefaultValue: "'ACTIVE'",
	}
	gotDef := formatColumnDef("oracle", col)
	if gotDef != `"STATUS" VARCHAR2(10) DEFAULT 'ACTIVE' NOT NULL` {
		t.Fatalf("expected DEFAULT before NOT NULL for Oracle, got: %s", gotDef)
	}

	// Modifying length of an already-NOT NULL column must not emit NOT NULL again (ORA-01442).
	dc := driver.ColumnMeta{
		Name:         "STATUS",
		DataType:     "VARCHAR2(5)",
		IsNullable:   false,
		DefaultValue: "'ACTIVE'",
	}
	modSQL := buildModifyColumnSQL("oracle", `"HR"."ORDERS"`, col, dc)
	if modSQL != `ALTER TABLE "HR"."ORDERS" MODIFY ("STATUS" VARCHAR2(10));` {
		t.Fatalf("unexpected Oracle MODIFY SQL: %s", modSQL)
	}

	// Foreign key: qualify RefSchema, ignore ON UPDATE CASCADE with note, skip ON DELETE RESTRICT.
	fk := driver.ForeignKeyMeta{
		ConstraintName: "FK_ORDERS_USER",
		Columns:        []string{"USER_ID"},
		RefSchema:      "AUTH",
		RefTable:       "USERS",
		RefColumns:     []string{"ID"},
		OnDelete:       "RESTRICT",
		OnUpdate:       "CASCADE",
	}
	fkSQL := buildAddForeignKeyStatement("oracle", `"HR"."ORDERS"`, "ORDERS", fk)
	if strings.Contains(fkSQL, "ON DELETE RESTRICT") {
		t.Fatalf("expected ON DELETE RESTRICT to be omitted for Oracle, got: %s", fkSQL)
	}
	if !strings.Contains(fkSQL, `REFERENCES "AUTH"."USERS" ("ID")`) {
		t.Fatalf("expected qualified RefSchema.RefTable, got: %s", fkSQL)
	}
	if !strings.Contains(fkSQL, "-- Note: ON UPDATE CASCADE is not supported in Oracle") {
		t.Fatalf("expected ON UPDATE note comment, got: %s", fkSQL)
	}
	if strings.Contains(fkSQL, "ON UPDATE CASCADE;") {
		t.Fatalf("expected ON UPDATE CASCADE not to appear in SQL statement, got: %s", fkSQL)
	}

	fkCascade := driver.ForeignKeyMeta{
		ConstraintName: "FK_ITEMS_ORDER",
		Columns:        []string{"ORDER_ID"},
		RefTable:       "ORDERS",
		RefColumns:     []string{"ID"},
		OnDelete:       "CASCADE",
	}
	fkCascadeSQL := buildAddForeignKeyStatement("oracle", `"HR"."ITEMS"`, "ITEMS", fkCascade)
	if fkCascadeSQL != `ALTER TABLE "HR"."ITEMS" ADD CONSTRAINT "FK_ITEMS_ORDER" FOREIGN KEY ("ORDER_ID") REFERENCES "ORDERS" ("ID") ON DELETE CASCADE;` {
		t.Fatalf("unexpected Oracle FK CASCADE SQL: %s", fkCascadeSQL)
	}
}
