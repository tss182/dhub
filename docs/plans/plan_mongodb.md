# Rencana Perbaikan Driver MongoDB

Tanggal review: 2026-11-27. Commit basis: `f61b076`.

## 0. Cakupan

Dokumen ini merangkum hasil audit menyeluruh terhadap implementasi driver **MongoDB** di DHub dari lapisan parser/eksekutor shell MQL dan konversi BSON di backend, manajemen sesi & SSH/TLS, layanan backup/restore/export/import/diff, hingga seluruh komponen UI spesifik MongoDB di frontend.

### File yang direview

- **Backend driver (`internal/driver/mongodb/`)**:
  - `mongodb.go` (720 baris) — inisialisasi `mongo.Client`, `Ping`, `Connect`, `Disconnect`, `GetDatabases`, `GetSchemas`, `GetTables`, `GetTableStructure` (sampling dokumen & index), `Execute` (routing pseudo-SQL vs MQL shell), `GetRowCount`, `PreviewChanges`/`GenerateDMLPreview`, `ApplyChanges`.
  - `shell_parser.go` (405 baris) — `splitMongoShellStatements`, `parseMongoStatement`, `parseMethodChain`, klasifikasi perintah `show`, `use`, `db.<method>()`, dan `db.<coll>.<method>()`.
  - `shell_exec.go` (1287 baris) — `executeShellQueries`, `executeParsedStatement`, `executeShowCommand`, `executeDBMethod`, `executeCollMethod`, `executeFindChain`, `executeAggregateChain`, `runCommandDoc`, `docsToQueryResult`, serta helper koleksi, index, dan user/role.
  - `bson_codec.go` (965 baris) — `bsonValueToCleanValue`, `inferBsonType`, `rawTypeFromBson`, `parseID`, `coerceValueForBson`, `coerceMapForBson`, `unmarshalExtJSONDoc`, `unmarshalExtJSONArray`, `normalizeMongoShellJSON`, `readShellString`, `readRegexLiteral`, `convertShellHelperCall`, `findMatchingParen`, `splitTopLevelArgs`.
  - `sql_compat.go` (656 baris) — translasi pseudo-SQL `SELECT ... FROM <coll> WHERE ... ORDER BY ... LIMIT ... OFFSET ...` dari `DataGrid` dan `App.tsx` menjadi query `Find`/`CountDocuments` MongoDB.
  - `explain.go` (84 baris) — `ExplainQuery` via perintah `explain` (`verbosity: "executionStats"`).
  - `mongodb_test.go` (260 baris) — unit test parser shell, normalisasi JSON shell, dan pseudo-SQL dasar.
- **Kode bersama & session manager**:
  - `internal/driver/driver.go` (200 baris) — kontrak `DatabaseDriver`, `RowStreamer`, tipe `QueryResult`, `ColumnMeta`, `TableChanges`.
  - `internal/driver/splitter.go` (1821 baris, khususnya baris 1224–1821) — `SplitMongoStatements`, `sanitizeMongoJS`, `hasMongoMethod`, `extractMongoCommandKey`, `IsReadOnlySafeMongoQuery`, `ValidateReadOnlyScript`.
  - `internal/manager/session_manager.go` (1057 baris, khususnya baris 708–886 & 970–1056) — `resolveSSHRemoteTarget`, `buildMongoDriver`, `buildHTTPDriverTLSConfig`.
  - `internal/manager/session_manager_mongo_test.go` (27 baris) & `internal/store/redact.go` (51 baris).
- **Layanan aplikasi (`internal/services/`)**:
  - `mongo_features_service.go` (189 baris) & `mongo_services_test.go` (61 baris) — `MongoGridFSUpload`, `MongoGridFSDownload`, `StartMongoChangeStream`, `StopMongoChangeStream`.
  - `query_service.go` (618 baris) — `ExecuteQuery`, validasi `IsReadOnly`, pencatatan `query_history`, `CancelQuery`.
  - `backup_tools.go` (1509 baris) & `schema_backup_service.go` (1653 baris) — resolusi/unduhan `mongodump` & `mongorestore`, `withSSHTunnel`, `BackupDatabase`, `RestoreDatabaseWithOptions`, `buildMongoToolsCommonArgs`.
  - `export_service.go` (1500 baris) — export format `json`/`ndjson`/`ejson`/`csv` dan import dokumen ke koleksi MongoDB.
  - `schema_service.go` (360 baris), `schema_diff_service.go` (1141 baris), `data_diff_service.go` (416 baris).
- **Frontend (`frontend/src/`)**:
  - Kapabilitas & utilitas: `utils/driverCapabilities.ts` (378 baris), `utils/querySource.ts`, `components/grid/gridFormatters.ts` (1148 baris).
  - Koneksi, penjelajah, editor, dan grid: `components/modals/ConnectionDialog.tsx`, `components/layout/DatabaseExplorer.tsx`, `components/grid/DataGrid.tsx`, `components/editor/SqlWorksheet.tsx`, `App.tsx`.
  - Tampilan khusus MongoDB: `components/views/MongoQueryBar.tsx` (151 baris), `components/views/MongoDocumentListView.tsx` (253 baris), `components/views/MongoTreeView.tsx` (198 baris), `components/views/MongoUserManagerPanel.tsx` (329 baris), `components/views/VectorSearchPanel.tsx`, `components/views/ActivityMonitor.tsx`, `components/views/ExplainPlanPanel.tsx`.
  - Modal khusus MongoDB: `MongoDocumentModal.tsx` (214 baris), `MongoAggregationModal.tsx` (303 baris), `MongoBatchOpsModal.tsx` (198 baris), `MongoChangeStreamModal.tsx` (186 baris), `MongoCloneCollectionModal.tsx` (159 baris), `MongoCollectionModal.tsx` (597 baris), `MongoCreateCollectionModal.tsx` (303 baris), `MongoFieldAggModal.tsx` (154 baris), `MongoGridFSModal.tsx` (253 baris), `MongoInfoModal.tsx` (284 baris), `ExportModal.tsx`, `RenameTableModal.tsx`.

### Pustaka pihak ketiga yang dipakai

- **`go.mongodb.org/mongo-driver v1.17.10`** (`go.mod:16`). Perilaku internal pustaka diverifikasi langsung terhadap kode sumber di `GOMODCACHE` (`/home/tss/project/pkg/mod/go.mongodb.org/mongo-driver@v1.17.10`):
  - `x/mongo/driver/connstring/connstring.go:299-304, 732-738`: mekanisme `MONGODB-X509` dan `MONGODB-AWS` mewajibkan `authSource=$external` (dan `MONGODB-X509` menolak password non-kosong); `ApplyURI` menerapkan opsi dari connection string, tetapi pemanggilan `.SetAuth(...)` atau `.SetReadPreference(...)` setelah `ApplyURI` menimpa nilai dari URI.
  - `bson/extjson_wrappers.go` & `bson/marshal.go`: `bson.UnmarshalExtJSON` mendukung penuh Canonical dan Relaxed Extended JSON v2 (`$oid`, `$date`, `$numberInt`, `$numberLong`, `$numberDouble`, `$numberDecimal`, `$binary`, `$regularExpression`, `$timestamp`, `$uuid`, `$minKey`, `$maxKey`) ke dalam `bson.D` dengan mempertahankan urutan key dokumen.

### Hasil pengujian awal saat review

- `/home/tss/sdk/go1.25.0/bin/go test -v ./internal/driver/mongodb/...` → **PASS** (10 unit test, `0.006s`; belum ada integration test terhadap server `mongod`).
- `/home/tss/sdk/go1.25.0/bin/go test ./internal/driver/ -run "Test.*Mongo"` → **PASS**.
- `/home/tss/sdk/go1.25.0/bin/go test -v ./internal/services/... -run "Mongo"` → **PASS** (2 test).
- `/home/tss/sdk/go1.25.0/bin/go test -v ./internal/manager/... -run "Mongo"` → **PASS** (2 test).
- `/home/tss/sdk/go1.25.0/bin/go vet ./internal/driver/mongodb/... ./internal/services/... ./internal/manager/...` → **CLEAN** (exit code `0`).

---

## 1. Ringkasan temuan

| ID | Kategori | Prio | Effort | Judul singkat |
|---|---|---|---|---|
| MG-01 | BUG | P0 | M | Bypass proteksi `IsReadOnly` via spasi/komentar pasca-titik, escape unicode JSON, `explain` perintah tulis, dan ketiadaan guard di `MongoDBDriver` |
| MG-02 | BUG | P0 | L | `MongoDocumentModal` menghancurkan tipe BSON non-string dan menyuntikkan field `null` dari dokumen tetangga saat Edit/Clone |
| MG-03 | BUG | P0 | M | `parseID` dan `ApplyChanges` salah mengonversi atau gagal mencocokkan `_id` bertipe string 24-hex, UUID, `Int64` besar, dan `bson.D` |
| MG-04 | BUG | P0 | S | Filter MQL JSON di `MongoQueryBar` dibungkus `WHERE (...)` lalu ditelan `parseWhereClause` menjadi `bson.M{}` tanpa filter |
| MG-05 | BUG | P0 | S | `readShellString` merusak escape string JSON/MQL (`\uXXXX`, `\xXX`, `\b`, `\f`) pada seluruh perintah shell |
| MG-06 | BUG | P0 | S | Edit inline sel `Date` dan `Timestamp` di `DataGrid` memotong komponen waktu/milidetik atau mengosongkan nilai |
| MG-07 | BUG | P0 | M | Jebakan kehilangan data `mongodump`/`mongorestore`: skrip portable palsu sukses semu, multi-flag `--collection`, dan `--nsInclude` beda DB |
| MG-08 | BUG | P0 | S | Tab Validation di `MongoCollectionModal` menimpa skema `$jsonSchema` eksisting dengan stub kosong |
| MG-09 | BUG | P1 | S | Template awal Query Console MongoDB memakai komentar SQL `--` yang langsung gagal dieksekusi |
| MG-10 | BUG | P1 | S | Nama koleksi dengan titik/tanda hubung (`fs.files`, `my-coll`) mematahkan Drop/Clear Collection dan generator DML |
| MG-11 | BUG | P1 | M | Bug koneksi, auth `MONGODB-X509`/`PLAIN`, override URI, SSH multi-host, `SSLKeyPath` `mongodump`, dan kebocoran password error |
| MG-12 | BUG | P1 | M | Export `ejson` kehilangan tipe BSON dan Import gagal memetakan `json.Number` pada wrapper Extended JSON v2 |
| MG-13 | BUG | P1 | M | Literal regex `/a)b/` mematahkan `findMatchingParen`/`splitTopLevelArgs` dan helper `Timestamp`/`BinData`/`MinKey`/`MaxKey` belum didukung |
| MG-14 | BUG | P1 | M | `aggregate` tanpa batas memori berisiko OOM, `.limit(N)` memicu `HasMore` palsu, kebocoran cursor `runCommandDoc`, dan ketiadaan `killOp` saat cancel |
| MG-15 | BUG | P1 | M | `sql_compat.go` diam-diam mengabaikan klausa SQL tak didukung (`JOIN`/`GROUP BY`) & `WHERE` rusak, serta fallback JSON mengacak urutan key `bson.D` |
| MG-16 | BUG | P1 | S | `VectorSearchPanel` MongoDB tersembunyi akibat `supportsVectorSearch: false` dan input `PROJECT` di `MongoQueryBar` tidak terhubung |
| MG-17 | HAPUS | P1 | S | Hapus fallback skrip shell palsu `DHUB_PORTABLE_BACKUP_TOOL_V1` untuk `mongodump` dan `mongorestore` |
| MG-18 | HAPUS | P1 | S | Hapus fallback senyap `return bson.M{}` di `parseWhereClause` dan komentar SQL `--` pada template konsol MongoDB |
| MG-19 | BUG | P2 | M | `MongoChangeStreamModal`: kebocoran goroutine stream, serialisasi `fullDocument` sebagai `{Key, Value}`, dan polusi `query_history` saat polling |
| MG-20 | BUG | P2 | S | `MongoUserManagerPanel` memakai `window.prompt`, membatasi satu role saat create, dan belum mendukung edit role user |
| MG-21 | BUG | P2 | S | `ActivityMonitor` dan `db.killOp` gagal menghentikan operasi dengan `opid` bertipe string pada cluster sharded (`mongos`) |
| MG-22 | BUG | P2 | M | Inferensi skema hanya menyampel 50 dokumen tertua tanpa persentase tipe, serta `createIndex` & `SchemaDiff` kehilangan opsi index dan View |
| MG-23 | BUG | P2 | S | `BackupDatabase` menambahkan akhiran `.sql` pada file `.archive` MongoDB dan tidak mengirim event error progress |
| MG-24 | FITUR | P2 | M | Manajemen penuh Atlas Search & Vector Search Index (`createSearchIndex`, `updateSearchIndex`, `dropSearchIndex`) di UI koleksi |
| MG-25 | FITUR | P2 | M | Opsi index lanjutan di `MongoCollectionModal`: Partial, Wildcard, Text, `2dsphere`, Hashed, Collation, dan Hidden Index |
| MG-26 | FITUR | P2 | M | Inspeksi dan modifikasi (`collMod`) penuh untuk koleksi Time-Series dan Clustered Collection |
| MG-27 | FITUR | P2 | L | Implementasi `driver.RowStreamer` dan mode Canonical vs Relaxed Extended JSON v2 untuk Export, Import, dan Data Diff |
| MG-28 | FITUR | P2 | M | Visualisasi pohon rencana eksekusi Explain (`COLLSCAN` vs `IXSCAN`) dan kartu topologi Replica Set / Sharding di `MongoInfoModal` |
| MG-29 | FITUR | P3 | L | Dukungan sesi transaksi multi-dokumen (`StartSession` / `withTransaction`) di Query Console |
| MG-30 | HAPUS | P3 | S | Bersihkan cabang duplikat mati `mongodb` di `gridFormatters.ts`, variabel/tipe tak terpakai, dan label SQL di UI MongoDB |
| MG-31 | TEKNIS | P3 | M | Satukan lexer/splitter MQL antara `internal/driver/splitter.go` dan `internal/driver/mongodb/shell_parser.go` |
| MG-32 | TEKNIS | P3 | M | Tambah suite integration test MongoDB berbasis Replica Set Docker (`mongo:7`) untuk 18 tipe BSON, read-only, GridFS, Change Stream, dan backup |

---

## 2. Detail temuan

### MG-01 — Bypass proteksi `IsReadOnly` via spasi/komentar pasca-titik, escape unicode JSON, `explain` perintah tulis, dan ketiadaan guard di `MongoDBDriver`
- **Kategori / Prio / Effort:** BUG / P0 / M
- **Lokasi:**
  - `internal/driver/splitter.go:1224-1589` (`SplitMongoStatements`, `sanitizeMongoJS`, `hasMongoMethod`, `extractMongoCommandKey`, `IsReadOnlySafeMongoQuery`)
  - `internal/driver/mongodb/shell_parser.go:352-405` (`parseMethodChain`)
  - `internal/driver/mongodb/shell_exec.go:492-505` (`executeCollMethod`), `shell_exec.go:693-732` (`runCommandDoc`)
  - `internal/driver/mongodb/mongodb.go:34-46, 513-539, 643-717` (`MongoDBDriver`, `Execute`, `ApplyChanges`)
  - `internal/manager/session_manager.go:761-886` (`buildMongoDriver`)
- **Masalah:** Penegakan koneksi read-only untuk MongoDB hanya bergantung pada pencocokan teks statis di `IsReadOnlySafeMongoQuery` (`splitter.go`), sedangkan parser eksekusi di `internal/driver/mongodb/` jauh lebih permisif dan `MongoDBDriver` sendiri tidak menyimpan flag `readOnly`. Terdapat empat celah bypass langsung:
  1. `hasMongoMethod` (`splitter.go:1438`) mencari substring persis `"." + method` tanpa melewati spasi atau komentar setelah titik, sementara `parseMethodChain` (`shell_parser.go:360`) melewati whitespace dan `executeCollMethod` (`shell_exec.go:494`) hanya mengeksekusi `calls[0]` lalu mengabaikan method berantai berikutnya bila bukan `find`/`aggregate`. Akibatnya `db.users. deleteMany({}).find()` atau `db. dropDatabase().find()` lolos `IsReadOnlySafeMongoQuery` (`true` karena ada `.find`), lalu mengeksekusi `deleteMany({})` / `dropDatabase()`!
  2. `IsReadOnlySafeMongoQuery` (`splitter.go:1544`) memeriksa literal `"$out"` dan `"$merge"` pada teks mentah sebelum unmarshal JSON; begitu escape unicode JSON diperbaiki (MG-05), pipeline `[{"\u0024out": "target"}]` atau `runCommand({"\u0064elete": "users", ...})` lolos pemeriksaan string tetapi didekode BSON menjadi `$out` / `delete`.
  3. `splitter.go:1581` mengizinkan semua `db.runCommand({ explain: ... })`. Di MongoDB, `{ explain: { findAndModify: "users", query: {}, remove: true }, verbosity: "executionStats" }` benar-benar menghapus dokumen di server saat mengumpulkan statistik eksekusi.
  4. `SplitMongoStatements` (`splitter.go:1224`) dan `sanitizeMongoJS` (`splitter.go:1365`) tidak mengenali literal regex `/.../`, sehingga tanda kutip tunggal di dalam regex seperti `/a'b/` membalik state `inSingle` dan menyembunyikan perintah mutasi berikutnya sebagai isi string.

  ```go
  // internal/driver/splitter.go:1437-1441
  func hasMongoMethod(lower, method string) bool {
      needle := "." + method // gagal mendeteksi "db.users. deleteMany({}).find()"!
      ...
  }
  ```
- **Dampak:** Pengguna atau skrip AI pada koneksi yang ditandai **Read-Only** dapat menghapus seluruh koleksi, menjatuhkan database (`dropDatabase`), atau menimpa koleksi lewat `$out`/`$merge` dan `explain` `findAndModify`. Akar masalah pencocokan string ada di kode bersama `internal/driver/splitter.go` (lihat `plan_shared.md`), sedangkan ketiadaan pertahanan berlapis pada AST/command BSON ada di driver MongoDB.
- **Cara reproduksi:**
  1. Buat koneksi MongoDB dengan opsi **Read-Only** aktif.
  2. Buka Query Console dan jalankan `db.users. deleteMany({}).find()`.
  3. `ValidateReadOnlyScript` mengembalikan `ok = true`, dan `executeCollMethod` menghapus seluruh dokumen di koleksi `users`.
- **Langkah perbaikan:**
  1. Tambahkan field `readOnly bool` pada struct `MongoDBDriver` (`mongodb.go:34`) beserta setter `SetReadOnly(ro bool)` yang dipanggil oleh `buildMongoDriver` (`session_manager.go:880`) menggunakan `cfg.IsReadOnly`.
  2. Di `MongoDBDriver.ApplyChanges` (`mongodb.go:643`), tolak eksekusi segera jika `d.readOnly` bernilai `true`.
  3. Di `executeParsedStatement`, `executeDBMethod`, dan `executeCollMethod` (`shell_exec.go`), saat `d.readOnly == true`:
     - Hanya izinkan whitelist method baca (`find`, `findOne`, `count`, `countDocuments`, `estimatedDocumentCount`, `distinct`, `aggregate`, `getIndexes`, `stats`, `dataSize`, `storageSize`, `totalIndexSize`, `totalSize`, `validate`, `latencyStats`, `explain`) dan tolak bila `len(calls) > 1` mengandung method non-baca di posisi mana pun.
     - Pada `executeAggregateChain`, periksa `bson.D` hasil unmarshal setiap stage: tolak jika key pertama stage adalah `$out` atau `$merge` (setelah dekode JSON/unicode, sehingga kebal terhadap `\u0024out`).
     - Pada `runCommandDoc` (`shell_exec.go:693`), periksa key pertama `cmdDoc` (`bson.D` terdekode) terhadap whitelist perintah baca (`ping`, `hello`, `isMaster`, `buildInfo`, `serverStatus`, `hostInfo`, `dbStats`, `collStats`, `listDatabases`, `listCollections`, `listIndexes`, `find`, `count`, `distinct`, `aggregate`, `connectionStatus`, `usersInfo`, `rolesInfo`, `getCmdLineOpts`, `getParameter`, `top`, ` replSetGetStatus`, `listShards`, `balancerStatus`, `explain`). Bila `explain`, validasi pula key pertama sub-dokumen yang di-explain (hanya `find`, `count`, `distinct`, `aggregate`) dan paksa `verbosity: "queryPlanner"` saat `d.readOnly == true`.
  4. Perbaiki juga `IsReadOnlySafeMongoQuery`, `hasMongoMethod` (normalisasi whitespace/komentar setelah `.` dan bracket `['...']`), serta lexer regex di `internal/driver/splitter.go` (lihat `plan_shared.md`).
- **Test yang harus ditambah:**
  - `internal/driver/mongodb/mongodb_test.go`: `TestReadOnlyGuard_BlocksMutatingAST` yang menguji `db.users. deleteMany({}).find()`, `db.users./*x*/drop().find()`, `db.getCollection("users").deleteOne({})`, `db.users.aggregate([{"\u0024out": "x"}])`, `db.runCommand({"\u0064elete": "users"})`, dan `db.runCommand({explain: {findAndModify: "users", remove: true}, verbosity: "executionStats"})` saat `d.readOnly == true`.
- **Kriteria selesai:**
  - [ ] `MongoDBDriver` menegakkan `readOnly` langsung pada AST dan `bson.D` yang sudah didekode (bukan hanya regex teks mentah).
  - [ ] Seluruh vektor spasi/komentar pasca-titik, bracket access, escape unicode `\u0024out`/`\u0024merge`, dan `explain` perintah tulis ditolak dengan pesan error jelas pada koneksi read-only.
  - [ ] `ApplyChanges` menolak mutasi saat `d.readOnly == true`.

---

### MG-02 — `MongoDocumentModal` menghancurkan tipe BSON non-string dan menyuntikkan field `null` dari dokumen tetangga saat Edit/Clone
- **Kategori / Prio / Effort:** BUG / P0 / L
- **Lokasi:**
  - `frontend/src/components/modals/MongoDocumentModal.tsx:37-42, 74-96`
  - `frontend/src/components/views/MongoDocumentListView.tsx:23-43, 185-204` (`rowToDoc`)
  - `frontend/src/components/views/MongoTreeView.tsx:12-29` (`rowToDoc`)
  - `frontend/src/components/grid/DataGrid.tsx:3560-3572`
  - `internal/driver/mongodb/shell_exec.go:1004-1089` (`docsToQueryResult`)
  - `internal/driver/mongodb/bson_codec.go:20-124` (`bsonValueToCleanValue`)
- **Masalah:** Alur **Edit Document** dan **Clone Document** merekonstruksi dokumen dari baris `QueryResult` tampilan grid (`rowToDoc`), bukan mengambil dokumen BSON asli dalam format Extended JSON v2:
  1. `docsToQueryResult` + `bsonValueToCleanValue` telah meratakan `primitive.ObjectID` menjadi `"65f1..."`, `primitive.DateTime` menjadi `"2025-01-01T00:00:00Z"`, `primitive.Decimal128` menjadi `"19.99"`, `primitive.Binary`/UUID menjadi `"550e8400-..."` atau `"BinData(...)"`, `int64 > 2^53-1` menjadi string angka, `primitive.Timestamp` menjadi `"Timestamp(...)"`, `primitive.Regex` menjadi `"/pat/i"`, dan sub-dokumen `primitive.D` menjadi `map[string]any` (kehilangan urutan field BSON).
  2. Di `MongoDocumentModal.tsx:39`, `initialDocument` langsung diserialisasi dengan `JSON.stringify(clone, null, 2)` lalu dikirim ke `db.getCollection(...).replaceOne({ _id: ... }, ${compactPayload})` (`baris 88`). Saat disimpan, semua field non-`_id` (`userId: ObjectId(...)`, `createdAt: ISODate(...)`, `amount: NumberDecimal(...)`, `traceId: UUID(...)`) **ditimpa menjadi BSON `String` biasa**!
  3. Lebih parah lagi, pada koleksi dengan skema heterogen, `qr.Columns` berisi gabungan seluruh nama field dari semua dokumen pada halaman tersebut. Untuk dokumen yang tidak memiliki field `foo`, elemen baris `row[idx]` bernilai Go `nil` → JSON `null`. Fungsi `rowToDoc` (`MongoDocumentListView.tsx:35`, `MongoTreeView.tsx:21`, dan `DataGrid.tsx:3563`) hanya mengecek `if (val === undefined) return;`, sehingga `null` dianggap field sah dan menyuntikkan `"foo": null` untuk **setiap field milik dokumen tetangga** ke dalam `replaceOne` / `insertOne`!
  4. `replaceOne` tidak memeriksa `matchedCount === 0`, sehingga kegagalan pencocokan `_id` tetap menutup modal seolah-olah penyimpanan berhasil.

  ```tsx
  // frontend/src/components/views/MongoDocumentListView.tsx:33-37
  columns.forEach((col, idx) => {
    const val = row[idx];
    if (val === undefined) return; // val === null dari kolom dokumen lain ikut masuk!
    doc[col.name] = tryParseNested(val);
  });
  ```
- **Dampak:** Mengedit satu atribut teks pada dokumen di `MongoDocumentModal` merusak seluruh tipe data BSON dokumen tersebut (`$lookup` antar-`ObjectId` putus, TTL index pada field `Date` berhenti bekerja, agregasi `$sum` pada `Decimal128` menjadi `0`) sekaligus mengotori dokumen dengan puluhan field `null` dari dokumen lain di koleksi yang sama.
- **Cara reproduksi:**
  1. Masukkan dua dokumen ke koleksi `orders`:
     `db.orders.insertMany([{ _id: ObjectId(), createdAt: ISODate("2025-05-01T10:00:00Z"), total: NumberDecimal("150.25") }, { _id: ObjectId(), promoCode: "HEMAT" }])`
  2. Buka koleksi `orders`, klik **Edit Document** pada dokumen pertama.
  3. Perhatikan editor menampilkan `"createdAt": "2025-05-01T10:00:00Z"`, `"total": "150.25"`, serta `"promoCode": null` (padahal field `promoCode` tidak ada di dokumen pertama!).
  4. Klik **Save Changes**, lalu jalankan `db.orders.findOne({ promoCode: null })` — `createdAt` dan `total` kini bertipe `string`, dan field `promoCode: null` tersimpan permanen di database.
- **Langkah perbaikan:**
  1. Tambahkan method backend di `internal/services/mongo_features_service.go` (mis. `GetMongoDocumentExtJSON(ctx, connectionID, database, collection, rawIDExtJSON string, canonical bool) (string, error)` dan `SaveMongoDocumentExtJSON(ctx, connectionID, database, collection, mode, filterIDExtJSON, docExtJSON string) error`) yang:
     - Mengambil dokumen tunggal langsung ke `bson.D` menggunakan filter `_id` bertipe asli, lalu memformatnya dengan `bson.MarshalExtJSONIndent(doc, canonical, false, "", "  ")` (Relaxed Extended JSON v2 secara default tetap mempertahankan `{"$oid": "..."}`, `{"$date": "..."}`, `{"$numberDecimal": "..."}`, `{"$binary": ...}`, `{"$uuid": "..."}`, dan urutan field `bson.D`, sembari tetap mudah dibaca untuk angka/boolean biasa; sediakan toggle **Canonical EJSON** bila pengguna butuh presisi eksplisit `$numberInt`/`$numberLong`/`$numberDouble`).
     - Saat menyimpan (`mode == "edit"`), meng-unmarshal payload via `unmarshalExtJSONDoc` menjadi `bson.D` (mempertahankan semua tipe BSON dan urutan field), menjalankan `ReplaceOne`, dan mengembalikan error eksplisit apabila `res.MatchedCount == 0`.
  2. Agar setiap baris di `DataGrid`, `MongoDocumentListView`, dan `MongoTreeView` memiliki identitas `_id` tanpa kehilangan tipe, sertakan representasi Extended JSON kanonik dari `_id` asli dokumen pada metadata tersembunyi atau kolom internal (lihat juga MG-03) sehingga pengambilan dokumen tunggal selalu mencocokkan `_id` yang tepat.
  3. Untuk tampilan baca-saja di `MongoDocumentListView` dan `MongoTreeView`, ubah `docsToQueryResult` agar menyertakan kolom virtual/raw dokumen EJSON per baris atau bedakan `missing` vs `null` (mis. jangan merender field yang tidak ada pada dokumen asli).
- **Test yang harus ditambah:**
  - Unit & integration test di `internal/driver/mongodb/mongodb_test.go` dan `internal/services/mongo_services_test.go`: round-trip dokumen berisi `ObjectID`, `DateTime`, `Decimal128`, `Int32`, `Int64`, `Double`, `Binary` (subtype 0 & 4 UUID), `Timestamp`, `Regex`, nested `bson.D`, serta dua dokumen dengan field berbeda untuk memastikan tidak ada tipe yang berubah menjadi `string` dan tidak ada injeksi field `null`.
- **Kriteria selesai:**
  - [ ] Membuka dan menyimpan dokumen di `MongoDocumentModal` mempertahankan 100% tipe asli BSON (`ObjectId`, `Date`, `Decimal128`, `UUID`/`Binary`, `Int64`, `Timestamp`, `Regex`) dan urutan key `bson.D`.
  - [ ] Dokumen dengan field berbeda tidak pernah menyuntikkan `"otherField": null` saat diedit maupun dikloning.
  - [ ] `ReplaceOne` dengan `MatchedCount == 0` menampilkan pesan error dan tidak menutup modal.

---

### MG-03 — `parseID` dan `ApplyChanges` salah mengonversi atau gagal mencocokkan `_id` bertipe string 24-hex, UUID, `Int64` besar, dan `bson.D`
- **Kategori / Prio / Effort:** BUG / P0 / M
- **Lokasi:**
  - `internal/driver/mongodb/bson_codec.go:25-30, 55-68, 211-243` (`bsonValueToCleanValue`, `parseID`)
  - `internal/driver/mongodb/mongodb.go:568-575, 643-717` (`PreviewChanges`, `ApplyChanges`)
- **Masalah:** Saat mengedit sel, meng-`$unset` field, atau menghapus baris dari `DataGrid`, `ApplyChanges` membangun filter `bson.M{"_id": parseID(rawID)}` (`mongodb.go:678, 709`) hanya dari nilai tampilan `_id` yang sudah diratakan oleh `bsonValueToCleanValue`:
  1. `parseID` (`bson_codec.go:220`) selalu mencoba `primitive.ObjectIDFromHex(val)` untuk setiap string 24 karakter heksadesimal. Jika koleksi menggunakan `_id` bertipe BSON `String` yang kebetulan terdiri dari 24 karakter hex (mis. hash MD5 terpotong atau ID eksternal `"000000000000000000000001"`), `parseID` mengubahnya menjadi `primitive.ObjectID` sehingga gagal mencocokkan dokumen asli (atau lebih berbahaya: memutasi dokumen lain jika ada `ObjectID` dengan hex yang sama!).
  2. Sebaliknya, jika `_id` asli bertipe `primitive.Binary` subtype 3/4 (UUID, diratakan menjadi `"550e8400-e29b-41d4-a716-446655440000"`), `int64` di luar batas aman JS `> 2^53-1` (diratakan menjadi string `"9007199254740993"` di `bson_codec.go:27`), atau dokumen komposit `bson.D` (diratakan menjadi `map[string]any` tak berurutan lalu di-JSON-kan), `parseID` mengembalikannya sebagai `string` biasa!
  3. Di `ApplyChanges` (`mongodb.go:697-714`), hasil `coll.UpdateOne` dan `coll.DeleteOne` tidak pernah memeriksa `res.MatchedCount == 0`, sehingga perubahan di grid tampak tersimpan sukses padahal 0 dokumen di MongoDB yang terbarui/terhapus (begitu grid di-refresh, semua edit pengguna hilang!).

  ```go
  // internal/driver/mongodb/bson_codec.go:219-223
  case string:
      if len(val) == 24 {
          if oid, err := primitive.ObjectIDFromHex(val); err == nil {
              return oid // salah bila _id asli di koleksi bertipe BSON String!
          }
      }
  ```
- **Dampak:** Kehilangan perubahan edit/hapus secara diam-diam pada koleksi dengan `_id` bertipe UUID, `Int64` besar, objek komposit `bson.D`, atau string 24-hex, serta risiko salah sasaran mutasi apabila koleksi mencampur `_id` `ObjectID` dan `String` 24-hex.
- **Cara reproduksi:**
  1. Jalankan `db.items.insertOne({ _id: "aaaaaaaaaaaaaaaaaaaaaaaa", name: "awal" })` (string 24-hex, bukan `ObjectId`).
  2. Buka koleksi `items` di `DataGrid`, ubah `name` menjadi `"baru"`, lalu klik **Save Changes**.
  3. Tidak ada error yang muncul, tetapi saat klik **Refresh**, `name` kembali menjadi `"awal"` karena `UpdateOne` mencari `_id: ObjectId("aaaaaaaaaaaaaaaaaaaaaaaa")` (`MatchedCount == 0`).
- **Langkah perbaikan:**
  1. Buat fungsi helper `marshalBsonValueExtJSON(v any) string` dan `unmarshalBsonID(raw any, colDataType string) (any, error)` di `bson_codec.go`:
     - Jika nilai `_id` dikirim sebagai string Extended JSON kanonik (mis. `{"$oid":"..."}`, `{"$binary":...}`, `{"$numberLong":"..."}`, atau objek komposit terurut `bson.D`), dekode menggunakan `bson.UnmarshalExtJSON` ke `bson.D` untuk memulihkan tipe dan urutan key BSON secara presisi 100%.
     - Gunakan juga `ColumnMeta.DataType` dari kolom `_id` (mis. `"objectId"` vs `"string"` vs `"uuid"` vs `"long"` vs `"object"`) saat `TableChanges` mengirimkan `PrimaryKeys` agar string 24-hex hanya diubah menjadi `ObjectID` bila kolom `_id` memang bertipe `"objectId"` (atau ketika input eksplisit memakai wrapper `$oid`/`ObjectId(...)`).
  2. Pada `docsToQueryResult` (`shell_exec.go:1032`), jika sebuah koleksi memiliki tipe `_id` campuran dalam satu hasil query (mis. `ObjectID` dan `String`) atau `_id` komposit/UUID/BigInt, pastikan representasi lossless `_id` tersedia bagi `DataGrid` (mis. menyandikan non-string/ambiguous `_id` dalam Canonical EJSON atau menyertakan metadata PK lossless).
  3. Di `ApplyChanges` (`mongodb.go:697-714`), periksa `res.MatchedCount`: jika `res.MatchedCount == 0` untuk operasi `UpdateOne` atau `DeleteOne`, kembalikan error eksplisit (`fmt.Errorf("document with _id %v was not found (0 matched)", rawID)`) agar `DataGrid` tidak menghapus staged changes milik pengguna.
- **Test yang harus ditambah:**
  - `TestParseAndMatchID_AllBsonTypes` di `internal/driver/mongodb/mongodb_test.go`: menguji `ObjectID`, `String` 24-hex `"aaaaaaaaaaaaaaaaaaaaaaaa"`, UUID Binary subtype 4, `int64(9007199254740993)`, `int32(42)`, dan composite `bson.D{{Key: "tenant", Value: "a"}, {Key: "seq", Value: int32(1)}}` (urutan key dipertahankan).
- **Kriteria selesai:**
  - [ ] Edit sel dan hapus baris di `DataGrid` berhasil mencocokkan `_id` bertipe `ObjectID`, `String` 24-hex, UUID `Binary`, `Int64 > 2^53-1`, dan dokumen komposit `bson.D`.
  - [ ] `ApplyChanges` mengembalikan error jika `MatchedCount == 0` sehingga perubahan pengguna di grid tidak hilang diam-diam.

---

### MG-04 — Filter MQL JSON di `MongoQueryBar` dibungkus `WHERE (...)` lalu ditelan `parseWhereClause` menjadi `bson.M{}` tanpa filter
- **Kategori / Prio / Effort:** BUG / P0 / S
- **Lokasi:**
  - `frontend/src/App.tsx:1638-1665` (konstruksi query tab `table_data`)
  - `internal/driver/mongodb/sql_compat.go:416-436` (`parseWhereClause`)
  - `frontend/src/components/views/MongoQueryBar.tsx:35-85`
  - `frontend/src/components/grid/DataGrid.tsx:3614-3625` (Context Menu "Filter by Value")
  - `frontend/src/components/modals/MongoFieldAggModal.tsx:124-130`
- **Masalah:** Ketika pengguna mengetik filter dokumen standar MongoDB seperti `{ "status": "active" }` di `MongoQueryBar` (atau mengklik kanan sel → **Filter by Value** di `DataGrid`), `App.tsx:1640` selalu membungkus `customFilter` dalam tanda kurung SQL:
  `SELECT * FROM orders WHERE ({ "status": "active" }) LIMIT 100 OFFSET 0`.
  Di sisi backend, `parseWhereClause` (`sql_compat.go:421`) mengecek apakah klausa `WHERE` diawali `{` dan diakhiri `}` **tanpa mengupas tanda kurung luar terlebih dahulu**:

  ```go
  // internal/driver/mongodb/sql_compat.go:417-435
  where = strings.TrimSpace(where)
  if where == "" {
      return bson.M{}
  }
  // Gagal karena where bernilai `({ "status": "active" })`!
  if strings.HasPrefix(where, "{") && strings.HasSuffix(where, "}") {
      doc, err := unmarshalExtJSONDoc(where)
      ...
  }
  tokens := tokenizeWhere(where)
  filter, _ := parseOrExpr(& tokenStream{tokens: tokens})
  if filter == nil {
      return bson.M{} // diam-diam mengembalikan filter kosong!
  }
  ```

  Karena diawali `(`, `HasPrefix(where, "{")` bernilai `false`. Alur jatuh ke parser SQL `tokenizeWhere`, gagal mem-parse `{`, menghasilkan `filter == nil`, lalu baris 433 mengubah `nil` menjadi `bson.M{}` **tanpa error**!
- **Dampak:** Seluruh filter MQL JSON di `MongoQueryBar`, klik kanan **Filter by Value**, dan klik bar di `MongoFieldAggModal` **sama sekali tidak memfilter data** — pengguna melihat seluruh isi koleksi tanpa peringatan apa pun. Jika pengguna kemudian melakukan ekspor tampilan atau operasi lanjutan dengan asumsi data sudah terfilter, mereka memproses seluruh koleksi. Pembungkusan SQL global ada di `App.tsx` (lihat `plan_shared.md`), sedangkan pengupasan kurung dan penelanan error ada di `sql_compat.go`.
- **Cara reproduksi:**
  1. Buka koleksi MongoDB mana pun yang memiliki beragam nilai field (mis. `status: "active"` dan `status: "archived"`).
  2. Ketik `{ "status": "active" }` pada kotak `FILTER` di `MongoQueryBar` lalu tekan **Enter** atau klik **Find**.
  3. Dokumen dengan `status: "archived"` tetap tampil seluruhnya tanpa pesan error.
- **Langkah perbaikan:**
  1. Di `parseWhereClause` (`internal/driver/mongodb/sql_compat.go:416`), ubah tanda tangan fungsi menjadi `parseWhereClause(where string) (any, error)` (mengembalikan `bson.D` untuk dokumen MQL agar urutan key terjaga, dan `error` jika gagal):
     - Kupas pasangan tanda kurung luar yang seimbang (`(...)`) terlebih dahulu menggunakan helper yang menghormati string literal (mis. `({ "status": "active" })` → `{ "status": "active" }`).
     - Jika setelah dikupas diawali `{` dan diakhiri `}`, panggil `unmarshalExtJSONDoc(unwrapped)`. Apabila `err != nil`, **kembalikan error tersebut** (jangan pernah jatuh ke `bson.M{}`!).
     - Jika menggunakan ekspresi SQL `col = 'val'` dan tokenisasi/parsing gagal atau menyisakan token tak terpakai, kembalikan `error` sintaks yang jelas.
  2. Di `frontend/src/App.tsx:1638-1665` (lihat `plan_shared.md`), untuk koneksi `mongodb`, hasilkan MQL native `db.getCollection("<coll>").find(<filter>, <projection>).sort(<sort>).skip(<offset>).limit(<limit>)` atau jangan membungkus filter JSON `{...}` dengan `WHERE (...)`.
- **Test yang harus ditambah:**
  - `TestParseWhereClause_ParenthesizedMQLAndInvalidSyntax` di `internal/driver/mongodb/mongodb_test.go`: memastikan `SELECT * FROM users WHERE ({ "status": "active" })` menghasilkan filter `status == "active"`, dan `SELECT * FROM users WHERE ({ broken json })` mengembalikan `error` (bukan `bson.M{}`).
- **Kriteria selesai:**
  - [ ] Filter `{ "status": "active" }`, `{ age: { $gt: 21 } }`, dan `{ _id: ObjectId("...") }` di `MongoQueryBar` memfilter koleksi dengan akurat.
  - [ ] Filter JSON atau ekspresi `WHERE` yang cacat sintaks menampilkan pesan error ke pengguna dan tidak pernah mengembalikan seluruh koleksi secara diam-diam.

---

### MG-05 — `readShellString` merusak escape string JSON/MQL (`\uXXXX`, `\xXX`, `\b`, `\f`) pada seluruh perintah shell
- **Kategori / Prio / Effort:** BUG / P0 / S
- **Lokasi:** `internal/driver/mongodb/bson_codec.go:728-759` (`readShellString`)
- **Masalah:** Setiap argumen dokumen/array MQL dan JSON pada `insertOne`, `updateOne`, `replaceOne`, `find`, `aggregate`, dan `runCommand` melewati `normalizeMongoShellJSON` → `readShellString`. Di dalam `readShellString` (`bson_codec.go:738-752`), blok `switch next` hanya menangani `\n`, `\r`, `\t`, `\\`, `\"`, dan `\'`, sedangkan semua escape lainnya jatuh ke cabang `default` yang membuang backslash `\` dan hanya menyalin huruf berikutnya:

  ```go
  // internal/driver/mongodb/bson_codec.go:740-751
  switch next {
  case 'n': sb.WriteString(`\n`)
  case 'r': sb.WriteString(`\r`)
  case 't': sb.WriteString(`\t`)
  case '\\': sb.WriteString(`\\`)
  case '"': sb.WriteString(`\"`)
  case '\'': sb.WriteByte('\'')
  default:
      sb.WriteByte(next) // BUG: "\u00e9" menjadi "u00e9", "\b" menjadi "b", "\f" menjadi "f"!
  }
  ```
- **Dampak:** Korupsi data teks secara diam-diam pada setiap dokumen yang disisipkan atau diperbarui melalui Query Console, `MongoDocumentModal`, `MongoBatchOpsModal`, maupun `MongoAggregationModal` apabila string mengandung unicode escape standar JSON (`\u00e9`, emoji surrogate pair `\uD83D\uDE00`, karakter kontrol `\u0000`), hex escape shell (`\x41`), backspace (`\b`), form-feed (`\f`), atau slash yang di-escape (`\/`). Misalnya `"caf\u00e9"` tersimpan di database sebagai `"cafu00e9"`.
- **Cara reproduksi:**
  1. Jalankan `db.test.insertOne({ text: "caf\u00e9", path: "a\/b", ctrl: "x\by" })` di Query Console MongoDB.
  2. Jalankan `db.test.find()` — dokumen tersimpan dengan nilai rusak `text: "cafu00e9"` dan `ctrl: "xby"`.
- **Langkah perbaikan:**
  1. Perbarui `readShellString` (`bson_codec.go:738-752`) agar:
     - Meneruskan `\b` → `\b`, `\f` → `\f`, dan `\/` → `/`.
     - Untuk `\u`: validasi 4 digit heksadesimal berikutnya (`i+2 .. i+6`); jika valid, tulis `\uXXXX` utuh ke output JSON dan majukan indeks `i += 6`. Juga dukung sintaks ES6 `\u{XXXXXX}` (konversi ke `\uXXXX` atau surrogate pair UTF-16 JSON standar).
     - Untuk `\x`: validasi 2 digit heksadesimal berikutnya (`i+2 .. i+4`) dan konversi ke `\u00XX` yang valid dalam JSON standar, lalu majukan `i += 4`.
     - Untuk `\v` (vertical tab JS): konversi ke `\u000b`.
- **Test yang harus ditambah:**
  - `TestNormalizeMongoShellJSON_StringEscapes` di `internal/driver/mongodb/mongodb_test.go`: menguji `\u00e9`, surrogate pair `\uD83D\uDE80`, `\u{1F680}`, `\x41`, `\b`, `\f`, `\/`, serta kutip tunggal `'caf\u00e9'` melalui `unmarshalExtJSONDoc`.
- **Kriteria selesai:**
  - [ ] Seluruh escape standar JSON (`\uXXXX`, `\b`, `\f`, `\/`, `\"`, `\\`, `\n`, `\r`, `\t`) dan escape shell JS (`\xXX`, `\u{...}`, `\v`, `\'`) menghasilkan string UTF-8 yang identik 100% dengan `mongosh`.

---

### MG-06 — Edit inline sel `Date` dan `Timestamp` di `DataGrid` memotong komponen waktu/milidetik atau mengosongkan nilai
- **Kategori / Prio / Effort:** BUG / P0 / S
- **Lokasi:**
  - `internal/driver/mongodb/bson_codec.go:134-171` (`inferBsonType`)
  - `frontend/src/components/grid/DataGrid.tsx:1388-1396`
  - `frontend/src/components/grid/gridFormatters.ts:50-154` (`getColumnInputType`, `formatToDateInputValue`, `normalizeDateCommitValue`)
- **Masalah:** Di MongoDB, tipe BSON `Date` (`primitive.DateTime`) selalu menyimpan **timestamp UTC presisi milidetik** (mis. `"2025-11-27T14:30:45.123Z"`), namun `inferBsonType` (`bson_codec.go:147`) memberi label tipe kolom `"date"`. Di `DataGrid.tsx:1389`, pengecualian `isJsonEngine` hanya mencakup `json`/`jsonl`/`ndjson` (tidak mencakup `isMongo`), sehingga `getColumnInputType("date")` (`gridFormatters.ts:74`) menganggapnya sebagai kolom SQL `DATE` (tanpa jam!) dan mengembalikan `'date'`:
  1. Saat pengguna klik dua kali sel `Date` MongoDB, `formatToDateInputValue("2025-11-27T14:30:45.123Z", 'date')` (`gridFormatters.ts:97-99`) memotong nilai menjadi `"2025-11-27"`! Ketika ditekan Enter, jam, menit, detik, dan milidetik hilang permanen (`2025-11-27T00:00:00Z`).
  2. Untuk tipe BSON `Timestamp` (internal oplog/replication `(T, I)`), `inferBsonType` mengembalikan `"timestamp"` dengan nilai tampilan `"Timestamp(1700000000, 1)"`. `getColumnInputType("timestamp")` mengembalikan `'datetime-local'`, dan `formatToDateInputValue("Timestamp(1700000000, 1)", 'datetime-local')` gagal mem-parse string tersebut lalu mengembalikan `""` (kosong!), sehingga double-click + Enter menghapus nilai field menjadi `null`!

  ```ts
  // frontend/src/components/grid/gridFormatters.ts:74-78
  if (upper === 'DATE' || upper === 'DATE32') {
    return 'date'; // memotong BSON Date "2025-11-27T14:30:45.123Z" menjadi "2025-11-27"!
  }
  ```
- **Dampak:** Klik dua kali pada sel `Date` atau `Timestamp` di koleksi MongoDB merusak presisi waktu hingga kehilangan jam/menit/detik/milidetik UTC atau mengosongkan `Timestamp` internal. Penanganan input tipe tanggal bersifat lintas-driver di `gridFormatters.ts` / `DataGrid.tsx` (lihat `plan_shared.md`), ditambah pemetaan `coerceValueForBson` untuk `"timestamp"` di `bson_codec.go`.
- **Cara reproduksi:**
  1. Buka koleksi dengan field `createdAt: ISODate("2025-11-27T14:30:45.123Z")` di `DataGrid`.
  2. Klik dua kali sel `createdAt` — editor langsung menampilkan date picker `2025-11-27` (jam `14:30:45.123Z` hilang).
  3. Tekan Enter lalu **Save Changes** — nilai di MongoDB berubah menjadi `2025-11-27T00:00:00.000Z`.
- **Langkah perbaikan:**
  1. Teruskan parameter opsional `driver?: string` ke `getColumnInputType(dataType?: string, driver?: string)` di `gridFormatters.ts` (lihat `plan_shared.md`), atau pada `DataGrid.tsx:1390`: untuk `driver === 'mongodb'`, kembalikan `'text'` bagi tipe `"date"` dan `"timestamp"` sehingga string ISO-8601 RFC3339Nano (`2025-11-27T14:30:45.123Z` beserta milidetik & zona `Z`) dan `"Timestamp(1700000000, 1)"` tetap utuh saat diedit.
  2. Di `coerceValueForBson` (`internal/driver/mongodb/bson_codec.go:286`), tambahkan cabang `case "timestamp":` yang mem-parse format `"Timestamp(<t>, <i>)"` kembali menjadi `primitive.Timestamp{T: uint32(t), I: uint32(i)}` agar edit inline kolom `Timestamp` tidak berubah menjadi string.
- **Test yang harus ditambah:**
  - Unit test di `internal/driver/mongodb/mongodb_test.go` untuk `coerceValueForBson("2025-11-27T14:30:45.123Z", "date")` (memastikan milidetik `.123Z` utuh) dan `coerceValueForBson("Timestamp(1700000000, 5)", "timestamp")` (menghasilkan `primitive.Timestamp{T: 1700000000, I: 5}`).
- **Kriteria selesai:**
  - [ ] Klik dua kali sel BSON `Date` di `DataGrid` menampilkan string ISO-8601 lengkap (`YYYY-MM-DDTHH:mm:ss.sssZ`) tanpa memotong waktu atau milidetik.
  - [ ] Klik dua kali sel BSON `Timestamp` mempertahankan `"Timestamp(T, I)"` dan menyimpannya kembali sebagai `primitive.Timestamp`.

---

### MG-07 — Jebakan kehilangan data `mongodump`/`mongorestore`: skrip portable palsu sukses semu, multi-flag `--collection`, dan `--nsInclude` beda DB
- **Kategori / Prio / Effort:** BUG / P0 / M
- **Lokasi:**
  - `internal/services/backup_tools.go:248-259, 331-349` (`DownloadBackupTool`, `writePortableToolExecutable`)
  - `internal/services/schema_backup_service.go:925-963` (`BackupDatabase` cabang `"mongodb"`), `schema_backup_service.go:1405-1431` (`RestoreDatabaseWithOptions` cabang `"mongodb"`)
- **Masalah:** Terdapat tiga bug kritis pada fitur Backup & Restore MongoDB yang menyebabkan kehilangan data dengan status keberhasilan palsu:
  1. **Skrip shell palsu (`DHUB_PORTABLE_BACKUP_TOOL_V1`) dieksekusi sebagai binary asli:** Di `backup_tools.go:255`, jika pengunduhan archive resmi MongoDB Database Tools gagal (mis. tanpa internet, distro non-Ubuntu, atau arsitektur tidak cocok), `DownloadBackupTool` menulis skrip `/bin/sh` dummy (`writePortableToolExecutable`) yang hanya melakukan `echo` dan keluar dengan kode `0`! Berbeda dengan PostgreSQL/MySQL yang memeriksa `isDHubPortableTool(binPath)` lalu beralih ke native backup, cabang `"mongodb"` di `BackupDatabase` (`schema_backup_service.go:925`) dan `RestoreDatabaseWithOptions` (`baris 1405`) **tidak memeriksa `isDHubPortableTool(binPath)`** — keduanya langsung mengeksekusi skrip dummy tersebut, tidak menulis file `.archive` sama sekali (atau memulihkan 0 dokumen), namun mengembalikan pesan `"Backup saved to ..."` / `"Database restored successfully"`!
  2. **Multi-flag `--collection` di `mongodump` hanya mencadangkan koleksi terakhir:** Di `schema_backup_service.go:943-948`, saat pengguna memilih beberapa koleksi untuk di-backup, kode mengulang penambahan `--collection`:
     ```go
     for _, tbl := range req.Tables {
         if strings.TrimSpace(tbl) != "" {
             args = append(args, "--collection", strings.TrimSpace(tbl))
         }
     }
     ```
     CLI resmi `mongodump` (`go-flags`) hanya mendukung **satu** nilai `--collection` (untuk mengecualikan sebagian koleksi harus menggunakan `--excludeCollection` atau beberapa eksekusi/native dump). Menambahkan `--collection c1 --collection c2` menimpa nilai sebelumnya sehingga **hanya koleksi terakhir (`c2`) yang masuk ke arsip backup**, sementara `c1` hilang seluruhnya tanpa peringatan!
  3. **`--nsInclude=<targetDB>.*` gagal memulihkan arsip ke database bernama berbeda:** Di `schema_backup_service.go:1420`, `RestoreDatabaseWithOptions` menambahkan `--nsInclude=<database>.*` tanpa `--nsFrom` dan `--nsTo`. Jika pengguna mencadangkan database `prod_app` lalu merestore arsip tersebut ke database kosong `staging_app`, `mongorestore` mencari namespace `staging_app.*` di dalam arsip (yang hanya berisi `prod_app.*`), memulihkan **0 koleksi dan 0 dokumen**, lalu keluar dengan kode `0` ("Database restored successfully")!
- **Dampak:** Pengguna mengira backup penuh dari beberapa koleksi atau proses restore ke database baru telah berhasil 100%, padahal file backup kosong/hanya berisi 1 koleksi atau target restore kosong sama sekali. Mekanisme `writePortableToolExecutable` berada di kode bersama `backup_tools.go` (lihat juga MG-17 dan `plan_shared.md`).
- **Cara reproduksi:**
  1. Pilih 3 koleksi (`users`, `orders`, `audit_logs`) di dialog Backup MongoDB lalu jalankan backup. Periksa isi arsip dengan `mongorestore --dryRun --archive=...` — hanya `audit_logs` yang tercakup!
  2. Buat backup dari database `db_a`, lalu jalankan Restore arsip tersebut dengan memilih target database `db_b`. Dialog melaporkan sukses 100%, tetapi `db_b` tetap memiliki 0 koleksi.
- **Langkah perbaikan:**
  1. Di `BackupDatabase` (`schema_backup_service.go:928`) dan `RestoreDatabaseWithOptions` (`baris 1408`), cek `isDHubPortableTool(binPath)` segera setelah `resolveBackupBinary`:
     - Jika binary resmi tidak tersedia (atau merupakan marker portable), sediakan fallback native Go murni menggunakan `mongo.Client` (dump bundel Extended JSON v2 Canonical terkompresi `.ejson.gz` lengkap beserta definisi koleksi, validator, dan `listIndexes`, serta restore native Go untuk format tersebut), **atau** kembalikan error eksplisit jika file target berformat binary `.archive` BSON yang wajib memakai `mongodump`/`mongorestore` asli (lihat MG-17).
  2. Untuk pemilihan subset koleksi pada `mongodump`:
     - Jika `len(selectedTables) == 1`, gunakan `--db <db> --collection <tbl>`.
     - Jika `len(selectedTables) > 1`, ambil daftar seluruh koleksi di `<db>` melalui `ListCollectionNames` terlebih dahulu, lalu kirim `--db <db>` dikombinasikan dengan `--excludeCollection <other>` untuk setiap koleksi yang **tidak** dipilih pengguna (cara resmi yang didukung `mongodump` bersama `--archive`!).
  3. Pada `RestoreDatabaseWithOptions` (`schema_backup_service.go:1419-1421`), dukung pemetaan namespace lintas database: sediakan opsi `sourceDatabase` (atau deteksi otomatis namespace sumber via `--dryRun` / tanpa membatasi `--nsInclude` bila sumber tunggal) dan gunakan `--nsFrom=<srcDB>.* --nsTo=<targetDB>.*` ketika `targetDB` ditentukan; periksa pula output stderr `mongorestore` (`"0 document(s) restored"`) agar memberi peringatan jelas bila 0 dokumen dipulihkan.
- **Test yang harus ditambah:**
  - Unit test konstruksi argumen CLI `buildMongoDumpArgs` dan `buildMongoRestoreArgs` di `internal/services/mongo_services_test.go`: menguji pemilihan 1 koleksi, 3 dari 5 koleksi (`--excludeCollection`), restore lintas nama database (`--nsFrom`/`--nsTo`), serta penolakan skrip dummy `isDHubPortableTool`.
- **Kriteria selesai:**
  - [ ] Backup/Restore tidak pernah mengeksekusi skrip dummy `DHUB_PORTABLE_BACKUP_TOOL_V1` dan melaporkan sukses palsu.
  - [ ] Memilih lebih dari satu koleksi saat backup mencadangkan seluruh koleksi yang dipilih ke dalam arsip.
  - [ ] Restore arsip dari `db_a` ke `db_b` memetakan namespace dengan benar menggunakan `--nsFrom`/`--nsTo`.

---

### MG-08 — Tab Validation di `MongoCollectionModal` menimpa skema `$jsonSchema` eksisting dengan stub kosong
- **Kategori / Prio / Effort:** BUG / P0 / S
- **Lokasi:** `frontend/src/components/modals/MongoCollectionModal.tsx:63-65, 82-121, 256-272`
- **Masalah:** Saat pengguna membuka **Manage Collection** (`MongoCollectionModal`) untuk sebuah koleksi, fungsi `loadCollectionData` (`baris 82-121`) hanya memanggil `getIndexes()` dan `stats()`, tanpa pernah memanggil `db.getCollectionInfos({ name: collection })` untuk membaca opsi `validator`, `validationLevel`, dan `validationAction` yang sudah terpasang di server. State `validatorJson` selalu diinisialisasi dengan stub statis:

  ```tsx
  // frontend/src/components/modals/MongoCollectionModal.tsx:63-65
  const [validatorJson, setValidatorJson] = useState('{\n  "$jsonSchema": {\n    "bsonType": "object"\n  }\n}');
  const [validationLevel, setValidationLevel] = useState<'strict' | 'moderate' | 'off'>('strict');
  const [validationAction, setValidationAction] = useState<'error' | 'warn'>('error');
  ```

  Jika pengguna membuka tab **Validation** untuk melihat aturan skema saat ini — atau hanya ingin mengubah `validationLevel` dari `strict` ke `moderate` lalu menekan **Apply Validation Rules** (`baris 263`) — perintah `collMod` langsung menimpa seluruh aturan `$jsonSchema` produksi dengan `{ "$jsonSchema": { "bsonType": "object" } }`!
- **Dampak:** Kehilangan permanen skema validasi koleksi (`required`, `properties`, constraint bisnis) di server MongoDB begitu pengguna menekan tombol Apply di tab Validation.
- **Cara reproduksi:**
  1. Buat koleksi dengan validator: `db.createCollection("accounts", { validator: { $jsonSchema: { bsonType: "object", required: ["email"] } }, validationAction: "warn" })`.
  2. Klik kanan koleksi `accounts` → **Manage Collection** → buka tab **Validation**.
  3. Editor menampilkan stub kosong tanpa `required: ["email"]` dan `validationAction` kembali ke `"error"`. Klik **Apply Validation Rules** — validator asli hilang tertimpa.
- **Langkah perbaikan:**
  1. Pastikan `db.getCollectionInfos({ name: "..." })` didukung di `executeDBMethod` (`internal/driver/mongodb/shell_exec.go`, memanggil `db.ListSpecifications` / `ListCollections` dengan filter `{name: collName}` dan mengembalikan `options.validator`, `options.validationLevel`, `options.validationAction`, `options.timeseries`, `options.clusteredIndex`, `options.expireAfterSeconds`).
  2. Di `loadCollectionData` (`MongoCollectionModal.tsx:82`), panggil `db.getCollectionInfos({ name: ${JSON.stringify(collection)} })` dengan `skipHistory: true`, lalu isi `validatorJson` dengan `JSON.stringify(options.validator, null, 2)` (jika sudah ada validator) atau tandai status `"No validator configured"` serta isi `validationLevel` dan `validationAction` sesuai nilai aktual koleksi.
  3. Nonaktifkan tombol **Apply Validation Rules** sampai `loadCollectionData` selesai tanpa error agar kondisi gagal muat tidak menimpa validator server.
- **Test yang harus ditambah:**
  - Unit test di `internal/driver/mongodb/mongodb_test.go` (dan integration test bila tersedia) untuk `db.getCollectionInfos({ name: "accounts" })` yang memverifikasi pengembalian field `options.validator`, `options.validationLevel`, dan `options.validationAction`.
- **Kriteria selesai:**
  - [ ] Membuka tab **Validation** di `MongoCollectionModal` menampilkan `$jsonSchema`, `validationLevel`, dan `validationAction` aktual yang tersimpan di server.
  - [ ] Mengubah `validationLevel` saja lalu menekan Apply mempertahankan seluruh definisi `validator` yang ada.

---

### MG-09 — Template awal Query Console MongoDB memakai komentar SQL `--` yang langsung gagal dieksekusi
- **Kategori / Prio / Effort:** BUG / P1 / S
- **Lokasi:**
  - `frontend/src/components/layout/DatabaseExplorer.tsx:3081-3086`
  - `frontend/src/components/layout/RightSidebar.tsx:98-103`
  - `frontend/src/components/sidebar/ConsoleList.tsx:280-285`
  - `internal/driver/mongodb/shell_parser.go:36-114, 187-291` (`splitMongoShellStatements`, `parseMongoStatement`)
- **Masalah:** Ketika pengguna membuka tab **New Query Console** pada koneksi MongoDB dari tiga titik masuk UI (`DatabaseExplorer`, `RightSidebar`, `ConsoleList`), template awal yang disisipkan ke editor menggunakan sintaks komentar SQL `--`:

  ```ts
  // frontend/src/components/layout/DatabaseExplorer.tsx:3083
  content: activeConn?.driver === 'mongodb'
    ? `-- MongoDB Query Console (${activeConn.name})\n-- Examples: show collections | db.collection.find({})\nshow collections;\n`
  ```

  Sementara itu, `splitMongoShellStatements` (`shell_parser.go:36`) hanya mengenali komentar JavaScript `//` dan `/* ... */`. Baris `-- MongoDB Query Console ...` tidak dianggap komentar dan diteruskan sebagai statement mandiri ke `parseMongoStatement`, yang langsung gagal dengan error:
  `unrecognized MongoDB statement: -- MongoDB Query Console (...)`!
- **Dampak:** Pengalaman pertama (first-run UX) saat membuka Query Console MongoDB dan menekan **Run** (`Ctrl+Enter`) langsung menghasilkan error merah meskipun pengguna belum mengetik apa pun.
- **Cara reproduksi:**
  1. Hubungkan koneksi MongoDB, klik tombol **New Console** di sidebar.
  2. Langsung klik **Run** — eksekusi gagal pada baris pertama `-- MongoDB Query Console (...)`.
- **Langkah perbaikan:**
  1. Ganti awalan komentar pada template awal MongoDB di `DatabaseExplorer.tsx:3083`, `RightSidebar.tsx:100`, dan `ConsoleList.tsx:282` dari `--` menjadi `//` (`// MongoDB Query Console ...`).
  2. Sebagai pengaman kompatibilitas terhadap konsol lama yang sudah tersimpan di SQLite lokal pengguna (dan potongan komentar dari generator umum), ajarkan `splitMongoShellStatements` (`shell_parser.go:55`) untuk juga melewati komentar baris diawali `--` pada awal baris di luar string/regex (tetap berhati-hati agar operator decrement `--x` di ekspresi JS tidak terpotong: hanya anggap `--` sebagai komentar apabila berada di awal baris/setelah whitespace dan diikuti spasi atau akhir baris).
- **Test yang harus ditambah:**
  - `TestSplitMongoShellStatements_Comments` di `internal/driver/mongodb/mongodb_test.go`: menguji `// comment`, `/* block */`, serta konsol warisan `-- MongoDB Query Console\nshow collections;`.
- **Kriteria selesai:**
  - [ ] Seluruh template Query Console baru untuk MongoDB menggunakan komentar `//`.
  - [ ] Menekan **Run** langsung pada konsol baru maupun konsol lama yang tersimpan berhasil menjalankan `show collections`.

---

### MG-10 — Nama koleksi dengan titik/tanda hubung (`fs.files`, `my-coll`) mematahkan Drop/Clear Collection dan generator DML
- **Kategori / Prio / Effort:** BUG / P1 / S
- **Lokasi:**
  - `frontend/src/components/layout/DatabaseExplorer.tsx:2388, 2482`
  - `frontend/src/components/grid/gridFormatters.ts:474, 682` (`buildUpdateSql`, copy format `mongo_insert`)
  - `internal/driver/mongodb/mongodb.go:572-575` (`PreviewChanges`)
- **Masalah:** Beberapa fitur UI menyusun perintah shell MongoDB dengan interpolasi notasi titik `db.${name}.<method>()` alih-alih `db.getCollection(${JSON.stringify(name)}).<method>()`:
  1. Di `DatabaseExplorer.tsx:2388` (**Clear All Documents**) dan `baris 2482` (**Drop Collection**), kode mengirim `db.${obj.name}.deleteMany({})` dan `db.${obj.name}.drop()`. Padahal GridFS secara standar membuat koleksi bernama `fs.files` dan `fs.chunks`, dan banyak aplikasi memakai nama ber-titik (`audit.2025`) atau tanda hubung (`user-sessions`).
     - Untuk `db.fs.files.drop()`, `parseMongoStatement` (`shell_parser.go:240-265`) memotong titik pertama sehingga menganggap koleksi target adalah `fs` dan rantai method adalah `files` diikuti `drop()`, lalu gagal dengan error `unsupported collection method: files`!
  2. Di `gridFormatters.ts:474` (`db.${tableName}.insertMany(...)`) dan `baris 682` (`db.${safeTable}.updateOne(...)`), nama koleksi dengan tanda hubung menghasilkan sintaks MQL tidak valid `db.user-sessions.insertMany(...)` saat disalin pengguna ke `mongosh` atau Query Console.
  3. Di `PreviewChanges` (`mongodb.go:572-575`), preview `deleteOne` dan `updateOne` pun menggunakan `fmt.Sprintf("db.%s.updateOne(...)", changes.Table)` tanpa `getCollection` apabila nama koleksi memiliki titik/spasi/tanda hubung.

  ```tsx
  // frontend/src/components/layout/DatabaseExplorer.tsx:2482
  await ExecuteQuery(activeConn.id, `db.${obj.name}.drop()`, currentDb); // gagal pada "fs.files"!
  ```
- **Dampak:** Pengguna tidak dapat menghapus atau mengosongkan koleksi GridFS (`fs.files`, `fs.chunks`), koleksi bertitik (`system.profile`, `events.v2`), atau koleksi dengan karakter khusus dari sidebar, dan hasil **Copy as Mongo Insert / Preview DML** menghasilkan MQL yang gagal dijalankan.
- **Cara reproduksi:**
  1. Unggah satu file lewat GridFS Manager sehingga muncul koleksi `fs.files` dan `fs.chunks` di sidebar.
  2. Klik kanan `fs.files` → **Drop Collection** → konfirmasi. Operasi gagal karena parser menafsirkan `.files` sebagai nama method pada koleksi `fs`.
- **Langkah perbaikan:**
  1. Buat helper kecil di frontend (`formatMongoCollRef(name: string): string` — gunakan `db.${name}` hanya bila `/^[A-Za-z_][A-Za-z0-9_]*$/` cocok dan bukan kata kunci method `db` seperti `stats`/`dropDatabase`/`runCommand`/`getCollection`; selain itu kembalikan `db.getCollection(${JSON.stringify(name)})`) dan helper setara `formatMongoCollectionTarget(name string) string` di `internal/driver/mongodb/bson_codec.go`.
  2. Ganti interpolasi `db.${...}` di `DatabaseExplorer.tsx:2388, 2482`, `gridFormatters.ts:474, 682`, dan `mongodb.go:561, 572, 579` dengan helper tersebut.
  3. Tambahkan juga dukungan koleksi bertitik `db.a.b.find()` di `parseMongoStatement` (`shell_parser.go:240`) dengan memindai segmen dari kanan untuk menemukan method koleksi pertama yang memiliki tanda kurung `(...)` (sama seperti perilaku `mongosh` Proxy objek `db.fs.files.find()`).
- **Test yang harus ditambah:**
  - `TestParseMongoStatement_DottedCollectionNames` di `internal/driver/mongodb/mongodb_test.go`: menguji `db.fs.files.find({})`, `db.fs.chunks.drop()`, dan `db.getCollection("my-coll.v1").deleteMany({})`.
- **Kriteria selesai:**
  - [ ] Drop Collection, Clear Collection, Preview DML, dan Copy as Mongo Insert berfungsi mulus pada koleksi `fs.files`, `user-events`, dan nama dengan spasi/karakter khusus.
  - [ ] `db.fs.files.find()` di Query Console mengenali `fs.files` sebagai nama koleksi dan `find()` sebagai method.

---

### MG-11 — Bug koneksi, auth `MONGODB-X509`/`PLAIN`, override URI, SSH multi-host, `SSLKeyPath` `mongodump`, dan kebocoran password error
- **Kategori / Prio / Effort:** BUG / P1 / M
- **Lokasi:**
  - `internal/manager/session_manager.go:708-746` (`resolveSSHRemoteTarget`), `761-886` (`buildMongoDriver`), `970-1056` (`buildHTTPDriverTLSConfig`)
  - `internal/driver/mongodb/mongodb.go:52-75` (`Connect`)
  - `internal/services/schema_backup_service.go:52-74` (`withSSHTunnel`), `1572-1620` (`buildMongoToolsCommonArgs`)
  - `frontend/src/components/modals/ConnectionDialog.tsx:272-277, 393-400, 1180-1236`
- **Masalah:** Audit alur koneksi dari `ConnectionDialog` hingga `buildMongoDriver` dan `mongodump` menemukan enam cacat integrasi:
  1. **`MONGODB-X509` dan `PLAIN` (LDAP) gagal autentikasi:** `ConnectionDialog.tsx:273` menginisialisasi `authSource: 'admin'` untuk semua mekanisme, dan `buildMongoDriver` (`session_manager.go:824-836`) hanya menetapkan `options.Credential` apabila `cfg.Username != ""`. Menurut spesifikasi `go.mongodb.org/mongo-driver` (`connstring.go:299-304, 732-738`), `MONGODB-X509` **wajib** memakai `AuthSource: "$external"`, boleh memiliki `Username == ""` (diekstrak server dari subjek sertifikat klien X.509), dan menolak `Password != ""`. `PLAIN` (LDAP SASL) dan `MONGODB-AWS` juga secara default memakai `$external`, bukan `admin`.
  2. **Opsi di dalam URI `mongodb://` / `mongodb+srv://` ditimpa diam-diam oleh default UI:** Saat pengguna menempelkan URI lengkap `mongodb+srv://u:p@cluster.mongodb.net/mydb?authSource=$external&readPreference=secondary` ke kolom Host, state form `ConnectionDialog` tetap menyimpan default `authSource: "admin"` dan `readPreference: "primaryPreferred"`. Di `buildMongoDriver` (`session_manager.go:824-863`), setelah `clientOpts.ApplyURI(uri)`, pemanggilan `.SetAuth(...)` dan `.SetReadPreference(...)` menimpa opsi yang sudah di-parse dari URI!
  3. **Multi-host Replica Set URI mematahkan SSH tunnel & rewrite host:** `resolveSSHRemoteTarget` (`session_manager.go:714`) dan `buildMongoDriver` (`baris 795`) memakai `url.Parse(rawHost)`. Untuk URI standar Replica Set `mongodb://node1:27017,node2:27017/mydb?replicaSet=rs0`, `u.Host` bernilai `"node1:27017,node2:27017"` sehingga `u.Hostname()` gagal mengisolasi host pertama atau menolak port ber-koma, dan SSH tunnel juga perlu menambahkan `directConnection=true` saat memetakan satu node ke `127.0.0.1:<localPort>` agar driver tidak mencoba dial balik ke hostname internal replica set yang tak terjangkau dari mesin lokal!
  4. **`withSSHTunnel` di `schema_backup_service.go:58` tidak mengurai URI MongoDB:** Saat koneksi disimpan dengan URI di kolom `Host` dan `Port: 0`, `withSSHTunnel` mencoba membuka tunnel SSH ke `mongodb://...:0` sehingga backup/restore via SSH langsung gagal.
  5. **Ketidakcocokan `SSLKeyPath` pada `mongodump`/`mongorestore`:** `buildHTTPDriverTLSConfig` (`session_manager.go:994`) meminta file terpisah `SSLCertPath` + `SSLKeyPath`, sedangkan `buildMongoToolsCommonArgs` (`schema_backup_service.go:1605`) meneruskan `--sslPEMKeyFile <SSLCertPath>` dan mengabaikan `SSLKeyPath` sama sekali. CLI `mongodump` mewajibkan satu file PEM gabungan berisi sertifikat sekaligus private key pada `--sslPEMKeyFile`, sehingga mTLS yang berhasil di `Connect` gagal saat `BackupDatabase`.
  6. **Kebocoran password URI pada pesan error koneksi:** Di `mongodb.go:61` (`fmt.Errorf("mongo connect failed: %w", err)`) dan `session_manager.go:789`, error dari `url.Parse` atau `connstring.Parse` dapat menyertakan URI mentah berisi password sebelum melewati `store.RedactConnectionURI`.
- **Dampak:** Pengguna enterprise dengan sertifikat klien X.509, LDAP (`PLAIN`), URI Atlas/Replica Set kustom, atau SSH tunnel gagal terhubung atau gagal melakukan backup, serta kredensial berisiko bocor ke log/toast error. Logika `resolveSSHRemoteTarget` dan `withSSHTunnel` berada di kode bersama `session_manager.go` / `schema_backup_service.go` (lihat `plan_shared.md`).
- **Cara reproduksi:**
  1. Pilih autentikasi `MONGODB-X509` di `ConnectionDialog` dengan sertifikat klien valid dan kosongkan Username/Password → `AuthMechanism` tidak pernah dipasang karena `cfg.Username == ""`, dan bila Username diisi, `AuthSource: "admin"` ditolak oleh MongoDB (`MONGODB-X509 requires $external`).
  2. Masukkan URI `mongodb://user:rahasia@host1:27017,host2:27017/app?readPreference=secondary` dengan SSH tunnel aktif → resolusi target SSH gagal pada `u.Host` ber-koma, dan tanpa SSH pun `readPreference` tertimpa menjadi `primaryPreferred`.
- **Langkah perbaikan:**
  1. Di `buildMongoDriver` (`session_manager.go:785-875`):
     - Parse URI menggunakan `connstring.ParseAndValidate` milik `go.mongodb.org/mongo-driver/x/mongo/driver/connstring` (bukan `net/url` mentah) untuk mendeteksi daftar `Hosts` (`hosts[0]`), apakah `AuthSource`, `AuthMechanism`, `ReadPreference`, dan `SSL` sudah disetel di dalam URI, sehingga nilai `ExtraParams` UI hanya diterapkan bila **belum** ditentukan secara eksplisit di URI.
     - Untuk `authMechanism == "MONGODB-X509"`, selalu bangun `options.Credential{AuthMechanism: "MONGODB-X509", AuthSource: "$external", Username: cfg.Username}` walaupun `cfg.Username == ""` dan pastikan `Password` dikosongkan. Untuk `"PLAIN"` dan `"MONGODB-AWS"`, gunakan default `AuthSource: "$external"` bila `authSource` kosong.
     - Saat melalui SSH tunnel (`sshTunnel != nil`), ekstrak host:port pertama dari `cs.Hosts[0]`, arahkan ke `127.0.0.1:<localPort>`, dan panggil `clientOpts.SetDirect(true)` kecuali pengguna secara eksplisit menonaktifkannya, agar topologi discovery tidak membelok ke alamat privat remote.
     - Bungkus seluruh error yang dikembalikan dari `buildMongoDriver` dan `MongoDBDriver.Connect` dengan `store.RedactConnectionURI(err.Error())`.
  2. Di `ConnectionDialog.tsx:1180-1236`, saat pengguna memilih `MONGODB-X509`, sembunyikan/nonaktifkan input Password, ubah placeholder Username menjadi opsional (subjek DN sertifikat), dan otomatis ubah `authSource` ke `$external` (serta untuk `PLAIN`).
  3. Di `withSSHTunnel` (`schema_backup_service.go:52`) dan `buildMongoToolsCommonArgs` (`baris 1572`), gunakan parser host URI yang sama (lihat `plan_shared.md`), tambahkan `--directConnection` saat melalui SSH tunnel, dan apabila `SSLCertPath` serta `SSLKeyPath` terpisah keduanya diisi, gabungkan sementara ke file temp `0600` (`defer os.Remove(...)`) untuk diteruskan ke `--sslPEMKeyFile`.
- **Test yang harus ditambah:**
  - Perluas `internal/manager/session_manager_mongo_test.go`: uji `MONGODB-X509` tanpa username (`AuthSource == "$external"`), `PLAIN`, pelestarian `readPreference=secondary` & `authSource=$external` dari URI, multi-host URI dengan SSH rewrite + `Direct == true`, dan redaksi password saat URI cacat.
- **Kriteria selesai:**
  - [ ] Autentikasi `MONGODB-X509` dan `PLAIN` berhasil terhubung dengan `AuthSource: "$external"`.
  - [ ] Opsi yang ditulis di dalam URI `mongodb://` / `mongodb+srv://` tidak ditimpa default form UI.
  - [ ] SSH tunnel bekerja baik untuk koneksi driver maupun `mongodump`/`mongorestore` (termasuk multi-host URI dan mTLS `SSLCertPath` + `SSLKeyPath`).
  - [ ] Tidak ada password mentah yang muncul pada string error koneksi.

---

### MG-12 — Export `ejson` kehilangan tipe BSON dan Import gagal memetakan `json.Number` pada wrapper Extended JSON v2
- **Kategori / Prio / Effort:** BUG / P1 / M
- **Lokasi:**
  - `internal/services/export_service.go:525-545, 792-803, 1085-1160` (`ExportQueryToFile`, `ImportData`)
  - `internal/driver/mongodb/bson_codec.go:247-400` (`coerceValueForBson`, `coerceMapForBson`)
- **Masalah:**
  1. **Export format `ejson` kehilangan semua informasi tipe BSON:** Di `export_service.go:792-803`, eksportir mengambil baris dari `QueryResult` yang nilainya sudah dikonversi ke string/map tampilan oleh `bsonValueToCleanValue` (`"65f1..."`, `"2025-01-01T00:00:00Z"`, `"19.99"`), menyusunnya ke `bson.D`, lalu memanggil `bson.MarshalExtJSON(doc, false, false)`. Karena input ke `MarshalExtJSON` sudah berupa Go `string` biasa (bukan `primitive.ObjectID`, `primitive.DateTime`, atau `primitive.Decimal128`), output file `.ejson` **sama sekali tidak mengandung `$oid`, `$date`, atau `$numberDecimal`** — isinya hanyalah JSON datar biasa!
  2. **Import JSON/NDJSON/EJSON gagal mengenali `json.Number` pada wrapper Extended JSON v2:** `export_service.go:1095` menggunakan `dec := json.NewDecoder(...)` dengan `dec.UseNumber()`. Akibatnya setiap angka di dalam objek yang didekode bertipe `json.Number` (alias string), bukan `float64`. Ketika dokumen masuk ke `coerceMapForBson` (`bson_codec.go:366-400`):
     - Untuk `{"$date": 1700000000000}`, kode hanya memeriksa `case string:` dan `case float64:` (`baris 371-379`). Karena `1700000000000` bertipe `json.Number`, pencocokan gagal dan data tersimpan sebagai sub-dokumen mentah `{"$date": 1700000000000}` alih-alih `primitive.DateTime`!
     - Format Canonical EJSON v2 `{"$date": {"$numberLong": "1700000000000"}}`, `{"$numberInt": "42"}`, `{"$numberDouble": "3.14"}`, `{"$binary": {"base64": "...", "subType": "04"}}`, `{"$uuid": "..."}`, `{"$regularExpression": {"pattern": "...", "options": "i"}}`, dan `{"$timestamp": {"t": 1700000000, "i": 1}}` sama sekali belum ditangani di `coerceMapForBson`!

  ```go
  // internal/driver/mongodb/bson_codec.go:370-382
  if v, ok := m["$date"]; ok {
      switch dv := v.(type) {
      case string: ...
      case float64: ... // json.Number dan map{"$numberLong": ...} terlewat!
      }
  }
  ```
- **Dampak:** Melakukan Export ke Extended JSON lalu mengimpornya kembali ke koleksi baru mengubah `ObjectId`, `Date`, `Decimal128`, `UUID`, dan `Timestamp` menjadi string atau sub-dokumen `$numberInt`/`$date` mentah. Arsitektur pipeline export/import berada di `export_service.go` (lihat `plan_shared.md`), sedangkan dekoder BSON berada di `bson_codec.go`.
- **Cara reproduksi:**
  1. Ekspor koleksi berisi `ObjectId` dan `ISODate` menggunakan format **Extended JSON (`ejson`)**. Buka file hasil ekspor: tidak ada `{"$oid": ...}` maupun `{"$date": ...}`.
  2. Impor file EJSON standar dari `mongoexport` yang berisi `{"createdAt": {"$date": {"$numberLong": "1700000000000"}}, "count": {"$numberInt": "5"}}` — `createdAt` dan `count` tersimpan sebagai nested object `{"$date": ...}` dan `{"$numberInt": "5"}`, bukan `Date` dan `Int32`!
- **Langkah perbaikan:**
  1. Untuk Import dokumen JSON/NDJSON/EJSON ke MongoDB (`export_service.go` / helper baru di `internal/driver/mongodb`): alih-alih mendecode ke `map[string]any` lalu menebak manual di `coerceMapForBson`, baca setiap objek JSON mentah (`json.RawMessage`) dan unmarshal langsung menggunakan `bson.UnmarshalExtJSON(rawBytes, false, &doc)` ke `bson.D`! Pustaka resmi `mongo-driver` secara native menangani seluruh spesifikasi Extended JSON v2 (baik Canonical maupun Relaxed, termasuk `json` angka bulat → `int32`/`int64`, `$oid`, `$date` ISO maupun `$numberLong`, `$numberDecimal`, `$binary`, `$uuid`, `$regularExpression`, `$timestamp`) sekaligus menjaga urutan field dokumen.
  2. Lengkapi juga `coerceMapForBson` (`bson_codec.go:366`) agar mendukung `json.Number` dan seluruh wrapper EJSON v2 untuk jalur internal lainnya.
  3. Untuk Export format `ejson` pada koneksi `mongodb` (`export_service.go:792`, lihat juga MG-27 dan `plan_shared.md`), jalankan cursor MongoDB langsung ke `bson.Raw` / `bson.D` dan tulis menggunakan `bson.MarshalExtJSON(rawDoc, canonical, false)` tanpa melewati perataan `bsonValueToCleanValue`.
- **Test yang harus ditambah:**
  - `TestExtJSONRoundTrip_AllWrappers` di `internal/driver/mongodb/mongodb_test.go` dan `internal/services/mongo_services_test.go`: menguji export `ejson` + import kembali untuk `ObjectID`, `DateTime` (sebelum dan sesudah epoch 1970), `Decimal128`, `Int32`, `Int64`, `Double`, `Binary` UUID, `Regex`, dan `Timestamp`.
- **Kriteria selesai:**
  - [ ] File hasil Export `ejson` menghasilkan Extended JSON v2 valid berisi `$oid`, `$date`, `$numberDecimal`, `$binary`, dll.
  - [ ] Import file keluaran `mongoexport` (Canonical maupun Relaxed EJSON v2) memulihkan seluruh tipe BSON asli dan urutan key dokumen tanpa menyisakan objek wrapper `$numberInt`/`$date` mentah.

---

### MG-13 — Literal regex `/a)b/` mematahkan `findMatchingParen`/`splitTopLevelArgs` dan helper `Timestamp`/`BinData`/`MinKey`/`MaxKey` belum didukung
- **Kategori / Prio / Effort:** BUG / P1 / M
- **Lokasi:**
  - `internal/driver/mongodb/shell_parser.go:130-169, 392` (`findMatchingParen` di parser shell)
  - `internal/driver/mongodb/bson_codec.go:796-965` (`convertShellHelperCall`, `findMatchingParen`, `splitTopLevelArgs`)
- **Masalah:**
  1. `splitMongoShellStatements` (`shell_parser.go:36`) sudah melacak literal regex `/.../`, tetapi `findMatchingParen` (`shell_parser.go:130` dan duplikatnya di `bson_codec.go:858`) serta `splitTopLevelArgs` (`bson_codec.go:905`) **hanya melacak tanda kutip `'` dan `"` tanpa melacak literal regex `/.../`**! Akibatnya:
     - Query `db.logs.find({ msg: /err(1|2)/ })` atau `db.logs.find({ msg: /a)b/ })` berhenti memindai argumen `find(` tepat pada karakter `)` di dalam regex, lalu gagal dengan error `expected '.' before chained method at: b/ })`!
     - Query `db.logs.find({ msg: /a,b/ }, { msg: 1 })` membelah argumen pada koma `,` di dalam `/a,b/`, merusak filter dan projection!
     - Query dengan tanda kutip di dalam regex `db.logs.find({ msg: /don't/ })` mengaktifkan `inSingle = true` hingga akhir ekspresi dan gagal parse!
  2. `convertShellHelperCall` (`bson_codec.go:796-855`) baru mendukung `ObjectId`, `ISODate`, `Date`, `NumberLong`, `NumberInt`, `NumberDecimal`, `UUID`, dan `RegExp`, tetapi **belum mendukung** konstruktor standar `mongosh`: `Timestamp(t, i)` (atau `Timestamp({ t: ..., i: ... })`), `BinData(subtype, base64)`, `HexData(subtype, hex)`, `MinKey()`, `MaxKey()`, `Int32(...)`, `Long(...)`, `Double(...)`, dan `Decimal128(...)` (alias modern `mongosh`).

  ```go
  // internal/driver/mongodb/bson_codec.go:858-875 — tidak melacak literal regex `/.../`!
  func findMatchingParen(s string, openIdx int) int {
      inSingle, inDouble, escaped := false, false, false
      ...
  ```
- **Dampak:** Query pencocokan pola regex yang umum dipakai developer (grup `(a|b)`, kuantifier/koma `/\d{1,3}/`, apostrof `/can't/`) maupun penyisipan/filter tipe `Timestamp`, `BinData`, `MinKey`, `MaxKey`, dan konstruktor modern `mongosh` (`Int32`, `Long`, `Decimal128`) gagal dieksekusi di Query Console.
- **Cara reproduksi:**
  1. Jalankan `db.users.find({ name: /^(alice|bob)$/i })` di Query Console → gagal dengan `expected '.' before chained method at: /i })`.
  2. Jalankan `db.oplog.find({ ts: { $gt: Timestamp(1700000000, 1) } })` → gagal parse karena `Timestamp(...)` tidak dikonversi ke `{"$timestamp": {"t": 1700000000, "i": 1}}`.
- **Langkah perbaikan:**
  1. Satukan implementasi `findMatchingParen` (hapus duplikasi antara `shell_parser.go:130` dan `bson_codec.go:858`) dan tambahkan pelacakan literal regex `/.../` (termasuk character class `[...]` di dalam regex agar `/` atau `)` di dalam `[/)]` tidak menutup regex lebih awal) pada `findMatchingParen` maupun `splitTopLevelArgs`.
  2. Perluas `convertShellHelperCall` (`bson_codec.go:796`) untuk mengonversi konstruktor `mongosh` berikut ke Extended JSON v2:
     - `Timestamp(t, i)` dan `Timestamp({t, i})` → `{"$timestamp":{"t":<t>,"i":<i>}}`
     - `BinData(subType, base64)` → `{"$binary":{"base64":"<b64>","subType":"<2-hex>"}}`
     - `HexData(subType, hex)` → dekode hex ke base64 lalu hasilkan `$binary`
     - `MinKey()` / `MaxKey()` → `{"$minKey":1}` / `{"$maxKey":1}`
     - Alias `mongosh` modern: `Int32(x)` → `NumberInt`, `Long(x)` → `NumberLong`, `Decimal128(x)` → `NumberDecimal`, `Double(x)` → `{"$numberDouble":"<x>"}`.
- **Test yang harus ditambah:**
  - `TestRegexWithParensCommasQuotes` dan `TestConvertShellHelpers_ExtendedTypes` di `internal/driver/mongodb/mongodb_test.go`: menguji `/^(alice|bob)$/i`, `/\d{1,3}/`, `/don't/`, `/[)/]/`, `Timestamp(1700000000, 1)`, `BinData(0, "YWJj")`, `MinKey()`, `MaxKey()`, `Int32(10)`, `Long("9007199254740993")`, dan `Decimal128("9.99")`.
- **Kriteria selesai:**
  - [ ] Ekspresi regex berisi tanda kurung `()`, koma `,`, kutip `'/"`, dan character class `[...]` berhasil diparse dan dieksekusi di seluruh method shell.
  - [ ] Konstruktor `Timestamp`, `BinData`, `HexData`, `MinKey`, `MaxKey`, `Int32`, `Long`, `Double`, dan `Decimal128` terkonversi ke tipe BSON yang tepat.

---

### MG-14 — `aggregate` tanpa batas memori berisiko OOM, `.limit(N)` memicu `HasMore` palsu, kebocoran cursor `runCommandDoc`, dan ketiadaan `killOp` saat cancel
- **Kategori / Prio / Effort:** BUG / P1 / M
- **Lokasi:**
  - `internal/driver/mongodb/shell_exec.go:548-646` (`executeFindChain`, `executeAggregateChain`), `693-732` (`runCommandDoc`), `178-212`
  - `internal/driver/mongodb/mongodb.go:34-46, 513-539`
  - `internal/services/query_service.go:274-310` (`CancelQuery`)
- **Masalah:**
  1. **`executeAggregateChain` memuat seluruh hasil ke memori (`cursor.All`) tanpa batas:** Berbeda dengan `executeFindChain` yang membatasi default `1000` dokumen, `executeAggregateChain` (`shell_exec.go:636`) memanggil `cursor.All(ctx, &docs)` tanpa batas jumlah dokumen! Menjalankan `db.big_events.aggregate([{ $match: {} }])` pada koleksi 5 juta dokumen akan mengalokasikan jutaan `bson.D` di RAM hingga proses DHub mengalami **Out-Of-Memory (OOM) crash**.
  2. **`.limit(1000)` eksplisit memicu badge `HasMore` palsu:** Di `executeFindChain` (`shell_exec.go:595-618`), saat pengguna tidak menulis `.limit()`, kode memasang `effectiveLimit = 1000` lalu meminta `effectiveLimit + 1` dokumen untuk mendeteksi `hasMore`. Namun ketika pengguna **secara eksplisit** menulis `db.users.find().limit(10)` dan koleksi berisi 50 dokumen, kode hanya mengambil 10 dokumen dan menyetel `hasMore = len(docs) == int(userLimit)` → `true` bahkan ketika koleksi persis berisi 10 dokumen, atau membingungkan paginasi UI! Sebaiknya selalu fetch `limit + 1` hanya saat mendeteksi ketersediaan halaman berikutnya atau pisahkan `userLimit` dari cap pengaman memori (`maxFetchCap = 10000`).
  3. **`runCommandDoc` membocorkan cursor di server MongoDB:** Ketika pengguna menjalankan `db.runCommand({ find: "events" })` atau `db.runCommand({ aggregate: "events", pipeline: [...], cursor: {} })`, respons MongoDB berisi `cursor: { id: NumberLong("123456"), ns: "db.events", firstBatch: [...] }`. `runCommandDoc` (`shell_exec.go:715`) langsung mengembalikan dokumen mentah tersebut tanpa menutup cursor `id != 0` (`killCursors`) ataupun mengekstrak batch secara bersih, sehingga cursor menggantung di server selama 10 menit (`cursorTimeoutMillis`).
  4. **Pembatalan query (`CancelQuery`) tidak menghentikan operasi berat di server MongoDB:** `QueryService.CancelQuery` (`query_service.go:296`) hanya memanggil `cancel()` pada `context.Context` Go. Di `go.mongodb.org/mongo-driver`, pembatalan konteks memang memutus pembacaan socket lokal, tetapi operasi server yang sedang berjalan tanpa yield cepat (seperti `$group` besar, pembuatan index, atau `countDocuments` penuh tanpa `maxTimeMS`) **terus membakar CPU/IO di `mongod`** sampai selesai!
- **Dampak:** Aplikasi desktop dapat crash karena kehabisan memori saat agregasi koleksi besar, cursor menumpuk di server, dan tombol **Cancel** di Query Console tidak benar-benar menghentikan eksekusi berat di `mongod`. Kontrak pembatalan query lintas-driver berada di `query_service.go` / `driver.go` (lihat `plan_shared.md`).
- **Cara reproduksi:**
  1. Jalankan `db.million_docs.aggregate([{ $project: { _id: 1, payload: 1 } }])` tanpa stage `$limit` → konsumsi RAM DHub melonjak drastis karena `cursor.All` menarik seluruh koleksi.
  2. Jalankan agregasi lambat, klik **Stop/Cancel** di UI, lalu buka `db.currentOp({ active: true })` — operasi masih aktif di server MongoDB.
- **Langkah perbaikan:**
  1. Di `executeAggregateChain` (`shell_exec.go:630-645`), ganti `cursor.All` dengan loop `cursor.Next(ctx)` yang dibatasi cap pengaman memori (mis. default `maxInMemoryDocs = 5000`, kecuali pipeline diakhiri `$out` atau `$merge` yang memang hanya mengembalikan 0 dokumen), baca `maxInMemoryDocs + 1` untuk menyetel `QueryResult.HasMore = true`, lalu `defer cursor.Close(ctx)` agar cursor server segera dibersihkan.
  2. Di `executeFindChain` (`shell_exec.go:595`), gunakan teknik `fetchLimit = targetLimit + 1` secara konsisten lalu potong `docs = docs[:targetLimit]` untuk menentukan `HasMore` secara akurat tanpa false positive saat `totalDocs == targetLimit`.
  3. Di `MongoDBDriver`, sertakan `comment` unik per eksekusi (`opts.Find().SetComment(opToken)`, `opts.Aggregate().SetComment(opToken)`) ketika menjalankan query, dan implementasikan interface opsional `QueryCanceller` (`CancelExecution(ctx context.Context, opToken string) error`) yang mencari `currentOp` dengan `command.comment == opToken` lalu memanggil `admin.RunCommand({ killOp: 1, op: opid })` melalui koneksi kontrol dengan timeout singkat (`3s`), selaras dengan `query_service.go` (lihat `plan_shared.md`).
  4. Di `runCommandDoc` (`shell_exec.go:715`), jika respons berisi `cursor.id != 0` dan pengguna tidak meminta cursor mentah untuk `getMore`, kirim `killCursors` terbaik-usaha (`best-effort`) agar cursor tidak bocor, atau ekstrak `cursor.firstBatch` ke `docsToQueryResult`.
- **Test yang harus ditambah:**
  - Unit/integration test di `internal/driver/mongodb/mongodb_test.go`: verifikasi batas baca `executeAggregateChain` (`HasMore == true` dan `cursor.Close` dipanggil), akurasi `HasMore` saat jumlah dokumen sama persis dengan `.limit(10)`, serta korelasi `comment` → `killOp`.
- **Kriteria selesai:**
  - [ ] `executeAggregateChain` tidak pernah memanggil `cursor.All` tanpa batas dan selalu menutup cursor server.
  - [ ] `.limit(N)` hanya menyetel `HasMore = true` jika benar-benar terdapat dokumen ke-`N+1`.
  - [ ] Pembatalan query aktif mengirim `killOp` untuk operasi yang ditandai token `comment` eksekusi tersebut.

---

### MG-15 — `sql_compat.go` diam-diam mengabaikan klausa SQL tak didukung (`JOIN`/`GROUP BY`) & `WHERE` rusak, serta fallback JSON mengacak urutan key `bson.D`
- **Kategori / Prio / Effort:** BUG / P1 / M
- **Lokasi:**
  - `internal/driver/mongodb/sql_compat.go:20-95` (`isSQLSelect`, `executeSQLSelect`, `parseSQLSelect`), `416-496` (`parseWhereClause`, `parseOrExpr`)
  - `internal/driver/mongodb/bson_codec.go:444-460` (`unmarshalExtJSONDoc`)
- **Masalah:**
  1. **Klausa SQL yang tidak didukung diabaikan tanpa error (hasil salah diam-diam):** `sql_compat.go:20` dirancang hanya sebagai lapisan kompatibilitas sederhana untuk `DataGrid`, namun pengguna di Query Console juga dapat mengetik query `SELECT ...`. `parseSQLSelect` tidak mengenali `JOIN`, `GROUP BY`, `HAVING`, maupun `DISTINCT`:
     - Jika pengguna menjalankan `SELECT status, COUNT(*) FROM orders GROUP BY status`, parser menelan `GROUP BY status` sebagai sisa klausa tabel/tidak memvalidasi sisa token dan mengembalikan dokumen mentah biasa dengan kolom kosong `COUNT(*)` = `nil`, bukan hasil agregasi maupun pesan error!
     - Jika pengguna salah mengetik operator di `WHERE` seperti `SELECT * FROM users WHERE age >>> 10` atau `WHERE a = 1 AND`, `parseWhereClause` (`baris 432`) mengabaikan token tak terpakai atau kegagalan parse dan mengembalikan sebagian kondisi atau `bson.M{}` (seluruh tabel)!
  2. **Fallback `json.Unmarshal` ke `map[string]any` di `unmarshalExtJSONDoc` mengacak urutan key BSON:** Di `bson_codec.go:450-459`:
     ```go
     var m map[string]any
     if jsonErr := json.Unmarshal([]byte(normalized), &m); jsonErr == nil {
         doc := bson.D{}
         for k, v := range m { // iterasi map Go bersifat ACAK!
             doc = append(doc, bson.E{Key: k, Value: v})
         }
         return doc, nil
     }
     ```
     Di MongoDB, **urutan key di dalam `bson.D` bersifat semantik dan sangat krusial**: `createIndex({ tenantId: 1, createdAt: -1 })` memiliki arti indeks yang sama sekali berbeda dari `{ createdAt: -1, tenantId: 1 }`; `.sort({ priority: -1, createdAt: 1 })` mengurutkan prioritas terlebih dahulu; dan `runCommand({ find: "users", filter: {} })` **wajib** menempatkan nama command (`find`) pada elemen pertama `bson.D` (`cmdDoc[0]`) — jika teracak menjadi `{ filter: {}, find: "users" }`, server MongoDB menolak command tersebut dengan `no such command: 'filter'`!
- **Dampak:** Query `SELECT` dengan `GROUP BY`/`JOIN` atau `WHERE` typo mengembalikan data yang salah tanpa peringatan, dan apabila `bson.UnmarshalExtJSON` gagal pada objek tertentu lalu jatuh ke fallback `map[string]any`, urutan compound index, multi-key sort, atau command `runCommand` teracak secara non-deterministik.
- **Cara reproduksi:**
  1. Jalankan `SELECT city, COUNT(*) FROM users GROUP BY city` di Query Console MongoDB → tidak muncul error bahwa `GROUP BY` tidak didukung; yang keluar justru baris-baris individual dengan kolom `COUNT(*)` kosong.
  2. Panggil `unmarshalExtJSONDoc` pada input yang memicu jalur fallback berkali-kali dengan 4 key → urutan `bson.D` berubah-ubah setiap eksekusi karena randomisasi iterasi `map` Go.
- **Langkah perbaikan:**
  1. Di `parseSQLSelect` (`sql_compat.go:100-230`), deteksi kata kunci SQL tingkat atas yang tidak didukung oleh `sql_compat.go` (`JOIN`, `INNER JOIN`, `LEFT JOIN`, `RIGHT JOIN`, `GROUP BY`, `HAVING`, `UNION`, `WINDOW`) di luar tanda kutip, lalu kembalikan error informatif: `"SQL clause '<CLAUSE>' is not supported in MongoDB SQL-compatibility mode; use db.<collection>.aggregate([...]) instead"`.
  2. Di `parseWhereClause` dan `parseOrExpr` (`sql_compat.go:416-496`), periksa bahwa **seluruh token** di `tokenStream` habis terpakai (`ts.pos == len(ts.tokens)`) dan kembalikan `error` apabila ada token yatim atau kegagalan ekspresi (terkait erat dengan MG-04 dan MG-18).
  3. Di `unmarshalExtJSONDoc` (`bson_codec.go:450-459`), **hapus iterasi `map[string]any`**. Jika diperlukan parser fallback, gunakan `json.NewDecoder` berbasis token (`dec.Token()` membaca `{`, lalu berulang membaca key string dan nilai secara berurutan ke `bson.D`) sehingga urutan field 100% deterministik sesuai teks sumber!
- **Test yang harus ditambah:**
  - `TestSQLCompat_RejectsUnsupportedClauses` (`GROUP BY`, `JOIN`, `HAVING`, trailing invalid `WHERE` tokens) dan `TestUnmarshalExtJSONDoc_PreservesKeyOrder` (100 iterasi untuk memastikan urutan 5 key compound index tidak pernah berubah) di `internal/driver/mongodb/mongodb_test.go`.
- **Kriteria selesai:**
  - [ ] Klausa `JOIN`, `GROUP BY`, `HAVING`, `UNION`, dan sintaks `WHERE` tidak valid selalu mengembalikan error yang jelas, tidak pernah hasil parsial/kosong diam-diam.
  - [ ] `unmarshalExtJSONDoc` mempertahankan urutan key 100% deterministik di semua jalur kode.

---

### MG-16 — `VectorSearchPanel` MongoDB tersembunyi akibat `supportsVectorSearch: false` dan input `PROJECT` di `MongoQueryBar` tidak terhubung
- **Kategori / Prio / Effort:** BUG / P1 / S
- **Lokasi:**
  - `frontend/src/utils/driverCapabilities.ts:226-256` (profil kapabilitas `mongodb`)
  - `frontend/src/components/views/VectorSearchPanel.tsx:52, 85-96, 179-215`
  - `frontend/src/components/views/MongoQueryBar.tsx:41, 61, 124-136`
  - `frontend/src/components/grid/DataGrid.tsx:2928-2945`
- **Masalah:**
  1. **`VectorSearchPanel` untuk MongoDB sudah dibangun tetapi mati di kapabilitas:** Di `VectorSearchPanel.tsx:85-96` dan `179-215`, sudah terdapat logika lengkap untuk mengambil daftar vector index via `aggregate([{ "$listSearchIndexes": {} }])` dan mengeksekusi pencarian kemiripan vektor via stage `$vectorSearch` (`index`, `path`, `queryVector`, `numCandidates`, `limit`, plus filter pra-pencarian). Namun di `driverCapabilities.ts:251`, entri `mongodb` menyetel `supportsVectorSearch: false`, sehingga tombol/tab Vector Search di sidebar tidak pernah dirender untuk koneksi MongoDB!
  2. **Kotak input `PROJECT` di `MongoQueryBar` adalah kontrol hantu (dead UI):** `MongoQueryBar.tsx:41, 124` merender input `PROJECT { field: 1, _id: 0 }` dan meneruskan nilainya melalui `onApplyFilter(trimmedFilter, trimmedProjection, limitVal)`. Akan tetapi pemanggilnya di `DataGrid.tsx:2932` mengabaikan argumen kedua (`projection`) sama sekali:
     ```tsx
     // frontend/src/components/grid/DataGrid.tsx:2932
     onApplyFilter={(filter, _projection, limit) => { // _projection dibuang!
     ```
     Pengguna mengetik `{ passwordHash: 0, email: 1 }` di kotak `PROJECT`, menekan **Find**, namun seluruh field dokumen (termasuk `passwordHash`) tetap diambil dan ditampilkan!
- **Dampak:** Fitur pencarian vektor MongoDB Atlas yang sudah ditulis tidak dapat diakses pengguna, sementara kotak `PROJECT` di `MongoQueryBar` menipu pengguna karena input yang diketik diabaikan 100%.
- **Cara reproduksi:**
  1. Buka koleksi MongoDB di `DataGrid`, isi `PROJECT` pada `MongoQueryBar` dengan `{ _id: 1 }` lalu tekan **Find** — semua kolom lain tetap muncul.
  2. Cari menu **Vector Search** pada koneksi MongoDB Atlas — menu disembunyikan karena `supportsVectorSearch: false`.
- **Langkah perbaikan:**
  1. Ubah `supportsVectorSearch: true` pada definisi kapabilitas `mongodb` di `frontend/src/utils/driverCapabilities.ts:251` dan pastikan `VectorSearchPanel.tsx` menangani error dengan ramah apabila terhubung ke `mongod` komunitas standalone (non-Atlas / tanpa `mongot`) dengan menampilkan pesan bahwa `$vectorSearch` memerlukan MongoDB Atlas atau Atlas CLI Local Deployment.
  2. Hubungkan parameter `projection` dari `MongoQueryBar` → `DataGrid` → state tab di `App.tsx`:
     - Simpan `mongoProjection?: string` pada state tab `table_data` (atau sertakan saat menyusun query koleksi MongoDB: `db.getCollection("<coll>").find(<filter>, <projection>).sort(<sort>).skip(<offset>).limit(<limit>)`).
     - Validasi bahwa `projection` adalah objek JSON/MQL valid (`{...}`) sebelum dikirim; bila kosong, gunakan `{}`.
- **Test yang harus ditambah:**
  - Unit test di `internal/driver/mongodb/mongodb_test.go` untuk eksekusi `db.getCollection("users").find({ active: true }, { email: 1, _id: 0 }).sort({ email: 1 }).skip(0).limit(50)` yang memastikan hanya kolom terproyeksi yang muncul di `QueryResult.Columns`.
- **Kriteria selesai:**
  - [ ] Input `PROJECT` di `MongoQueryBar` benar-benar membatasi field yang dikembalikan server MongoDB dan kolom yang dirender di `DataGrid`/`MongoDocumentListView`/`MongoTreeView`.
  - [ ] Panel **Vector Search** dapat dibuka pada koneksi MongoDB dan menampilkan panduan jelas bila server bukan Atlas/local Atlas deployment.

---

### MG-17 — Hapus fallback skrip shell palsu `DHUB_PORTABLE_BACKUP_TOOL_V1` untuk `mongodump` dan `mongorestore`
- **Kategori / Prio / Effort:** HAPUS / P1 / S
- **Lokasi:**
  - `internal/services/backup_tools.go:248-259, 316-349` (`DownloadBackupTool`, `writePortableToolExecutable`)
  - `internal/services/schema_backup_service.go:925-963, 1405-1431`
- **Masalah:** Ketika unduhan MongoDB Database Tools gagal atau binary hasil unduhan tidak kompatibel dengan libc/OpenSSL sistem operasi pengguna, `DownloadBackupTool` (`backup_tools.go:255`) membuat skrip shell palsu bertanda `# DHUB_PORTABLE_BACKUP_TOOL_V1` yang hanya mencetak teks ke stdout dan keluar dengan kode `0`:

  ```go
  // internal/services/backup_tools.go:254-258
  if err != nil {
      if pErr := writePortableToolExecutable(destPath, toolName); pErr == nil {
          return destPath, nil // mengklaim instalasi mongodump/mongorestore berhasil!
      }
  }
  ```

  Untuk format arsip biner `.archive` milik `mongodump`/`mongorestore`, tidak ada gunanya memasang binary palsu di disk: di UI Settings/Tools Manager, `mongodump` dan `mongorestore` tampil berstatus **"Installed"** padahal hanya skrip `echo`, dan saat dipanggil oleh `BackupDatabase`/`RestoreDatabaseWithOptions` menyebabkan sukses palsu tanpa data (MG-07). Mekanisme fallback ini berada di kode bersama `backup_tools.go` (lihat `plan_shared.md`).
- **Dampak:** Menyesatkan pengguna bahwa `mongodump`/`mongorestore` sudah terpasang dan siap dipakai untuk backup produksi, padahal eksekusinya tidak menghasilkan cadangan apa pun.
- **Cara reproduksi:**
  1. Jalankan klik **Download** untuk `mongodump` saat jaringan offline atau pada distro Linux non-Ubuntu yang tidak memiliki URL rilis cocok.
  2. Status tool berubah menjadi terinstal, dan isi file di direktori bin hanyalah skrip shell `echo "dhub portable tool: mongodump"`.
- **Langkah perbaikan:**
  1. Hapus pemanggilan `writePortableToolExecutable` untuk `"mongodump"` dan `"mongorestore"` di `backup_tools.go:255` (lihat `plan_shared.md`); jika unduhan atau verifikasi `--version` gagal, kembalikan error asli beserta tautan/instruksi instalasi paket `mongodb-database-tools` untuk OS terkait.
  2. Pada pemeriksaan status tool (`CheckBackupTools` di `backup_tools.go`), jika ditemukan file lama di disk pengguna yang mengandung marker `isDHubPortableTool` untuk `mongodump`/`mongorestore`, anggap sebagai **belum terinstal (`Installed: false`)** dan bersihkan file palsu tersebut.
- **Test yang harus ditambah:**
  - Unit test di `internal/services/mongo_services_test.go` yang memverifikasi bahwa file bermarker `DHUB_PORTABLE_BACKUP_TOOL_V1` untuk `mongodump`/`mongorestore` ditolak oleh pemeriksa ketersediaan tool dan tidak dilaporkan sebagai terinstal.
- **Kriteria selesai:**
  - [ ] Kegagalan unduhan `mongodump`/`mongorestore` mengembalikan error jujur dan tidak menulis skrip shell palsu ke disk.
  - [ ] File skrip palsu warisan (jika sudah telanjur ada di mesin pengguna) otomatis terdeteksi tidak valid dan tidak pernah dieksekusi.

---

### MG-18 — Hapus fallback senyap `return bson.M{}` di `parseWhereClause` dan komentar SQL `--` pada template konsol MongoDB
- **Kategori / Prio / Effort:** HAPUS / P1 / S
- **Lokasi:**
  - `internal/driver/mongodb/sql_compat.go:416-436` (`parseWhereClause`)
  - `frontend/src/components/layout/DatabaseExplorer.tsx:3083`
  - `frontend/src/components/layout/RightSidebar.tsx:100`
  - `frontend/src/components/sidebar/ConsoleList.tsx:282`
- **Masalah:** Dua artefak kompromi SQL membahayakan dan membingungkan pengguna MongoDB:
  1. Di `sql_compat.go:425` dan `433`, ketika `unmarshalExtJSONDoc(where)` gagal mem-parse JSON **atau** `parseOrExpr` menghasilkan `nil` pada klausa `WHERE` yang tidak kosong, fungsi memilih "gagal terbuka" (*fail-open*) dengan mengembalikan filter kosong `bson.M{}` alih-alih mengembalikan error! Dalam sistem database, *fail-open* pada klausa `WHERE` sangat berbahaya karena kebocoran data sensitif yang seharusnya disaring atau ekspor seluruh tabel terjadi tanpa disadari.
  2. Template konsol MongoDB menyalin gaya komentar SQL `--` (MG-09) yang bukan bagian dari sintaks JavaScript/`mongosh`.
- **Dampak:** Kesalahan ketik kecil pada filter (`{ status: "active"` kurang kurung kurawal penutup) membuat aplikasi menampilkan seluruh dokumen koleksi alih-alih menolak query.
- **Cara reproduksi:**
  1. Jalankan `SELECT * FROM users WHERE { "role": "admin"` (kurang `}`) → tidak ada error; seluruh user non-admin ikut dikembalikan!
- **Langkah perbaikan:**
  1. Hapus seluruh jalur `return bson.M{}` pada input `where != ""` di `parseWhereClause` (`sql_compat.go:421-435`): setiap kegagalan `unmarshalExtJSONDoc` maupun kegagalan `parseOrExpr` wajib mengembalikan `error` eksplisit.
  2. Hapus komentar `--` dari ketiga template konsol MongoDB di frontend dan gunakan komentar standar `mongosh` `//`.
- **Test yang harus ditambah:**
  - `TestParseWhereClause_NeverFailsOpen` di `internal/driver/mongodb/mongodb_test.go`: memastikan daftar 10 input `WHERE` rusak (`"{ bad"`, `"status ==="`, `"a = 1 OR"`, `"???"`, dll.) semuanya mengembalikan `err != nil`.
- **Kriteria selesai:**
  - [ ] Tidak ada satu pun jalur kode di `parseWhereClause` yang mengembalikan filter kosong `bson.M{}` / `bson.D{}` ketika string `WHERE` tidak kosong.
  - [ ] Seluruh template konsol MongoDB bebas dari komentar SQL `--`.

---

### MG-19 — `MongoChangeStreamModal`: kebocoran goroutine stream, serialisasi `fullDocument` sebagai `{Key, Value}`, dan polusi `query_history` saat polling
- **Kategori / Prio / Effort:** BUG / P2 / M
- **Lokasi:**
  - `internal/services/mongo_features_service.go:126-189` (`StartMongoChangeStream`, `StopMongoChangeStream`)
  - `frontend/src/components/modals/MongoChangeStreamModal.tsx:51-98`
  - `frontend/src/components/modals/MongoCollectionModal.tsx:92-93`, `MongoInfoModal.tsx:45-60`, `MongoGridFSModal.tsx:45-50`, `MongoUserManagerPanel.tsx:55-65`
- **Masalah:**
  1. **Kebocoran goroutine & koneksi Change Stream:** `StartMongoChangeStream` (`mongo_features_service.go:142`) membuat `streamCtx, cancel := context.WithCancel(context.Background())` (lepas dari lifecycle koneksi). Jika tab/koneksi MongoDB diputus (`DisconnectConnection`) atau aplikasi merestart sesi tanpa memanggil `StopMongoChangeStream`, goroutine `for stream.Next(streamCtx)` terus hidup tanpa batas waktu di `s.changeStreamCancels`. Selain itu, jika `streamID` yang sama dipanggil ulang sebelum dihentikan, cancel lama tertimpa di map tanpa dipanggil terlebih dahulu!
  2. **`fullDocument` dirender sebagai array `[{"Key":"...","Value":...}]`:** Di `mongo_features_service.go:154`, `var ev bson.M` dipakai untuk `stream.Decode(&ev)`. Di `go.mongodb.org/mongo-driver`, sub-dokumen di dalam `bson.M` (seperti `fullDocument`, `documentKey`, `updateDescription.updatedFields`, dan `ns`) secara default didekode sebagai `primitive.D` (slice `[]bson.E`), **bukan** `map[string]any`! Saat `json.Marshal(ev)` dipanggil di baris 168 tanpa melewati `bsonValueToCleanValue` atau `bson.MarshalExtJSON`, JSON yang tiba di `MongoChangeStreamModal` berubah menjadi `[{"Key":"_id","Value":"..."},{"Key":"name","Value":"Alice"}]`!
  3. **Mode polling fallback membanjiri tabel `query_history`:** Di `MongoChangeStreamModal.tsx:66-72` (serta panggilan metadata internal di `MongoCollectionModal`, `MongoInfoModal`, `MongoGridFSModal`, `MongoUserManagerPanel`), `ExecuteQuery` dipanggil setiap `2.5` detik tanpa opsi `{ skipHistory: true }`, sehingga ratusan query internal memenuhi panel Query History pengguna!

  ```go
  // internal/services/mongo_features_service.go:154-168
  var ev bson.M
  if decErr := stream.Decode(&ev); decErr != nil { continue }
  rawJSON, _ := json.Marshal(ev) // sub-dokumen primitive.D menjadi [{"Key":...,"Value":...}]!
  ```
- **Dampak:** Payload event di Change Stream sulit dibaca karena berubah menjadi array pasangan `{Key, Value}`, goroutine stream bocor saat disconnect, dan riwayat query pengguna dipenuhi noise internal setiap beberapa detik.
- **Cara reproduksi:**
  1. Buka **Watch Change Stream** pada koleksi di Replica Set MongoDB, lalu jalankan `db.users.insertOne({ name: "Budi", profile: { age: 30 } })`.
  2. Lihat panel event di `MongoChangeStreamModal`: `fullDocument` dan `ns` tampil sebagai `[{"Key": "name", "Value": "Budi"}, ...]`.
  3. Pada standalone `mongod` (fallback polling), biarkan modal terbuka 30 detik lalu buka **Query History** — terdapat belasan entri `find({}).sort({_id: -1}).limit(15)` otomatis.
- **Langkah perbaikan:**
  1. Di `StartMongoChangeStream` (`mongo_features_service.go:142-175`):
     - Sebelum mendaftarkan `streamID` baru di `s.changeStreamCancels`, jika sudah ada `oldCancel`, panggil `oldCancel()` terlebih dahulu. Simpan juga `connectionID` per stream agar saat koneksi diputus, semua stream milik koneksi tersebut otomatis dibatalkan.
     - Dekode event ke `bson.Raw` (`stream.Current`) lalu serialisasi dengan `bson.MarshalExtJSON(stream.Current, false, false)`! Hasilnya adalah JSON objek bersih (`{"operationType":"insert","fullDocument":{"_id":{"$oid":"..."},"name":"Budi"}}`) tanpa artefak `Key`/`Value`.
  2. Di `MongoChangeStreamModal.tsx:68`, `MongoCollectionModal.tsx`, `MongoInfoModal.tsx`, `MongoGridFSModal.tsx`, `MongoUserManagerPanel.tsx`, `MongoCloneCollectionModal.tsx`, dan `MongoFieldAggModal.tsx`, tambahkan argumen opsi `{ skipHistory: true, source: 'internal' }` pada semua pemanggilan `ExecuteQuery` pembacaan metadata/polling otomatis.
- **Test yang harus ditambah:**
  - Unit test serialisasi event Change Stream di `internal/services/mongo_services_test.go` (memastikan `bson.Raw` → `MarshalExtJSON` menghasilkan objek JSON rata tanpa `[{"Key":...}]` dan pendaftaran ulang `streamID` membatalkan context sebelumnya).
- **Kriteria selesai:**
  - [ ] Event Change Stream menampilkan `fullDocument`, `documentKey`, dan `updateDescription` sebagai objek JSON/EJSON bersih.
  - [ ] Mengulang stream atau memutus koneksi membatalkan goroutine dan menutup cursor Change Stream tanpa kebocoran.
  - [ ] Polling Change Stream dan pemuatan modal metadata tidak lagi tercatat di `query_history`.

---

### MG-20 — `MongoUserManagerPanel` memakai `window.prompt`, membatasi satu role saat create, dan belum mendukung edit role user
- **Kategori / Prio / Effort:** BUG / P2 / S
- **Lokasi:** `frontend/src/components/views/MongoUserManagerPanel.tsx:35-42, 95-155, 220-310`
- **Masalah:**
  1. **Reset password memakai `window.prompt` (`baris 138`):** Selain menampilkan password dalam teks telanjang (plaintext) di layar, `window.prompt()` diblokir atau mengembalikan `null` seketika pada sejumlah WebView Linux/macOS (Wails WebKitGTK/WKWebView), sehingga fitur **Change Password** tidak berfungsi sama sekali!
  2. **Hanya mendukung 1 role saat pembuatan user dan tidak bisa mengedit role user eksisting:** Form pembuatan user (`baris 95-120`) hanya menyediakan satu dropdown `role` dan satu database, padahal user MongoDB lazim memiliki beberapa role lintas database (mis. `[{ role: "readWrite", db: "app" }, { role: "read", db: "analytics" }]`). Setelah user dibuat, daftar user hanya memiliki aksi **Change Password** dan **Drop User** tanpa kemampuan menambah/mencabut role (`grantRolesToUser` / `revokeRolesFromUser` atau `updateUser`).
  3. Interpolasi password ke string perintah `db.changeUserPassword(...)` / `db.createUser(...)` perlu selalu melalui `JSON.stringify` di semua jalur dan dieksekusi dengan `{ skipHistory: true }` agar password baru **tidak pernah tertulis ke tabel `query_history` lokal**!
- **Dampak:** Fitur ganti password gagal pada WebView desktop, admin tidak bisa mengelola multi-role user tanpa mengetik `runCommand` manual, dan perintah pembuatan user/ganti password berisiko terekam di riwayat query.
- **Cara reproduksi:**
  1. Buka **User Manager** pada koneksi MongoDB, buat user baru, lalu klik **Change Password** (gagal muncul dialog di WebKitGTK atau password terlihat jelas tanpa masking `type="password"`), kemudian cek **Query History** — perintah `createUser` beserta password terekam jika `skipHistory` tidak disetel!
- **Langkah perbaikan:**
  1. Ganti `window.prompt` di `MongoUserManagerPanel.tsx:138` dengan modal inline kecil bertipe `<input type="password">` lengkap dengan konfirmasi password dan tombol show/hide.
  2. Ubah pemilih role pada form Create User menjadi daftar dinamis multi-role (`Array<{ role: string; db: string }>`), dan tambahkan tombol **Edit Roles** pada setiap baris user yang memanggil `db.runCommand({ updateUser: username, roles: [...] })` (atau `grantRolesToUser` / `revokeRolesFromUser`).
  3. Wajibkan `{ skipHistory: true, source: 'security' }` pada seluruh eksekusi `createUser`, `updateUser`, `changeUserPassword`, dan `dropUser` agar kredensial tidak pernah tersimpan di `query_history`.
- **Test yang harus ditambah:**
  - Unit test di `internal/driver/mongodb/mongodb_test.go` untuk `db.grantRolesToUser`, `db.revokeRolesFromUser`, dan `db.updateUser` di `executeDBMethod` (`shell_exec.go`).
- **Kriteria selesai:**
  - [ ] Perubahan password menggunakan dialog bertipe `password` (tanpa `window.prompt`).
  - [ ] Pembuatan dan pengeditan user mendukung multi-role lintas database.
  - [ ] Tidak ada satu pun perintah manajemen user/password yang tercatat ke `query_history`.

---

### MG-21 — `ActivityMonitor` dan `db.killOp` gagal menghentikan operasi dengan `opid` bertipe string pada cluster sharded (`mongos`)
- **Kategori / Prio / Effort:** BUG / P2 / S
- **Lokasi:**
  - `internal/driver/mongodb/shell_exec.go:296-318` (`executeDBMethod` cabang `"killOp"`)
  - `frontend/src/components/views/ActivityMonitor.tsx:298-312`
- **Masalah:** Pada node `mongod` tunggal/Replica Set, field `opid` dari `currentOp` memang berupa bilangan bulat (`12345`). Namun ketika terhubung ke router cluster sharded **`mongos`**, MongoDB mengembalikan `opid` berformat **string gabungan `"<shardName>:<opId>"`** (contoh: `"shard01:98412"`).
  1. Di `ActivityMonitor.tsx:303`, kode memeriksa `/^\d+$/.test(pidStr)` atau menginterpolasi tanpa kutip bila angka, dan menolak/salah memformat `opid` ber-titik-dua.
  2. Di `shell_exec.go:303`, cabang `killOp` mencoba mengonversi argumen ke `int64` (`strconv.ParseInt`); ketika diberi `"shard01:98412"`, parsing angka gagal sehingga operasi pada cluster sharded tidak dapat dihentikan!

  ```go
  // internal/driver/mongodb/shell_exec.go:303-307 — gagal untuk opid mongos "shard01:98412"!
  opID, err := strconv.ParseInt(arg, 10, 64)
  ```
- **Dampak:** Tombol **Kill Query / Kill Session** di `ActivityMonitor` dan `db.killOp("shard01:98412")` di Query Console tidak dapat menghentikan query macet pada semua deployment MongoDB Sharded Cluster (termasuk MongoDB Atlas Sharded Cluster).
- **Cara reproduksi:**
  1. Hubungkan ke `mongos` (sharded cluster), buka **Activity Monitor**, lalu klik **Kill** pada operasi aktif ber-ID `"shard01:98412"` — muncul error parsing `opid`.
- **Langkah perbaikan:**
  1. Di `shell_exec.go:300-318` (`killOp`), terima baik argumen bilangan bulat (`int64`) maupun argumen string berformat `"<shard>:<digits>"` (`bson.D{{Key: "killOp", Value: 1}, {Key: "op", Value: opVal}}` di mana `opVal` bertipe `int64` jika murni digit, atau `string` jika mengandung `:`).
  2. Di `ActivityMonitor.tsx:300-310`, izinkan pola `/^(?:[A-Za-z0-9_.-]+:)?\d+$/` untuk MongoDB: kirim `db.killOp(${pidStr})` bila murni angka, atau `db.killOp(${JSON.stringify(pidStr)})` bila mengandung nama shard, dengan `{ skipHistory: true }`.
- **Test yang harus ditambah:**
  - `TestKillOp_NumericAndShardedStringOpID` di `internal/driver/mongodb/mongodb_test.go`: menguji parsing argumen `db.killOp(12345)` (`int64`) dan `db.killOp("shard01:98412")` (`string`).
- **Kriteria selesai:**
  - [ ] `db.killOp(12345)` dan `db.killOp("shard01:98412")` sama-sama diterima dan diteruskan ke `admin.RunCommand` dengan tipe `op` yang sesuai.
  - [ ] Tombol Kill di `ActivityMonitor` berfungsi baik pada standalone/Replica Set maupun `mongos`.

---

### MG-22 — Inferensi skema hanya menyampel 50 dokumen tertua tanpa persentase tipe, serta `createIndex` & `SchemaDiff` kehilangan opsi index dan View
- **Kategori / Prio / Effort:** BUG / P2 / M
- **Lokasi:**
  - `internal/driver/mongodb/mongodb.go:196-228` (`GetTables`), `230-429` (`GetTableStructure`)
  - `internal/driver/mongodb/shell_exec.go:1145-1205` (`createIndex` options)
  - `internal/services/schema_diff_service.go:470-495, 725-765`
- **Masalah:**
  1. **Sampling 50 dokumen paling tua menyesatkan skema modern:** `GetTableStructure` (`mongodb.go:246`) menjalankan `coll.Find(ctx, bson.D{}, options.Find().SetLimit(50))` (urutan natural/dokumen paling awal saat koleksi pertama kali dibuat bertahun-tahun lalu!). Jika aplikasi telah menambah field baru dalam 6 bulan terakhir atau mengubah tipe field (polimorfik: `int32` + `string` + `null`), field baru sama sekali tidak muncul di sidebar/autocomplete/Schema Diff, dan polimorfisme tipe tidak terlaporkan persentasenya.
  2. **Opsi index hilang di `GetTableStructure`, `createIndex`, dan `SchemaDiffService`:**
     - `createIndex` di `shell_exec.go:1154-1195` baru memetakan `name`, `unique`, `sparse`, `expireAfterSeconds`, `partialFilterExpression`, dan `hidden`, tetapi **mengabaikan** `collation`, `weights`, `default_language`, `language_override`, `wildcardProjection`, `2dsphereIndexVersion`, dan `storageEngine`.
     - `SchemaDiffService` (`schema_diff_service.go:474, 729`) saat menghasilkan skrip migrasi index MongoDB hanya menulis `createIndex({ ... }, { unique: true })` tanpa menyertakan `expireAfterSeconds` (TTL), `sparse`, `partialFilterExpression`, maupun `collation`, dan belum membandingkan objek MongoDB **View** (`viewOn` + `pipeline`) yang dikembalikan `ListCollectionSpecifications`!
- **Dampak:** Field baru pada koleksi berumur panjang hilang dari tampilan struktur koleksi dan autocomplete; migrasi hasil Schema Diff menghasilkan index yang kehilangan TTL atau Partial Filter. Logika pembanding umum berada di `schema_diff_service.go` (lihat `plan_shared.md`), sedangkan pengambilan metadata berada di `mongodb.go` & `shell_exec.go`.
- **Cara reproduksi:**
  1. Masukkan 100 dokumen lama `{ a: 1 }` diikuti 10 dokumen baru `{ a: 1, b: "baru" }` ke sebuah koleksi. Buka struktur koleksi di sidebar — field `b` tidak pernah terdeteksi!
  2. Buat TTL index `db.sessions.createIndex({ createdAt: 1 }, { expireAfterSeconds: 3600 })`, lalu jalankan **Schema Diff** terhadap database kosong — skrip sinkronisasi tidak menyertakan `expireAfterSeconds: 3600`!
- **Langkah perbaikan:**
  1. Di `GetTableStructure` (`mongodb.go:245`), ubah strategi sampling menjadi gabungan **50 dokumen terbaru** (`sort: bson.D{{Key: "_id", Value: -1}}, limit: 50`) ditambah **50 dokumen acak** via `$sample: { size: 50 }` (fallback ke `find().limit(100)` bila koleksi berupa View tertentu atau server membatasi `$sample`), serta hitung frekuensi kemunculan dan distribusi tipe per field (mis. `DataType: "string (85%) | null (15%)"` pada kolom komentar/detail tipe agar berfungsi sebagai Schema Analyzer ringkas).
  2. Lengkapi pemetaan `options.Index()` di `shell_exec.go:1154` untuk `collation`, `weights`, `default_language`, `language_override`, dan `wildcardProjection`, serta sertakan seluruh opsi tersebut pada string `IndexDef` di `GetTableStructure` (`mongodb.go:380-420`).
  3. Di `GetTables` (`mongodb.go:196`) dan `schema_diff_service.go` (lihat `plan_shared.md`), tandai koleksi dengan `spec.Type == "view"` sebagai `Type: "VIEW"` (beserta definisi `db.createView(name, viewOn, pipeline)` di `GetDDL`) dan gunakan definisi lengkap index saat menyusun migrasi Schema Diff.
- **Test yang harus ditambah:**
  - Unit test di `internal/driver/mongodb/mongodb_test.go` untuk parsing opsi `createIndex` lengkap (`collation`, `weights`, `wildcardProjection`, `expireAfterSeconds`, `partialFilterExpression`) dan format DDL View/Index.
- **Kriteria selesai:**
  - [ ] `GetTableStructure` menyampel dokumen terbaru + sampel acak serta merangkum persentase distribusi tipe polimorfik.
  - [ ] `createIndex` mendukung `collation`, `weights`, `default_language`, dan `wildcardProjection`.
  - [ ] MongoDB View (`Type == "VIEW"`) dan seluruh opsi TTL/partial/sparse/collation index tercakup akurat dalam `GetDDL` dan Schema Diff.

---

### MG-23 — `BackupDatabase` menambahkan akhiran `.sql` pada file `.archive` MongoDB dan tidak mengirim event error progress
- **Kategori / Prio / Effort:** BUG / P2 / S
- **Lokasi:** `internal/services/schema_backup_service.go:500-512, 925-963, 1405-1431`
- **Masalah:**
  1. Di bagian awal `BackupDatabase` (`schema_backup_service.go:505`), penormalan ekstensi file memaksa penambahan `.sql` jika path keluaran belum berakhiran `.sql` atau `.dump` (tidak mengenali `.archive` atau `.gz` milik MongoDB!):
     - Ketika dialog frontend meminta penyimpanan ke `/backups/mydb_2026.archive`, file yang ditulis di disk bisa berubah menjadi `/backups/mydb_2026.archive.sql`, membingungkan pengguna saat memilih file di dialog Restore yang memfilter ekstensi `.archive`/`.gz`!
  2. Di baris `957-962` (`BackupDatabase` cabang `mongodb`) dan `1425-1430` (`RestoreDatabaseWithOptions` cabang `mongodb`), ketika `cmd.CombinedOutput()` gagal (`err != nil`), fungsi langsung mengembalikan `fmt.Errorf(...)` **tanpa memanggil `emitErr(...)`** terlebih dahulu (berbeda dengan cabang PostgreSQL/MySQL), sehingga progress bar di UI tertahan menggantung pada status *"Running mongodump..."* alih-alih berubah ke status gagal.
- **Dampak:** Nama file arsip biner MongoDB diberi ekstensi `.sql` yang menyesatkan dan progress UI membeku saat `mongodump`/`mongorestore` mengembalikan kode error. Logika penamaan file berada di `schema_backup_service.go` (lihat `plan_shared.md`).
- **Cara reproduksi:**
  1. Jalankan Backup pada database MongoDB dengan nama file `app_backup.archive` — periksa ekstensi file keluaran.
  2. Picu kegagalan `mongodump` (mis. user tidak punya hak baca koleksi `system`) — indikator progress event tidak menerima sinyal error akhir.
- **Langkah perbaikan:**
  1. Di `schema_backup_service.go:503-512` (lihat `plan_shared.md`), sesuaikan ekstensi default berdasarkan `conn.Driver`: untuk `"mongodb"`, terima `.archive`, `.archive.gz`, `.gz`, `.bson`, `.ejson`, dan gunakan default `.archive.gz` (jika kompresi aktif) atau `.archive` — **jangan pernah** menambahkan `.sql`.
  2. Tambahkan pemanggilan `emitErr(fmt.Sprintf("mongodump failed: %v", err))` dan `emitErr(fmt.Sprintf("mongorestore failed: %v", err))` sebelum `return` error di baris `960` dan `1428`.
- **Test yang harus ditambah:**
  - Unit test resolusi nama file output backup per engine di `internal/services/mongo_services_test.go` (`mongodb` mempertahankan `.archive` / `.archive.gz` tanpa `.sql`).
- **Kriteria selesai:**
  - [ ] File hasil backup MongoDB berakhiran `.archive` atau `.archive.gz` (tidak pernah `.sql`).
  - [ ] Kegagalan `mongodump` maupun `mongorestore` selalu memancarkan event progress berstatus error ke UI.

---

### MG-24 — Manajemen penuh Atlas Search & Vector Search Index (`createSearchIndex`, `updateSearchIndex`, `dropSearchIndex`) di UI koleksi
- **Kategori / Prio / Effort:** FITUR / P2 / M
- **Lokasi:**
  - `internal/driver/mongodb/shell_exec.go:492-545` (`executeCollMethod`)
  - `frontend/src/components/modals/MongoCollectionModal.tsx` (tab baru **Search Indexes**)
  - `frontend/src/components/views/VectorSearchPanel.tsx`
- **Masalah:** Pada beban kerja AI dan pencarian modern di MongoDB 7.0+ / Atlas, pengelolaan Search Index (`type: "search"`) dan Vector Search Index (`type: "vectorSearch"` dengan `fields: [{ type: "vector", path: "embedding", numDimensions: 1536, similarity: "cosine" }]`) terpisah dari B-tree index biasa (`createIndex`). Saat ini `executeCollMethod` belum mendukung method standar `mongosh`: `getSearchIndexes()`, `createSearchIndex(...)`, `createSearchIndexes(...)`, `updateSearchIndex(name, definition)`, dan `dropSearchIndex(name)`, serta `MongoCollectionModal` hanya menampilkan B-tree indexes.
- **Dampak:** Pengguna yang memakai MongoDB Atlas atau Atlas Local untuk RAG/AI dapat menjalankan query `$vectorSearch` (setelah MG-16 diperbaiki), tetapi tidak dapat melihat status (`READY`/`BUILDING`), membuat, mengubah dimensi/similarity, maupun menghapus Search/Vector Index dari dalam DHub.
- **Cara reproduksi:**
  1. Jalankan `db.docs.getSearchIndexes()` atau `db.docs.createSearchIndex("vec_idx", "vectorSearch", { fields: [...] })` di Query Console → ditolak dengan `unsupported collection method: getSearchIndexes`.
- **Langkah perbaikan:**
  1. Di `shell_exec.go` (`executeCollMethod`), tambahkan dukungan method `getSearchIndexes`, `createSearchIndex`, `createSearchIndexes`, `updateSearchIndex`, dan `dropSearchIndex` menggunakan API resmi `coll.SearchIndexes()` yang sudah tersedia langsung di `go.mongodb.org/mongo-driver v1.17.10` (`coll.SearchIndexes().List`, `CreateOne` dengan `options.SearchIndexes().SetName(...).SetType(...)`, `UpdateOne`, `DropOne`)! Pastikan kelima method mutasi ditolak bila `d.readOnly == true`.
  2. Tambahkan tab **Search & Vector Indexes** pada `MongoCollectionModal.tsx` yang menampilkan daftar search index beserta badge status (`BUILDING`, `READY`, `FAILED`), template siap pakai untuk **Vector Search Index** (input `path`, `numDimensions`, `similarity: cosine | euclidean | dotProduct`, dan filter fields) maupun **Atlas Full-Text Search** (`mappings.dynamic`), serta aksi Update dan Drop.
- **Test yang harus ditambah:**
  - Unit test parsing `createSearchIndex` (format 1 argumen objek maupun 3 argumen `(name, type, definition)`), `updateSearchIndex`, `dropSearchIndex`, dan `getSearchIndexes` di `internal/driver/mongodb/mongodb_test.go`.
- **Kriteria selesai:**
  - [ ] `getSearchIndexes`, `createSearchIndex`, `createSearchIndexes`, `updateSearchIndex`, dan `dropSearchIndex` berfungsi di Query Console melalui `coll.SearchIndexes()`.
  - [ ] Pengguna dapat membuat, memantau status, memperbarui, dan menghapus Atlas Search & Vector Search Index langsung dari `MongoCollectionModal`.

---

### MG-25 — Opsi index lanjutan di `MongoCollectionModal`: Partial, Wildcard, Text, `2dsphere`, Hashed, Collation, dan Hidden Index
- **Kategori / Prio / Effort:** FITUR / P2 / M
- **Lokasi:**
  - `frontend/src/components/modals/MongoCollectionModal.tsx:52-62, 135-175, 310-445`
  - `internal/driver/mongodb/shell_exec.go:1145-1220` (`createIndex`, `hideIndex`, `unhideIndex`)
- **Masalah:** Form pembuatan index di `MongoCollectionModal.tsx:52-62` saat ini hanya mengizinkan arah `1` (Ascending) atau `-1` (Descending) dengan tiga checkbox (`unique`, `sparse`, `ttlSeconds`). Fitur index penting yang setiap hari dipakai DBA dan developer MongoDB belum tersedia di UI maupun helper shell:
  - Tipe key index non-numerik: `"text"`, `"2dsphere"`, `"2d"`, `"hashed"`, dan Wildcard Index (`"$**"` beserta `wildcardProjection`).
  - **Partial Index** (`partialFilterExpression`, mis. `{ status: "active" }` — pengganti modern `sparse`).
  - **Collation** (`locale`, `strength: 1|2|3` untuk pencarian *case-insensitive* efisien).
  - **Hidden Index** (`hidden: true`, serta aksi klik tunggal **Hide / Unhide Index** via `db.coll.hideIndex("idx_name")` / `unhideIndex("idx_name")` untuk menguji dampak penghapusan index di produksi secara aman tanpa mendrop index!).
- **Dampak:** Pengguna terpaksa merakit `runCommand({ createIndexes: ... })` atau `collMod` manual untuk membuat text/geospatial/hashed/wildcard/partial/case-insensitive index atau menyembunyikan index sementara.
- **Cara reproduksi:**
  1. Buka **Manage Collection** → tab **Indexes** → coba buat index bertipe `"2dsphere"` atau `"hashed"`, atau jalankan `db.orders.hideIndex("status_1")` di Query Console → tidak tersedia di dropdown UI dan `hideIndex` ditolak parser.
- **Langkah perbaikan:**
  1. Di `shell_exec.go`, tambahkan method koleksi `hideIndex(nameOrKey)` dan `unhideIndex(nameOrKey)` (diterjemahkan menjadi `db.RunCommand({ collMod: collName, index: { name: ..., hidden: true/false } })`), serta pastikan key index bernilai string (`"text"`, `"2dsphere"`, `"2d"`, `"hashed"`) diterima utuh saat membangun `mongo.IndexModel`.
  2. Di `MongoCollectionModal.tsx`:
     - Perluas selector tipe per field index dari `1 | -1` menjadi `1 (Asc) | -1 (Desc) | "hashed" | "2dsphere" | "text"`.
     - Tambahkan bagian **Advanced Options** yang dapat dilipat (*collapsible*): JSON input `partialFilterExpression`, `wildcardProjection`, selector `Collation` (`locale` + `strength`), dan checkbox `Hidden`.
     - Tambahkan tombol toggle **Hide / Unhide** pada setiap baris index non-`_id_` di tabel daftar index (menampilkan badge `HIDDEN` bila `idx.hidden === true`).
- **Test yang harus ditambah:**
  - Unit test di `internal/driver/mongodb/mongodb_test.go` untuk `db.places.createIndex({ loc: "2dsphere" })`, `db.articles.createIndex({ "$**": 1 }, { wildcardProjection: { secret: 0 } })`, `db.users.hideIndex("email_1")`, dan `db.users.unhideIndex("email_1")`.
- **Kriteria selesai:**
  - [ ] UI pembuatan index mendukung tipe `1`, `-1`, `"hashed"`, `"2dsphere"`, `"text"`, Wildcard `$**`, Partial Filter, Collation, dan Hidden.
  - [ ] Pengguna dapat melakukan Hide/Unhide index dengan satu klik di `MongoCollectionModal` maupun lewat `hideIndex()`/`unhideIndex()` di konsol.

---

### MG-26 — Inspeksi dan modifikasi (`collMod`) penuh untuk koleksi Time-Series dan Clustered Collection
- **Kategori / Prio / Effort:** FITUR / P2 / M
- **Lokasi:**
  - `frontend/src/components/modals/MongoCreateCollectionModal.tsx:40-120`
  - `frontend/src/components/modals/MongoCollectionModal.tsx`
  - `internal/driver/mongodb/mongodb.go:196-228` (`GetTables`)
- **Masalah:** `MongoCreateCollectionModal.tsx` sudah memiliki opsi dasar pembuatan koleksi **Time-Series** (`timeField`, `metaField`, `granularity`) dan **Capped**, tetapi belum mendukung:
  1. Pembuatan **Clustered Collection** (fitur MongoDB 5.3+: `clusteredIndex: { key: { _id: 1 }, unique: true, name: "..." }` plus `expireAfterSeconds`), serta parameter Time-Series kustom MongoDB 6.3+ (`bucketMaxSpanSeconds` dan `bucketRoundingSeconds`).
  2. Begitu koleksi Time-Series atau Clustered selesai dibuat, `DatabaseExplorer` dan `MongoCollectionModal` tidak menampilkan penanda/detail konfigurasi koleksi tersebut (`timeField`, `metaField`, `granularity`, `expireAfterSeconds`, ukuran capped `maxSize`/`max`), dan pengguna tidak dapat mengubah TTL (`expireAfterSeconds`) atau granularity Time-Series melalui `collMod` di `MongoCollectionModal`!
- **Dampak:** Koleksi Time-Series, Clustered, dan Capped tampak identik dengan koleksi biasa setelah dibuat, dan perubahan retensi data (`expireAfterSeconds`) tidak dapat dilakukan lewat UI.
- **Cara reproduksi:**
  1. Buat koleksi Time-Series melalui `MongoCreateCollectionModal`, lalu klik kanan koleksi tersebut → **Manage Collection**. Tidak ada informasi `timeField`/`metaField`/`granularity` maupun pengaturan `expireAfterSeconds`.
- **Langkah perbaikan:**
  1. Di `MongoCreateCollectionModal.tsx`, tambahkan opsi **Clustered Collection** (`clusteredIndex: { key: { _id: 1 }, unique: true }` + opsional `expireAfterSeconds`) dan input opsional `expireAfterSeconds` / `bucketMaxSpanSeconds` / `bucketRoundingSeconds` pada mode Time-Series.
  2. Di `GetTables` (`mongodb.go:196`), sertakan metadata subtipe koleksi pada `TableInfo` (mis. `Comment` atau atribut tipe untuk `timeseries`, `capped`, `clustered`, `view`) sehingga `DatabaseExplorer` dapat menampilkan badge ringkas (`TS`, `CAPPED`, `VIEW`).
  3. Di `MongoCollectionModal.tsx` (tab **Overview / Properties**), baca hasil `db.getCollectionInfos({ name: collection })` (dari perbaikan MG-08) untuk menampilkan properti Time-Series / Clustered / Capped, dan sediakan kontrol perubahan `expireAfterSeconds` (TTL koleksi) serta `timeseries.granularity` melalui `db.runCommand({ collMod: collection, expireAfterSeconds: ... })`.
- **Test yang harus ditambah:**
  - Unit test di `internal/driver/mongodb/mongodb_test.go` untuk parsing `db.createCollection("metrics", { timeseries: { timeField: "ts", bucketMaxSpanSeconds: 3600, bucketRoundingSeconds: 3600 }, expireAfterSeconds: 86400 })` dan `db.createCollection("events", { clusteredIndex: { key: { _id: 1 }, unique: true } })`.
- **Kriteria selesai:**
  - [ ] Pengguna dapat membuat Clustered Collection serta Time-Series dengan `expireAfterSeconds` dan custom bucketing di `MongoCreateCollectionModal`.
  - [ ] `MongoCollectionModal` menampilkan parameter aktual Time-Series/Clustered/Capped dan mengizinkan pengubahan `expireAfterSeconds` / `granularity` via `collMod`.

---

### MG-27 — Implementasi `driver.RowStreamer` dan mode Canonical vs Relaxed Extended JSON v2 untuk Export, Import, dan Data Diff
- **Kategori / Prio / Effort:** FITUR / P2 / L
- **Lokasi:**
  - `internal/driver/mongodb/mongodb.go` (implementasi `driver.RowStreamer` & cursor EJSON)
  - `internal/services/export_service.go:525-545, 785-810`
  - `internal/services/data_diff_service.go:110-220`
  - `frontend/src/components/modals/ExportModal.tsx`
- **Masalah:**
  1. `MongoDBDriver` saat ini **belum mengimplementasikan interface `driver.RowStreamer` (`StreamQuery`)** (`internal/driver/driver.go`). Akibatnya, saat `ExportQueryToFile` atau `DataDiffService` dieksekusi pada koleksi besar, sistem memanggil `Execute(ctx, query)` yang terkena batas pemotongan baris memori (`1000` baris pada `find` atau OOM pada `aggregate` — lihat MG-14), sehingga mengekspor koleksi berisi 250.000 dokumen hanya menghasilkan 1.000 dokumen pertama atau gagal kehabisan memori!
  2. Pada `ExportModal.tsx`, saat mengekspor format Extended JSON (`ejson`), pengguna belum dapat memilih antara **Relaxed Extended JSON v2** (mudah dibaca manusia, angka/tanggal modern dalam ISO-8601) dan **Canonical Extended JSON v2** (100% lossless bit-for-bit untuk migrasi antar-cluster: `$numberInt`, `$numberLong`, `$numberDouble`, `$date: {"$numberLong": ...}`).
- **Dampak:** Ekspor koleksi besar terpotong diam-diam pada batas memori halaman atau membebani RAM aplikasi, dan migrasi data presisi tinggi antar-koleksi kehilangan pembedaan `Int32` vs `Int64` vs `Double`. Integrasi `ExportModal` dan `export_service.go` beririsan dengan kode bersama (lihat `plan_shared.md`).
- **Cara reproduksi:**
  1. Masukkan 5.000 dokumen ke sebuah koleksi, lalu jalankan **Export Table** ke CSV/JSON/EJSON tanpa limit eksplisit — cek jumlah baris yang terekspor dan puncak pemakaian memori.
- **Langkah perbaikan:**
  1. Implementasikan `StreamQuery(ctx context.Context, query string, emit func(columns []driver.ColumnMeta, row []any) error) error` pada `MongoDBDriver` (`internal/driver/mongodb/mongodb.go`) yang membaca `mongo.Cursor` secara bertahap (`batchSize = 1000`) tanpa menumpuk seluruh slice dokumen di RAM.
  2. Tambahkan juga interface/method streaming dokumen mentah `StreamExtJSON(ctx context.Context, query string, canonical bool, emit func(rawExtJSON []byte) error) error` pada `MongoDBDriver` yang dipakai khusus oleh `export_service.go` ketika format keluaran adalah `ejson` atau `ejson_canonical` (menyelesaikan akar masalah MG-12 untuk skala jutaan dokumen).
  3. Di `ExportModal.tsx`, tampilkan pilihan mode **Relaxed EJSON v2 (Readable)** vs **Canonical EJSON v2 (Lossless Types)** ketika koneksi adalah `mongodb` dan format EJSON dipilih.
- **Test yang harus ditambah:**
  - Test streaming di `internal/driver/mongodb/mongodb_test.go` & `internal/services/mongo_services_test.go`: verifikasi `StreamQuery` dan `StreamExtJSON` dengan >2.500 dokumen tiruan/nyata mengekspor tepat seluruh dokumen dengan alokasi memori konstan `O(batchSize)` serta membedakan output Canonical (`"$numberInt"`) vs Relaxed.
- **Kriteria selesai:**
  - [ ] `MongoDBDriver` mengimplementasikan `driver.RowStreamer` sehingga Export dan Data Diff memproses koleksi besar tanpa batas 1.000 baris dan tanpa OOM.
  - [ ] Export EJSON mendukung mode Relaxed maupun Canonical Extended JSON v2 secara streaming langsung dari `bson.Raw`.

---

### MG-28 — Visualisasi pohon rencana eksekusi Explain (`COLLSCAN` vs `IXSCAN`) dan kartu topologi Replica Set / Sharding di `MongoInfoModal`
- **Kategori / Prio / Effort:** FITUR / P2 / M
- **Lokasi:**
  - `internal/driver/mongodb/explain.go:15-84` (`ExplainQuery`)
  - `frontend/src/components/views/ExplainPlanPanel.tsx`
  - `frontend/src/components/modals/MongoInfoModal.tsx:245-280`
- **Masalah:**
  1. **Explain Plan hanya menampilkan dump JSON mentah tanpa sorotan bottleneck:** `ExplainQuery` (`explain.go:15`) sudah menjalankan `explain` dengan `verbosity: "executionStats"` (untuk `find`, `count`, dan `aggregate`), tetapi hasilnya hanya dikembalikan sebagai satu blok teks JSON ribuan baris. Pengguna harus mencari secara manual di tengah JSON apakah terjadi **`COLLSCAN`** berbahaya, berapa rasio `totalDocsExamined` vs `nReturned` (selektivitas index), apakah ada in-memory **`SORT`** (`hasSortStage: true` / `usedDisk`), dan berapa `executionTimeMillis` per stage di `winningPlan` / `executionStages`.
  2. **Tab Replica Set & Sharding di `MongoInfoModal` hanya merender `<pre>{JSON.stringify(...)}</pre>`:** Sementara tab Overview di `MongoInfoModal.tsx` sudah memiliki kartu metrik rapi (versi, uptime, koneksi, opcounters), tab **Replica Set** (`baris 254`) dan **Sharding** (`baris 265`) hanya membuang objek mentah `replSetGetStatus` dan `listShards` sebagai teks JSON mentah tanpa menghitung **Replication Lag** (selisih `optimeDate` tiap `SECONDARY` terhadap `PRIMARY`), status kesehatan node (`PRIMARY`, `SECONDARY`, `ARBITER`, `RECOVERING`, `DOWN`), maupun status balancer shard!
- **Dampak:** Tuning performa query dan pemantauan kesehatan cluster Replica Set / Sharded jauh kurang informatif dibanding MongoDB Compass atau Studio 3T.
- **Cara reproduksi:**
  1. Klik **Explain** pada query `db.orders.find({ total: { $gt: 100 } }).sort({ createdAt: -1 })` — pengguna hanya disuguhi ribuan baris JSON mentah tanpa kartu ringkasan `COLLSCAN` atau rasio dokumen yang dipindai.
  2. Buka **Server Info (`MongoInfoModal`)** → tab **Replica Set** — hanya muncul blok teks JSON `replSetGetStatus`.
- **Langkah perbaikan:**
  1. Di `ExplainPlanPanel.tsx` (atau sub-komponen `MongoExplainVisualizer.tsx`), ketika driver adalah `mongodb` dan output JSON memiliki `queryPlanner` / `executionStats` / `stages`:
     - Tampilkan bar metrik utama di bagian atas: **Execution Time (`ms`)**, **Docs Returned (`nReturned`)**, **Docs Examined (`totalDocsExamined`)**, **Keys Examined (`totalKeysExamined`)**, dan rasio efisiensi beserta peringatan merah apabila ditemukan stage `COLLSCAN` atau in-memory `SORT` tanpa index.
     - Render pohon rekursif `executionStages` (`inputStage` / `inputStages` / `$cursor` stages untuk `aggregate`) sebagai kartu bertingkat lengkap dengan nama index (`indexName`), `direction`, dan waktu/jumlah dokumen tiap tahap, berdampingan dengan tab **Raw JSON**.
  2. Di `MongoInfoModal.tsx:245-280`, ganti dump `<pre>` pada tab **Replica Set** dengan tabel/kartu anggota (`name`, badge `stateStr` berwarna, `health`, `uptime`, `pingMs`, `syncSourceHost`, dan kalkulasi **Replication Lag dalam detik** terhadap `optimeDate` milik `PRIMARY`), serta pada tab **Sharding** tampilkan tabel daftar shard (`_id`, `host`, `state`, `draining`) + status `balancerStatus` (tetap sediakan tombol **View Raw JSON**).
- **Test yang harus ditambah:**
  - Unit test ekstraksi ringkasan `ExplainQuery` (kasus `find` klasik dengan `executionStats.executionStages`, kasus `aggregate` dengan `stages[].$cursor`, dan kasus sharded `shards` map) di `internal/driver/mongodb/mongodb_test.go` atau utilitas parser frontend.
- **Kriteria selesai:**
  - [ ] Panel Explain MongoDB menampilkan ringkasan KPI eksekusi, peringatan jelas untuk `COLLSCAN` / in-memory `SORT`, dan pohon tahapan `executionStages` di samping Raw JSON.
  - [ ] Tab Replica Set dan Sharding di `MongoInfoModal` menampilkan kartu status anggota, Replication Lag per node `SECONDARY`, dan daftar shard/status balancer secara terstruktur.

---

### MG-29 — Dukungan sesi transaksi multi-dokumen (`StartSession` / `withTransaction`) di Query Console
- **Kategori / Prio / Effort:** FITUR / P3 / L
- **Lokasi:**
  - `internal/driver/mongodb/shell_parser.go` & `shell_exec.go`
  - `frontend/src/utils/driverCapabilities.ts:226-256` (`supportsTransactions`)
- **Masalah:** Sejak MongoDB 4.0 (Replica Set) dan 4.2 (Sharded Cluster), MongoDB mendukung penuh transaksi ACID multi-dokumen lintas koleksi. Namun saat ini `driverCapabilities.ts` menonaktifkan transaksi untuk MongoDB dan `executeShellQueries` (`shell_exec.go:15`) mengeksekusi setiap statement secara independen tanpa `mongo.SessionContext`. Pengguna tidak dapat menguji rangkaian mutasi atomik lalu melakukan `abortTransaction` (rollback) atau `commitTransaction` dari Query Console.
- **Dampak:** Developer tidak dapat menguji skrip mutasi multi-koleksi secara atomik atau melakukan uji coba perubahan (*dry-run* dengan rollback) di lingkungan staging Replica Set/Atlas.
- **Cara reproduksi:**
  1. Coba jalankan blok transaksi di Query Console MongoDB (`session.startTransaction()` atau perintah kontrol `startTransaction` / `abortTransaction`) — belum didukung parser.
- **Langkah perbaikan:**
  1. Tambahkan state `activeSession mongo.Session` per sesi koneksi/konsol di `MongoDBDriver` (dilindungi mutex dan timeout otomatis `60s` sesuai batas default `transactionLifetimeLimitSeconds` MongoDB agar tidak menahan wiredTiger cache/locks!).
  2. Dukung perintah shell ringkas `db.startTransaction()`, `db.commitTransaction()`, dan `db.abortTransaction()` (serta alias sintaks `session = db.getMongo().startSession(); session.startTransaction(); ...; session.commitTransaction()`):
     - Ketika transaksi aktif, bungkus `ctx` eksekusi menggunakan `mongo.NewSessionContext(ctx, activeSession)` sehingga seluruh `insertOne`, `updateOne`, `deleteOne`, `find`, dan `aggregate` di konsol berjalan di dalam transaksi tersebut.
     - Jika terhubung ke standalone `mongod` (bukan Replica Set/mongos), kembalikan pesan error ramah: `"Multi-document transactions require a MongoDB Replica Set or Sharded Cluster"`.
     - Pastikan `Disconnect()` dan penutupan tab selalu memanggil `activeSession.AbortTransaction` + `EndSession` apabila ada transaksi yang belum di-commit.
- **Test yang harus ditambah:**
  - Unit test parser perintah transaksi dan integration test (`//go:build integration`) pada Replica Set: `startTransaction` → `insertOne` → `abortTransaction` memastikan dokumen batal tersimpan, dan `commitTransaction` memastikan dokumen tersimpan atomik.
- **Kriteria selesai:**
  - [ ] Pengguna dapat memulai, mem-commit, dan membatalkan transaksi multi-dokumen pada Replica Set / Sharded Cluster dari Query Console.
  - [ ] Sesi transaksi yang menggantung otomatis dibersihkan saat timeout atau saat koneksi ditutup.

---

### MG-30 — Bersihkan cabang duplikat mati `mongodb` di `gridFormatters.ts`, variabel/tipe tak terpakai, dan label SQL di UI MongoDB
- **Kategori / Prio / Effort:** HAPUS / P3 / S
- **Lokasi:**
  - `frontend/src/components/grid/gridFormatters.ts:530-592` (`buildDeleteSql` / generator DML memiliki dua blok `if (drv === 'mongodb')` yang identik/mati)
  - `internal/driver/mongodb/mongodb.go:720` (`var _ = ...`), `shell_exec.go:238` (`type primitiveD`), `sql_compat.go:656` (`var _ = ...`)
  - `frontend/src/components/modals/RenameTableModal.tsx` & `ExportModal.tsx` (label "Table" / "SQL" yang bocor saat driver `mongodb`)
- **Masalah:**
  1. Di `gridFormatters.ts` sekitar baris `535-590`, terdapat cabang `if (drv === 'mongodb')` kedua di baris `569-589` yang **tidak pernah dapat dicapai (*unreachable dead code*)** karena sudah di-`return` oleh cabang `if (drv === 'mongodb')` pertama di atasnya.
  2. Di backend `internal/driver/mongodb/`, tersisa deklarasi dummy penahan kompilasi sementara: `mongodb.go:720`, `sql_compat.go:656`, dan alias tak terpakai `type primitiveD = bson.D` di `shell_exec.go:238`.
  3. Beberapa modal bersama (seperti `RenameTableModal` yang menampilkan label *"Rename Table"* alih-alih *"Rename Collection"* saat dipanggil dari konteks koleksi MongoDB) masih membocorkan terminologi relasional SQL.
- **Dampak:** Menambah kebingungan pembacaan kode saat memelihara `gridFormatters.ts` (mengubah satu blok `mongodb` tanpa sadar blok duplikatnya mati) serta inkonsistensi istilah antara "Table" dan "Collection" di UI.
- **Cara reproduksi:**
  1. Buka `frontend/src/components/grid/gridFormatters.ts:535-590` — terlihat dua blok `mongodb` berurutan yang salah satunya kode mati.
  2. Klik kanan koleksi MongoDB → **Rename** — dialog masih memakai istilah generik "Table".
- **Langkah perbaikan:**
  1. Hapus cabang `mongodb` yang duplikat/mati di `gridFormatters.ts:569-589`.
  2. Hapus `var _ = ...` dan `type primitiveD` yang tidak dipakai di `mongodb.go:720`, `shell_exec.go:238`, dan `sql_compat.go:656`.
  3. Sesuaikan istilah objek pada `RenameTableModal` dan `ExportModal` agar menggunakan `"Collection"` / `"Documents"` ketika `driver === 'mongodb'` (berdasarkan `getDriverCapabilities(driver)`).
- **Test yang harus ditambah:**
  - Pastikan `go vet ./internal/driver/mongodb/...` dan build TypeScript frontend (`npm run build` / `tsc --noEmit`) lulus bersih tanpa dead-code atau unused symbol.
- **Kriteria selesai:**
  - [ ] Tidak ada lagi blok kondisi `mongodb` duplikat di `gridFormatters.ts` maupun deklarasi dummy `var _ = ...` di `internal/driver/mongodb/`.
  - [ ] Dialog bersama yang dibuka untuk koneksi MongoDB menampilkan terminologi **Collection** / **Document** secara konsisten.

---

### MG-31 — Satukan lexer/splitter MQL antara `internal/driver/splitter.go` dan `internal/driver/mongodb/shell_parser.go`
- **Kategori / Prio / Effort:** TEKNIS / P3 / M
- **Lokasi:**
  - `internal/driver/splitter.go:1224-1505` (`SplitMongoStatements`, `sanitizeMongoJS`)
  - `internal/driver/mongodb/shell_parser.go:36-169` (`splitMongoShellStatements`, `findMatchingParen`)
  - `internal/driver/mongodb/bson_codec.go:728-965` (`readShellString`, `readRegexLiteral`, `findMatchingParen`, `splitTopLevelArgs`)
- **Masalah:** Saat ini terdapat **tiga implementasi pemindai/lexer JavaScript-MQL yang terpisah dan tidak sinkron**:
  1. `SplitMongoStatements` & `sanitizeMongoJS` di `internal/driver/splitter.go` (dipakai oleh `QueryService` untuk memecah statement dan memeriksa `IsReadOnly` **sebelum** dikirim ke driver; mengenal template literal backtick `` `...` ``, tetapi **tidak** mengenal literal regex `/.../`!).
  2. `splitMongoShellStatements` di `internal/driver/mongodb/shell_parser.go` (dipakai oleh `MongoDBDriver.Execute` untuk mengeksekusi statement; mengenal literal regex `/.../`, tetapi perilaku komentar `--` dan template literal berbeda dari `splitter.go`!).
  3. `findMatchingParen` & `splitTopLevelArgs` di `bson_codec.go` (duplikat dari `shell_parser.go` dan tidak mengenal literal regex maupun komentar!).
  Perbedaan cara membelah statement antara pemeriksa keamanan (`splitter.go`) dan eksekutor (`shell_parser.go`) adalah sumber klasik kerentanan *parser differential* (sebagaimana terbukti pada MG-01 dan MG-13). Penyatuan ini menyentuh kode bersama `internal/driver/splitter.go` (lihat `plan_shared.md`).
- **Dampak:** Setiap perbaikan edge-case sintaks MQL (regex, komentar, template literal, newline method chaining `.find()\n.limit(10)`) harus diubah di tiga tempat berbeda dan mudah terlewat sehingga menimbulkan celah keamanan atau bug parsing.
- **Cara reproduksi:**
  1. Bandingkan hasil `driver.SplitMongoStatements("db.c.find({ x: /a;b/ }); db.c.count()")` (terpecah menjadi 3 bagian yang salah!) dengan `splitMongoShellStatements(...)` di `shell_parser.go` (terpecah menjadi 2 bagian yang benar!).
- **Langkah perbaikan:**
  1. Ekstrak satu paket/modul lexer MQL bersama yang ringan (mis. `internal/driver/mongolex` atau fungsi terpublikasi tunggal di `internal/driver`) yang menangani secara seragam:
     - String `'...'`, `"..."`, dan template literal `` `...` `` beserta escape lengkap.
     - Komentar baris `// ...` (serta `-- ...` awal baris) dan komentar blok `/* ... */`.
     - Literal regex `/pattern/flags` (termasuk character class `[/;)]` dan kontekstual pembedaan operator pembagian `/` vs awal regex).
     - Kedalaman kurung `()`, `[]`, `{}` serta kelanjutan baris method chaining (`db.users.find()\n  .sort({ a: 1 })\n  .limit(10)` tidak boleh terpotong pada newline!).
  2. Gunakan lexer tunggal tersebut baik di `driver.SplitMongoStatements` / `IsReadOnlySafeMongoQuery` maupun di `shell_parser.go` dan `bson_codec.go`.
- **Test yang harus ditambah:**
  - Fuzz test Go (`func FuzzSplitAndParseMongo(f *testing.F)` di `internal/driver/mongodb/mongodb_test.go`) yang memastikan `driver.SplitMongoStatements(s)` menghasilkan irisan statement yang 100% identik dengan splitter internal eksekutor dan tidak pernah panic pada input sembarang.
- **Kriteria selesai:**
  - [ ] Hanya ada satu implementasi kanonik pemisah statement, komentar, string, kurung, dan regex MQL di seluruh codebase.
  - [ ] Method chaining lintas baris (`db.c.find()\n  .limit(5)`) dan regex `/a;b/` diparse identik oleh validator maupun eksekutor, diverifikasi dengan fuzz test.

---

### MG-32 — Tambah suite integration test MongoDB berbasis Replica Set Docker (`mongo:7`) untuk 18 tipe BSON, read-only, GridFS, Change Stream, dan backup
- **Kategori / Prio / Effort:** TEKNIS / P3 / M
- **Lokasi:**
  - `internal/driver/mongodb/mongodb_integration_test.go` (file baru dengan build tag `//go:build integration`)
  - `internal/services/mongo_integration_test.go` (file baru dengan build tag `//go:build integration`)
- **Masalah:** Seluruh 10 test yang saat ini ada di `internal/driver/mongodb/mongodb_test.go` (260 baris) hanya menguji fungsi murni pemisahan string dan konversi JSON di memori tanpa satu pun koneksi ke server `mongod` nyata! Akibatnya bug perilaku nyata server seperti kehilangan tipe `ApplyChanges`, kegagalan `parseWhereClause` dari `DataGrid`, ketidakcocokan `MatchedCount == 0`, serialisasi `fullDocument` Change Stream, `MONGODB-X509`, hingga argumen `--collection` `mongodump` lolos tanpa terdeteksi oleh CI/developer.
- **Dampak:** Regresi pada interaksi protokol wire MongoDB, cursor, index, validator, GridFS, dan Change Stream tidak terjaring otomatis saat upgrade `mongo-driver` atau refactoring.
- **Cara reproduksi:**
  1. Jalankan `go test -v ./internal/driver/mongodb/...` — hanya menguji parser statis selama `0.006s`, tidak ada test integrasi yang membaca `DHUB_MONGO_TEST_URI`.
- **Langkah perbaikan:**
  1. Buat `internal/driver/mongodb/mongodb_integration_test.go` (`//go:build integration`) yang membaca variabel lingkungan `DHUB_MONGO_TEST_URI` (jika kosong, `t.Skip("set DHUB_MONGO_TEST_URI to run MongoDB integration tests")`) dan menggunakan database unik per test (`dhub_it_<timestamp>`) dengan `t.Cleanup` `Drop(ctx)`.
  2. Cakup skenario wajib berikut:
     - **Round-trip 18 tipe BSON:** `Double`, `String`, `Object` (`bson.D` terurut), `Array`, `Binary` (subtype `0` & UUID subtype `4`), `ObjectId`, `Boolean`, `Date` (pra-1970 & milidetik), `Null`, `RegExp`, `Int32`, `Timestamp`, `Int64` (`> 2^53-1`), `Decimal128`, `MinKey`, `MaxKey` — baik melalui `Execute` MQL, `ApplyChanges` grid, maupun Export/Import `ejson`.
     - **Varian `_id` non-standar:** edit & hapus baris dengan `_id` bertipe `ObjectID`, `String` 24-hex, UUID, `Int64` besar, dan composite `bson.D`.
     - **Penegakan `readOnly`:** pastikan semua perintah tulis, `$out`, `$merge`, `explain` tulis, dan `ApplyChanges` ditolak saat `d.SetReadOnly(true)`.
     - **Koleksi khusus & Index:** Time-Series, Clustered, Capped, View, Validator `$jsonSchema`, TTL/Partial/Wildcard/Collation/Hidden index.
     - **GridFS, Change Stream, & Transaksi:** upload/download GridFS, tangkap event `insert`/`update` Change Stream dengan verifikasi format JSON `fullDocument`, serta `startTransaction` + `abortTransaction`/`commitTransaction`.
- **Test yang harus ditambah:**
  - File `internal/driver/mongodb/mongodb_integration_test.go` dan `internal/services/mongo_integration_test.go` itu sendiri (minimal 12 sub-test end-to-end).
- **Kriteria selesai:**
  - [ ] Menjalankan `DHUB_MONGO_TEST_URI="mongodb://127.0.0.1:27017/?replicaSet=rs0&directConnection=true" /home/tss/sdk/go1.25.0/bin/go test -tags=integration -v ./internal/driver/mongodb/... ./internal/services/... -run Mongo` lulus 100% hijau tanpa kebocoran database/goroutine.

---

## 3. Fitur yang belum ada

Ringkasan kapabilitas standar klien MongoDB modern (setara MongoDB Compass / Studio 3T) yang saat ini belum tersedia atau baru setengah jalan di DHub, beserta pemetaan ke item rencana di atas:

1. **Manajemen Atlas Search & Vector Search Index (`MG-24` & `MG-16`):** Panel eksekusi `$vectorSearch` sudah ada tetapi tersembunyi (`supportsVectorSearch: false`), dan UI maupun shell belum mendukung `getSearchIndexes`, `createSearchIndex`, `updateSearchIndex`, serta `dropSearchIndex`.
2. **Opsi Index Lanjutan & Hidden Index (`MG-25`):** UI pembuatan index di `MongoCollectionModal` belum menyediakan tipe `"2dsphere"`, `"hashed"`, `"text"`, Wildcard (`"$**"` + `wildcardProjection`), `partialFilterExpression`, `collation` (*case-insensitive*), dan tombol cepat **Hide / Unhide Index** (`collMod`).
3. **Inspeksi & `collMod` Koleksi Time-Series dan Clustered (`MG-26`):** Pembuatan Clustered Collection (`clusteredIndex`), bucketing kustom Time-Series (`bucketMaxSpanSeconds`, `bucketRoundingSeconds`), tampilan badge/properti koleksi khusus, serta modifikasi retensi TTL (`expireAfterSeconds`) belum tersedia di UI.
4. **Streaming Koleksi Besar (`driver.RowStreamer`) & Mode Canonical vs Relaxed Extended JSON v2 (`MG-27`):** `MongoDBDriver` belum mengimplementasikan `RowStreamer` dan ekspor/impor EJSON lossless untuk koleksi skala ratusan ribu hingga jutaan dokumen.
5. **Visualisasi Pohon Eksekusi Explain & Kartu Topologi Replica Set / Sharding (`MG-28`):** Hasil `explain("executionStats")` dan informasi Replica Set (`replSetGetStatus`) / Sharding (`listShards`) masih ditampilkan sebagai teks JSON mentah tanpa sorotan `COLLSCAN` vs `IXSCAN`, rasio selektivitas dokumen, maupun kalkulasi Replication Lag tiap node `SECONDARY`.
6. **Schema Analyzer Distribusi Tipe Polimorfik (`MG-22`):** Pengambilan struktur koleksi baru menyampel 50 dokumen paling tua tanpa sampling acak `$sample` / dokumen terbaru dan belum menampilkan persentase kemunculan/tipe per field.
7. **Sesi Transaksi Multi-Dokumen di Query Console (`MG-29`):** Belum mendukung `startTransaction` / `commitTransaction` / `abortTransaction` untuk pengujian operasi atomik pada Replica Set dan Sharded Cluster.

---

## 4. Fitur yang sebaiknya tidak ada (HAPUS)

Fitur, fallback kompromi, dan artefak relasional SQL yang membahayakan integritas data atau menyesatkan pengguna MongoDB sehingga harus dihapus:

1. **Skrip Shell Palsu `DHUB_PORTABLE_BACKUP_TOOL_V1` untuk `mongodump` / `mongorestore` (`MG-17` & `MG-07`):** Menulis skrip `/bin/sh` dummy yang hanya melakukan `echo` dan keluar `exit 0` ketika unduhan binary gagal membuat pengguna mengira backup/restore produksi telah berhasil padahal 0 byte data yang dicadangkan/dipulihkan. Wajib dihapus dan diganti error jujur (atau native EJSON dump yang eksplisit berbeda ekstensi).
2. **Fallback *Fail-Open* `return bson.M{}` pada `parseWhereClause` (`MG-18` & `MG-04`) dan Pengabaian Klausa SQL Tak Didukung (`MG-15`):** Mengembalikan seluruh dokumen koleksi tanpa error ketika klausa `WHERE` gagal diparse atau mengabaikan `GROUP BY`/`JOIN` secara diam-diam melanggar prinsip keamanan data; wajib selalu gagal secara eksplisit (*fail-closed*).
3. **Komentar SQL `--` pada Template Query Console MongoDB (`MG-18` & `MG-09`):** Bukan sintaks MQL/`mongosh` dan langsung mematahkan eksekusi pertama konsol baru.
4. **Kode Mati Duplikat `mongodb` di `gridFormatters.ts`, Guard Variabel Tak Terpakai, dan Istilah "Table" / `.sql` yang Bocor (`MG-30` & `MG-23`):** Cabang `if (drv === 'mongodb')` kedua yang tak terjangkau di `gridFormatters.ts:569-589`, deklarasi `var _ = ...` / `type primitiveD`, penempelan ekstensi `.sql` pada arsip `.archive` MongoDB, serta label "Table" pada dialog rename/export untuk koneksi MongoDB harus dibersihkan.

---

## 5. Urutan pengerjaan

Pengerjaan dibagi menjadi empat fase berurutan dari perlindungan keamanan/integritas data (P0) hingga hutang teknis & pengujian integrasi (P3). Perhatikan koordinasi file yang sering disentuh bersama agar tidak terjadi konflik merge antar-PR.

### Fase 1 — Pengamanan Read-Only & Pencegahan Kehilangan/Korupsi Data (P0)
1. **`MG-01`** — Guard `readOnly` berlapis di `MongoDBDriver` (`mongodb.go`, `shell_exec.go`) + perbaikan `IsReadOnlySafeMongoQuery` (`splitter.go`).
2. **`MG-05`** — Perbaikan `readShellString` untuk escape unicode/JSON (`\uXXXX`, `\xXX`, `\b`, `\f`) di `bson_codec.go` *(kerjakan tepat setelah/bersama `MG-01` karena dekode `\u0024out` harus sudah dihalangi guard AST `MG-01`)*.
3. **`MG-04` + `MG-18`** — Perbaikan pengupasan kurung `WHERE (...)` dan penghapusan fallback `return bson.M{}` di `sql_compat.go`, serta perbaikan pembungkus filter MongoDB di `App.tsx` dan komentar template konsol (`MG-09`).
4. **`MG-03` + `MG-06`** — Pencocokan lossless tipe `_id` + validasi `MatchedCount == 0` di `ApplyChanges` (`bson_codec.go`, `mongodb.go`), serta perbaikan editor inline sel `Date` dan `Timestamp` di `DataGrid.tsx` / `gridFormatters.ts`.
5. **`MG-02`** — Pengambilan dan penyimpanan dokumen tunggal berbasis Extended JSON v2 (`bson.D`) di `MongoDocumentModal.tsx`, `mongo_features_service.go`, `MongoDocumentListView.tsx`, dan `MongoTreeView.tsx` (tanpa kehilangan tipe BSON dan tanpa injeksi `null` dari dokumen tetangga).
6. **`MG-08`** — Pemuatan `validator`, `validationLevel`, dan `validationAction` eksisting via `getCollectionInfos` di `MongoCollectionModal.tsx`.
7. **`MG-07` + `MG-17` + `MG-23`** — Penghapusan skrip dummy `mongodump`/`mongorestore`, perbaikan multi-koleksi (`--excludeCollection`), pemetaan `--nsFrom`/`--nsTo`, ekstensi `.archive`, dan emisi error progress di `backup_tools.go` & `schema_backup_service.go`.

### Fase 2 — Perbaikan Fitur Inti, Koneksi/TLS/SSH, Parser Regex, & EJSON (P1)
8. **`MG-10`** — Helper `db.getCollection(...)` untuk koleksi bertitik/bertanda hubung di `DatabaseExplorer.tsx`, `gridFormatters.ts`, `mongodb.go`, dan `shell_parser.go`.
9. **`MG-11`** — Perbaikan `MONGODB-X509`/`PLAIN` (`$external`), pelestarian opsi URI, SSH tunnel multi-host + `directConnection=true`, penggabungan PEM `SSLKeyPath` `mongodump`, dan redaksi password error di `session_manager.go` & `ConnectionDialog.tsx`.
10. **`MG-13` + `MG-15`** — Pelacakan literal regex pada `findMatchingParen`/`splitTopLevelArgs`, dukungan helper `Timestamp`/`BinData`/`MinKey`/`MaxKey`, penolakan eksplisit `GROUP BY`/`JOIN`, dan penghapusan iterasi acak `map[string]any` di `unmarshalExtJSONDoc`.
11. **`MG-12`** — Import berbasis `bson.UnmarshalExtJSON` ke `bson.D` dan Export `ejson` dari BSON asli di `export_service.go` & `bson_codec.go`.
12. **`MG-14` + `MG-16`** — Pembatasan memori cursor `executeAggregateChain`, akurasi `HasMore`, pembersihan cursor `runCommandDoc`, pembatalan sisi-server `killOp`, pengaktifan `supportsVectorSearch: true`, dan penyambungan input `PROJECT` di `MongoQueryBar` → `DataGrid`.

### Fase 3 — Perbaikan Operasional & Paritas Fitur Klien MongoDB Modern (P2)
13. **`MG-19` + `MG-20` + `MG-21`** — Pembersihan goroutine & serialisasi EJSON `MongoChangeStreamModal`, `skipHistory: true` untuk query internal UI, dialog password aman + multi-role `MongoUserManagerPanel`, dan dukungan string `opid` `mongos` di `ActivityMonitor` / `killOp`.
14. **`MG-22`** — Sampling dokumen terbaru + `$sample` beserta distribusi tipe polimorfik di `GetTableStructure`, pelengkapan opsi `createIndex`, dan dukungan View + opsi index penuh di `SchemaDiffService`.
15. **`MG-24` + `MG-25` + `MG-26`** — Tab Search & Vector Index (`coll.SearchIndexes()`), opsi index lanjutan + Hide/Unhide index, serta inspeksi/`collMod` koleksi Time-Series & Clustered di `MongoCollectionModal.tsx` dan `MongoCreateCollectionModal.tsx` *(koordinasikan perubahan pada `MongoCollectionModal.tsx` dalam satu rangkaian agar state tab tidak berbenturan)*.
16. **`MG-27` + `MG-28`** — Implementasi `driver.RowStreamer` + mode Canonical/Relaxed EJSON di `ExportModal`, serta visualisasi pohon Explain (`COLLSCAN`/`IXSCAN`) di `ExplainPlanPanel` dan kartu Replica Set / Sharding di `MongoInfoModal`.

### Fase 4 — Pembersihan, Penyatuan Lexer, Transaksi, & Integration Test (P3)
17. **`MG-30` + `MG-31`** — Pembersihan kode mati di `gridFormatters.ts` & `internal/driver/mongodb/`, penyesuaian label "Collection", dan penyatuan lexer MQL antara `splitter.go` dan `shell_parser.go` beserta fuzz test.
18. **`MG-29` + `MG-32`** — Implementasi sesi transaksi multi-dokumen (`StartSession`) dan suite lengkap `mongodb_integration_test.go` terhadap Replica Set `mongo:7`.

---

## 6. Catatan untuk pelaksana

### Perintah verifikasi & toolchain Go
- Gunakan binary Go di mesin pengembangan:
  ```bash
  /home/tss/sdk/go1.25.0/bin/go vet ./internal/driver/... ./internal/services/... ./internal/manager/...
  /home/tss/sdk/go1.25.0/bin/go test -race -v ./internal/driver/mongodb/... ./internal/driver/ -run "Test.*Mongo|Fuzz.*Mongo"
  /home/tss/sdk/go1.25.0/bin/go test -race -v ./internal/services/... ./internal/manager/... -run "Mongo"
  ```
- Untuk menjalankan suite integration test (`MG-32`), jalankan kontainer **Replica Set satu-node MongoDB 7** (diperlukan Replica Set — bukan standalone biasa — agar **Change Streams** dan **Multi-Document Transactions** dapat diuji sekaligus):
  ```bash
  docker run -d --rm --name dhub-mongo-it -p 27017:27017 mongo:7 --replSet rs0 --bind_ip_all
  docker exec dhub-mongo-it mongosh --quiet --eval "rs.initiate({_id:'rs0', members:[{_id:0, host:'127.0.0.1:27017'}]})"
  DHUB_MONGO_TEST_URI="mongodb://127.0.0.1:27017/?replicaSet=rs0&directConnection=true" \
    /home/tss/sdk/go1.25.0/bin/go test -tags=integration -race -v ./internal/driver/mongodb/... ./internal/services/... -run Mongo
  ```

### Jebakan teknis yang wajib dihindari
1. **Jangan pernah memakai `bson.M` (`map[string]any`) untuk command, sort, index key, atau `_id` komposit:** Di Go, urutan iterasi `map` diacak secara sengaja oleh runtime. Di MongoDB, elemen pertama `runCommand` **wajib** berupa nama command (`bson.D{{Key: "collMod", Value: collName}, ...}`), dan urutan field pada `sort`, `createIndex`, serta dokumen `_id` komposit menentukan semantik indeks dan kesamaan identitas dokumen. Selalu gunakan `bson.D`!
2. **Batas presisi angka JavaScript (`Number.MAX_SAFE_INTEGER = 9007199254740991`):** Jangan merusak pengaman yang sudah bekerja baik di `bsonValueToCleanValue` (`bson_codec.go:25-30`) yang mengubah `int64` di luar `±(2^53 - 1)` menjadi `string` saat dikirim ke tabel tampilan frontend agar WebView JS tidak membulatkan digit belakang ID Snowflake/Twitter-style. Untuk jalur edit dokumen penuh (`MG-02`), gunakan Extended JSON (`{"$numberLong": "..."}` pada mode Canonical atau biarkan `UnmarshalExtJSON` menanganinya di sisi Go).
3. **Pertahankan bagian yang sudah baik:**
   - Pemeriksaan `cfg.IsReadOnly` pada `MongoGridFSUpload` (`internal/services/mongo_features_service.go:35-41`) sudah tepat dan rapi — jadikan pola acuan untuk semua endpoint tulis layanan MongoDB baru (seperti `SaveMongoDocumentExtJSON` pada `MG-02`).
   - Alur **Preview Affected Count** sebelum eksekusi pada `MongoBatchOpsModal.tsx` dan template stage bertahap pada `MongoAggregationModal.tsx` sudah memiliki UX yang solid; saat menambahkan `{ skipHistory: true }` untuk query internal, pastikan eksekusi akhir yang diminta pengguna secara eksplisit di Query Console tetap tercatat normal di `query_history` (dengan kredensial teredaksi).
4. **Isu lintas-driver (`plan_shared.md`):** Setiap perubahan pada `internal/driver/splitter.go`, `internal/manager/session_manager.go`, `internal/services/backup_tools.go`, `internal/services/schema_backup_service.go`, `internal/services/export_service.go`, `internal/services/query_service.go`, `frontend/src/App.tsx`, dan `frontend/src/components/grid/gridFormatters.ts` mempengaruhi engine lain — pastikan seluruh unit test non-MongoDB (`go test ./internal/...`) juga dijalankan sebelum menandai item selesai.
