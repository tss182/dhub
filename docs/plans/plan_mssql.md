# Rencana Perbaikan Driver Microsoft SQL Server (MSSQL) — DHub

Tanggal review: 2026-11-27. Commit basis: f61b076.

## 0. Cakupan

| Area | File | Catatan |
| :--- | :--- | :--- |
| Backend driver | `internal/driver/mssql/mssql.go` (969 baris) | Seluruh file dibaca. |
| Test driver | `internal/driver/mssql/mssql_test.go` (129 baris) | Hanya unit test murni (quoteIdent, qualifiedName, DDL, DML preview). Tidak ada integration test. |
| Pembuatan koneksi | `internal/manager/session_manager.go:485-535` (`createDriver`, `case "mssql", "sqlserver"`) | DSN, TLS, ApplicationIntent. |
| Kode bersama yang dipakai MSSQL | `internal/driver/executor.go`, `internal/driver/splitter.go`, `internal/driver/tab_session.go` | Hanya bagian khusus MSSQL yang dibahas. Detail umum ada di plan_shared.md. |
| Service | `internal/services/query_service.go:434,462` (savepoint), `schema_ddl_service.go:35-41,378-388`, `schema_diff_service.go:46,387,539,964`, `backup_tools.go:75,297,360,621-697,700-1000`, `schema_backup_service.go:992-1032,1433-1490`, `export_service.go:292` | Cabang `mssql`/`sqlserver`. |
| Frontend | `utils/driverCapabilities.ts:211-218`, `utils/sqlIdentifier.ts`, `components/modals/ConnectionDialog.tsx`, `components/modals/CreateTableModal.tsx`, `components/modals/RenameTableModal.tsx`, `components/users/UserManager.tsx`, `components/grid/DataGrid.tsx`, `components/grid/gridFormatters.ts`, `components/editor/SqlWorksheet.tsx`, `components/layout/DatabaseExplorer.tsx`, `components/monitor/ActivityMonitor.tsx`, `App.tsx` | Hasil `grep -ril mssql frontend/src`. |
| Library | `github.com/microsoft/go-mssqldb v1.11.2` (go.mod baris 11) | Sumber library dibaca di `$(go env GOMODCACHE)` untuk memastikan perilaku `encrypt`, `RowsAffected`, nama tipe, dan GUID. |

Hasil perintah (dijalankan saat review, tanpa docker):

- `go test ./internal/driver/mssql/...` → **lulus** (4 test).
- `go vet ./internal/driver/mssql/...` → **bersih**, tidak ada peringatan.
- `go test -run MSSQL ./internal/manager/ ./internal/driver/` → **lulus** (7 test).
- Probe sementara memakai `go test -overlay` (file test virtual, tidak ada file repo yang diubah) untuk memastikan perilaku splitter, read-only, dan paging. Hasilnya dikutip di temuan terkait (MS-01, MS-06, MS-08, MS-09).

Catatan: tidak ada SQL Server di `docker-compose.yml`. Klaim yang butuh server sungguhan diberi tanda **perlu verifikasi** beserta cara memverifikasinya.

## 1. Ringkasan temuan

| ID | Judul | Kategori | Prio | Effort |
| :--- | :--- | :--- | :--- | :--- |
| MS-01 | Script dipecah di setiap `;`: body `CREATE PROCEDURE/TRIGGER` tanpa `BEGIN…END` terpotong dan sisanya langsung dieksekusi; variabel `DECLARE` hilang | BUG | P0 | L |
| MS-02 | Explain di worksheet mengirim `SET SHOWPLAN_ALL ON;` dan tidak pernah mematikannya, jadi query berikutnya di tab itu tidak dieksekusi | BUG | P0 | S |
| MS-03 | Identifier MSSQL di frontend dibungkus `[...]` tanpa escape `]` → SQL injection lewat nama objek | BUG | P0 | M |
| MS-04 | Mode SSL default `disable` dipetakan ke `encrypt=disable`, jadi paket login (password) tidak terenkripsi | BUG | P0 | S |
| MS-05 | Backup SQL native untuk MSSQL menghasilkan file yang kehilangan/menggandakan baris dan tidak bisa direstore | BUG | P0 | M |
| MS-06 | Read-only bisa ditembus lewat `OPENQUERY`/`OPENROWSET`/`OPENDATASOURCE` | BUG | P0 | S |
| MS-07 | Pool `SetMaxOpenConns(4)` + koneksi yang di-pin per tab → pool habis, explorer/grid macet | BUG | P1 | S |
| MS-08 | Paging server-side MSSQL: halaman ke-2 gagal untuk JOIN/kolom tanpa nama, urutan halaman tidak deterministik | BUG | P1 | M |
| MS-09 | Hanya result set pertama yang tampil; hasil `OUTPUT`, `sp_who2`, batch berawalan `DECLARE/IF` dibuang | BUG | P1 | M |
| MS-10 | `ApplyChanges` salah menolak update/delete pada tabel yang punya trigger (row count trigger ikut dijumlah) | BUG | P1 | S |
| MS-11 | `ApplyChanges` mengirim semua nilai sebagai string: kolom `varbinary`/`binary` gagal, `datetime` dengan 6 digit fraksi gagal | BUG | P1 | M |
| MS-12 | Edit sel `datetimeoffset` di grid membuang offset zona waktu; `timestamp` (rowversion) dianggap tanggal | BUG | P1 | S |
| MS-13 | Metadata index memasukkan kolom `INCLUDE` sebagai kolom kunci (urutan juga salah) | BUG | P1 | S |
| MS-14 | DDL hasil `generateMSSQLDDL` tidak akurat (identity seed, nama PK, clustered, CHECK, computed, presisi datetime2, filtered index, DESC) | BUG | P1 | M |
| MS-15 | Create/Alter Table MSSQL mengabaikan FK, CHECK, trigger, komentar, perubahan default; default fungsi dikutip sebagai string | BUG | P1 | L |
| MS-16 | Named instance (`host\SQLEXPRESS`) dan host IPv6 merusak DSN | BUG | P1 | S |
| MS-17 | Backup/restore via `sqlcmd` salah tempat file, selalu `-C`, mengabaikan SSH, restore `.sql` melaporkan sukses walau error | BUG | P1 | M |
| MS-18 | Komentar kolom salah sambung (`minor_id = ORDINAL_POSITION`, tanpa `class = 1`) → komentar salah/kolom ganda | BUG | P2 | S |
| MS-19 | Mode TLS `verify-ca` gagal lewat SSH dan sebenarnya sama dengan `verify-full` | BUG | P2 | S |
| MS-20 | `driverCapabilities.mssql` salah: sequence disembunyikan, savepoint disembunyikan, system DB kosong, alias `sqlserver` tidak dikenal | BUG | P2 | S |
| MS-21 | Error metadata ditelan (`rows.Err`, scan error, sub-query gagal), tabel tidak ada → struktur kosong | BUG | P2 | S |
| MS-22 | SQL literal untuk MSSQL salah: `TRUE/FALSE` tidak valid, tanpa prefiks `N'...'` (data Unicode rusak) | BUG | P2 | S |
| MS-23 | User Manager MSSQL: create login+user tidak atomik, user dibuat di DB koneksi (biasanya `master`), drop meninggalkan user yatim | BUG | P2 | M |
| MS-24 | Schema diff ke MSSQL: `ADD ... NOT NULL` tanpa default gagal, `ALTER COLUMN` abaikan default/constraint | BUG | P2 | M |
| MS-25 | `GO n` (ulangi batch n kali) diam-diam dijalankan sekali | BUG | P2 | S |
| MS-26 | Pesan `PRINT`/`RAISERROR` (info message) tidak ditampilkan | FITUR | P2 | M |
| MS-27 | Opsi koneksi: Windows/Integrated auth, Azure AD, named instance, `app name`, timeout | FITUR | P2 | M |
| MS-28 | Execution plan grafis / actual plan (`SHOWPLAN_XML`, `STATISTICS XML`) | FITUR | P2 | L |
| MS-29 | Activity Monitor: sesi idle, blocking chain, validasi `KILL` | FITUR | P2 | S |
| MS-30 | Drop database: tutup pool DHub + opsi `SET SINGLE_USER WITH ROLLBACK IMMEDIATE` | FITUR | P2 | S |
| MS-31 | Hasil `FOR JSON`/`FOR XML` terpecah ke banyak baris, perlu digabung | FITUR | P2 | S |
| MS-32 | Insert baris via grid ke kolom IDENTITY/rowversion/computed (perlu verifikasi) | BUG | P2 | S |
| MS-33 | Object explorer: synonym, user-defined type, beda procedure vs function, tabel temporal | FITUR | P3 | M |
| MS-34 | `ListDatabases` menampilkan DB yang tidak bisa diakses user (`HAS_DBACCESS`) | FITUR | P3 | S |
| MS-35 | Presisi tampilan: `real` muncul dengan artefak float32, `datetime2(7)` dipotong ke 6 digit | BUG | P3 | S |
| MS-36 | Race di `dbFor`: pool bisa di-evict dan ditutup setelah dikembalikan ke pemanggil | BUG | P3 | S |
| MS-37 | `StreamQuery` (export) tidak memahami `GO` dan hanya membaca result set pertama | BUG | P3 | S |
| MS-38 | Tidak ada integration test MSSQL | TEKNIS | P3 | M |
| MS-39 | Field Client Certificate/Key di tab SSL untuk MSSQL diabaikan backend | HAPUS | P2 | S |
| MS-40 | Opsi trigger `BEFORE` untuk MSSQL (tidak ada di T-SQL) | HAPUS | P3 | S |
| MS-41 | Alias database `"main"` di `dbFor` dan fallback diam-diam ke `dbo` di `ListSchemas` | HAPUS | P3 | S |

Total: 41 temuan. P0 = 6, P1 = 11, P2 = 16, P3 = 8.

## 2. Detail temuan

### MS-01 — Script dipecah di setiap `;`: body procedure/trigger terpotong, variabel hilang
- **Kategori / Prio / Effort**: BUG / P0 / L
- **Lokasi**:
  - `internal/driver/splitter.go:529-545` (`SplitStatementsForDialect`, pemecahan di `;` saat `beginDepth == 0`) dan `:577-579` (`pendingCompoundBody` hanya berarti kalau ada `BEGIN`).
  - `internal/driver/executor.go:334-440` (`ExecuteStatementsWithDialect`, tiap potongan dieksekusi sebagai batch terpisah).
  - `internal/driver/mssql/mssql.go:723` (`Execute` memanggil `ExecuteStatementsWithDialect(..., "mssql")`).
  - Akar masalah di kode bersama, lihat plan_shared.md. Bagian ini hanya menjelaskan dampak khusus T-SQL.
- **Masalah**: Untuk dialek `mssql`, splitter memecah di `GO` **dan** di setiap `;`. Di SQL Server, satuan eksekusi adalah *batch* (dipisah `GO`), bukan statement. Hasil probe (`go test -overlay`):
  ```
  "DECLARE @x INT = 1; SELECT @x;"  => ["DECLARE @x INT = 1", "SELECT @x"]
  "CREATE PROCEDURE dbo.cleanup AS DELETE FROM logs; DELETE FROM audit;"
                                    => ["CREATE PROCEDURE dbo.cleanup AS DELETE FROM logs", "DELETE FROM audit"]
  "IF 1=1 SELECT 1; ELSE SELECT 2;" => ["IF 1=1 SELECT 1", "ELSE SELECT 2"]
  ```
  Executor menjalankan tiap potongan dengan `ExecContext`/`QueryContext` terpisah. Variabel T-SQL hanya hidup dalam satu batch.
- **Dampak**:
  - **Kehilangan data**: `CREATE PROCEDURE ... AS DELETE FROM logs; DELETE FROM audit;` membuat procedure yang hanya berisi DELETE pertama, lalu **langsung menjalankan `DELETE FROM audit`**. Hal yang sama terjadi pada `CREATE TRIGGER ... AS stmt1; stmt2;` dan `CREATE FUNCTION` inline.
  - `DECLARE @x ...; SELECT @x;` gagal dengan "Must declare the scalar variable @x".
  - `IF ... ; ELSE ...;` gagal dengan "Incorrect syntax near ELSE".
- **Cara reproduksi**: Di worksheet MSSQL jalankan `CREATE TABLE dbo.t1(id int); INSERT dbo.t1 VALUES (1);` lalu `CREATE PROCEDURE dbo.p AS SELECT 1; DELETE FROM dbo.t1;`. Setelah itu `SELECT COUNT(*) FROM dbo.t1` hasilnya 0 dan `sp_helptext 'dbo.p'` hanya berisi `SELECT 1`.
- **Langkah perbaikan**:
  1. Tambah fungsi baru di `internal/driver/splitter.go`: `SplitMSSQLBatches(sql string) []MSSQLBatch` dengan `type MSSQLBatch struct { SQL string; Repeat int }`. Fungsi ini hanya memecah di baris `GO` (pakai `parseMSSQLGoLine` yang sudah ada, `splitter.go:169`) dan **tidak** memecah di `;`. Tetap hormati string, komentar, dan `[ident]` (salin loop pemindai yang sudah ada, matikan cabang pemisah `;` bila `rules.isMSSQL`). Ambil angka setelah `GO` sebagai `Repeat` (default 1) untuk MS-25.
  2. Di `internal/driver/executor.go` tambahkan `ExecuteMSSQLBatches(ctx, execer, req)`:
     - Untuk tiap batch panggil `execer.QueryContext(ctx, batch.SQL)` (bukan `ExecContext`), karena go-mssqldb mengembalikan semua result set dan row count lewat `*sql.Rows`.
     - Loop: `for { scanRowsResultSet(rows, limit, 0, "mssql"); if !rows.NextResultSet() { break } }`. Simpan setiap result set yang punya kolom sebagai `StatementResult` terpisah.
     - Ambil total row count dari `sql.Result` tidak mungkin lewat `Rows`. Pakai `ExecContext` hanya bila batch tidak menghasilkan kolom. Alternatif yang lebih sederhana: jalankan `QueryContext`, dan kalau `len(columns)==0` untuk semua set, tampilkan "Commands completed successfully" dengan `RowsAffected = -1` (perlu verifikasi apakah go-mssqldb mengekspos count via `sqlexp.ReturnMessage`, lihat MS-26).
     - Paging (`Limit/Offset`) hanya diterapkan secara client-side pada result set (jangan bungkus batch dengan `wrapSelectForPaging`, karena batch bisa berisi banyak statement).
  3. Di `internal/driver/mssql/mssql.go:723` ganti panggilan `driver.ExecuteStatementsWithDialect(ctx, conn, req, "mssql")` dengan `driver.ExecuteMSSQLBatches(ctx, conn, req)`. Pertahankan jalur lama hanya untuk request dari grid tabel (satu `SELECT` tanpa `;` di tengah) agar paging server-side (MS-08) tetap bekerja: deteksi dengan `len(SplitStatementsForDialect(sql,"mssql")) == 1 && IsQueryReturningRows(sql)`.
  4. Pemeriksaan read-only (`ValidateReadOnlyScript`) tetap boleh memakai pemecahan per `;` (lebih ketat), jadi tidak perlu diubah.
  5. Restore native (`backup_tools.go`, `restoreDatabaseNativeSQL`) juga harus mengirim per batch `GO`, bukan per `;` (koordinasi dengan pemilik SH-).
- **Test yang harus ditambah** (`internal/driver/splitter_test.go`):
  - `TestSplitMSSQLBatches_ProcedureWithoutBeginEnd`: input `"CREATE PROCEDURE dbo.p AS DELETE FROM a; DELETE FROM b;"` → 1 batch dengan SQL identik (setelah trim).
  - `TestSplitMSSQLBatches_DeclareKeepsScope`: `"DECLARE @x INT = 1; SELECT @x;"` → 1 batch.
  - `TestSplitMSSQLBatches_GoSeparator`: `"SELECT 1\nGO\nSELECT 2;\nGO 3\n"` → `[{SELECT 1,1},{SELECT 2;,3}]`.
  - `TestSplitMSSQLBatches_GoInsideStringAndComment`: `"SELECT 'x\nGO\n'\n/*\nGO\n*/ SELECT 2"` → 1 batch.
  - Integration (lihat Bagian 6): `DECLARE @x INT = 5; SELECT @x AS v;` → 1 result, `v = 5`.
- **Kriteria selesai**:
  - [ ] Contoh reproduksi di atas tidak menghapus baris dan `sp_helptext` menampilkan body lengkap.
  - [ ] `DECLARE ...; SELECT ...` dan `IF ...; ELSE ...;` berjalan di worksheet.
  - [ ] Semua test splitter/executor lama tetap lulus.

### MS-02 — Explain worksheet meninggalkan `SHOWPLAN_ALL ON` di sesi tab
- **Kategori / Prio / Effort**: BUG / P0 / S
- **Lokasi**:
  - `frontend/src/components/editor/SqlWorksheet.tsx:1867-1868` (`handleExplain`: `prefix = 'SET SHOWPLAN_ALL ON; '`).
  - `frontend/src/App.tsx:3140-3142` (`onExplain` → `handleExecuteQuery(..., 'explain')`, request membawa `tabId`, `App.tsx:2057`).
  - `internal/driver/mssql/mssql.go:686-694` (`Execute` memakai koneksi yang di-pin per tab) dan `internal/driver/tab_session.go:48-80` (`Acquire` mengembalikan koneksi yang sama tanpa reset).
- **Masalah**: SQL yang dikirim adalah `SET SHOWPLAN_ALL ON; <stmt>`. Splitter memecahnya menjadi dua batch. `SET SHOWPLAN_ALL ON` berlaku di sesi koneksi dan tidak pernah di-`OFF`. Koneksi itu di-pin ke tab, jadi semua run berikutnya di tab tersebut berjalan dalam mode SHOWPLAN. Dalam mode ini SQL Server **tidak mengeksekusi** statement, hanya mengembalikan rencana. `INSERT/UPDATE/DELETE` lewat `ExecContext` tetap "sukses" dengan 0 baris.
  Ironisnya backend sudah punya jalur `EXPLAIN ` yang benar (`mssql.go:706-721`: `SET SHOWPLAN_XML ON`, eksekusi, lalu `defer ... SET SHOWPLAN_XML OFF`), tetapi frontend tidak memakainya.
- **Dampak**: Setelah klik Explain sekali, query DML berikutnya di tab itu tampak berhasil padahal tidak menulis apa pun. User mengira data sudah tersimpan.
- **Cara reproduksi**: Tab baru MSSQL → `SELECT 1` → klik Explain → jalankan `INSERT INTO dbo.t1 VALUES (99)` → status sukses → `SELECT * FROM dbo.t1 WHERE id=99` di tab lain → kosong.
- **Langkah perbaikan**:
  1. `SqlWorksheet.tsx:1867-1868`: ganti `prefix = 'SET SHOWPLAN_ALL ON; '` menjadi `prefix = 'EXPLAIN '` supaya jalur backend `mssql.go:706` dipakai.
  2. `mssql.go:706`: buat deteksi lebih toleran. Pakai `driver.StripLeadingComments` lalu cek kata pertama `EXPLAIN` diikuti whitespace apa pun (bukan hanya spasi). Contoh:
     ```go
     clean := strings.TrimSpace(driver.StripLeadingComments(req.SQL))
     if len(clean) > 7 && strings.EqualFold(clean[:7], "EXPLAIN") && unicode.IsSpace(rune(clean[7])) {
         innerSQL := strings.TrimSpace(clean[7:])
         ...
     }
     ```
  3. Di jalur EXPLAIN, set `explainReq.Offset = 0` agar plan tidak dibuat untuk query yang dibungkus paging.
  4. Jaring pengaman: di `Execute`, sebelum menjalankan SQL user pada koneksi tab, bila SQL user sendiri mengandung `SET SHOWPLAN_` atau `SET NOEXEC ON`, tampilkan peringatan di `QueryResult.Warnings` (opsional).
- **Test yang harus ditambah**:
  - Frontend (vitest, jika ada) atau test manual: Explain untuk driver `mssql` menghasilkan SQL berawalan `EXPLAIN `.
  - Integration `TestMSSQL_ExplainDoesNotLeakShowplan`: Execute `EXPLAIN SELECT 1` dengan `TabID="t1"`, lalu Execute `SELECT 42 AS v` dengan `TabID="t1"` → kolom `v`, nilai 42 (bukan kolom `StmtText`/XML).
- **Kriteria selesai**:
  - [ ] Tidak ada lagi string `SHOWPLAN_ALL ON` di frontend.
  - [ ] Setelah Explain, DML di tab yang sama benar-benar menulis data.

### MS-03 — Identifier `[...]` di frontend tanpa escape `]` (SQL injection lewat nama objek)
- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi** (semua menyisipkan nama mentah ke `[${...}]`):
  - `frontend/src/components/layout/DatabaseExplorer.tsx:1829` (CREATE DATABASE), `:2234` (rename DB template), `:2264` (DROP DATABASE), `:2386` (DROP TABLE/VIEW), `:2478` (TRUNCATE), `:2691` (`WHERE name = '${seqName}'`), `:2734` (DROP SEQUENCE), `:2862`, `:2904` (`OBJECT_ID('[..].[..]')`), `:2956` (DROP PROCEDURE/FUNCTION), `:3014` (DROP TRIGGER), `:3089` (`SELECT TOP 100`).
  - `frontend/src/components/modals/CreateTableModal.tsx:563-565` (`generateTriggerDDL`), `:1174-1229` (`generateAlterSql`, cabang mssql, termasuk `sp_rename` dengan path tanpa bracket), `:1680-1733` (`generateCreateTableSql`, cabang mssql).
  - `frontend/src/components/modals/RenameTableModal.tsx:70-75` (`sp_rename 'schema.old'` tanpa bracket).
  - `internal/services/schema_ddl_service.go:383` (`OBJECT_ID('[%s].[%s]')` hanya escape `'`, tidak escape `]`, dan literal tanpa `N`).
- **Masalah**: Di T-SQL, `]` di dalam identifier harus ditulis `]]`. Kode di atas tidak melakukannya. Fungsi yang benar sudah ada: `quoteSqlIdentifier` di `frontend/src/utils/sqlIdentifier.ts:7-9` dan `gridFormatters.ts:434`.
- **Dampak**: Nama objek berasal dari database dan bisa dibuat oleh user lain yang berprivilege lebih rendah. Tabel bernama `x]; DROP TABLE dbo.payroll; --` akan menghasilkan, saat admin klik "Drop table" pada tabel itu:
  `DROP TABLE [dbo].[x]; DROP TABLE dbo.payroll; --];` → tabel kedua ikut terhapus. Nama yang hanya mengandung `]` atau `.` juga membuat perintah gagal.
- **Cara reproduksi**: `CREATE TABLE [dbo].[a]]b](id int);` → di explorer pilih Truncate → error sintaks (bukti tidak di-escape). Untuk injeksi, buat tabel `[t]]; SELECT 1 AS pwned; --]` lalu klik Drop dan lihat SQL yang dikirim di history.
- **Langkah perbaikan**:
  1. Di semua lokasi di atas, ganti `[${name}]` dengan `quoteSqlIdentifier('mssql', name)` dari `utils/sqlIdentifier.ts`. Untuk path schema.table pakai `buildQualifiedTablePath('mssql', db, schema, table)`.
  2. Untuk `sp_rename`, kirim nama lama sebagai literal Unicode berisi identifier ber-bracket dan nama baru tanpa bracket:
     ```ts
     const lit = (s: string) => `N'${s.replace(/'/g, "''")}'`;
     const oldPath = `${quoteSqlIdentifier('mssql', schema)}.${quoteSqlIdentifier('mssql', oldName)}`;
     sql = `EXEC sp_rename ${lit(oldPath)}, ${lit(newName)};`;
     // kolom: sp_rename N'[s].[t].[c]', N'baru', 'COLUMN'
     ```
  3. Untuk literal string (`WHERE name = '${seqName}'`) pakai helper `mssqlString(s) = "N'" + s.replace(/'/g,"''") + "'"`. Tambahkan helper ini ke `utils/sqlIdentifier.ts`.
  4. `schema_ddl_service.go:383`: ganti menjadi query berparameter tanpa interpolasi, misalnya `SELECT OBJECT_DEFINITION(OBJECT_ID(QUOTENAME(@p1) + '.' + QUOTENAME(@p2)))` dengan argumen `sch, objName`. Karena `execSingleCell` memakai `drv.Execute` (tanpa parameter), tambahkan method kecil di driver MSSQL `GetObjectDefinition(ctx, db, schema, name) (string, error)` dan panggil lewat type assertion. Alternatif minimal: escape `]` → `]]` lalu `'` → `''` dan pakai prefiks `N`.
  5. Sequence DDL di `schema_ddl_service.go:385-386`: sama, pakai `QUOTENAME(s.name)`.
- **Test yang harus ditambah**:
  - Unit test frontend untuk `generateCreateTableSql`/`generateAlterSql` dengan `tableName = 'a]b'` → mengandung `[a]]b]`.
  - Unit test `buildRenameSql` (RenameTableModal) dengan schema `dbo`, nama `x.y` → `EXEC sp_rename N'[dbo].[x.y]', N'z';`.
  - Go test untuk helper baru `GetObjectDefinition` memakai nama `p]x` (integration).
- **Kriteria selesai**:
  - [ ] `grep -n '\[\${' frontend/src` tidak lagi menemukan interpolasi identifier MSSQL tanpa escape (kecuali teks UI).
  - [ ] Drop/Truncate/Rename tabel bernama `a]b` berhasil.

### MS-04 — `sslMode=disable` (default) → `encrypt=disable`, password dikirim tanpa TLS
- **Kategori / Prio / Effort**: BUG / P0 / S
- **Lokasi**:
  - `internal/manager/session_manager.go:529-531` (cabang `default:` → `q.Set("encrypt", "disable")`).
  - `frontend/src/components/modals/ConnectionDialog.tsx:70` (state awal `'disable'`) dan `:267-271` (driver mssql → `setSslMode('disable')`).
  - Library: `go-mssqldb@v1.11.2/msdsn/conn_str.go:315-316` (`"disable"` → `EncryptionDisabled`).
- **Masalah**: Di go-mssqldb, `encrypt=disable` berarti **tidak ada TLS sama sekali**, termasuk paket LOGIN7. Nilai `encrypt=false` (default library) masih mengenkripsi paket login. Password di LOGIN7 hanya di-XOR, jadi mudah dibaca siapa pun di jaringan. Default UI untuk MSSQL adalah `disable`. Selain itu Azure SQL dan server dengan "Force Encryption" menolak `encrypt=disable`.
- **Dampak**: Kredensial SQL login terekspos di jaringan pada konfigurasi default. Koneksi ke Azure SQL gagal kecuali user mengubah SSL.
- **Cara reproduksi**: Buat koneksi MSSQL baru tanpa mengubah tab SSL, tangkap trafik port 1433 dengan Wireshark (`tds` dissector) → paket Login7 terlihat dalam plaintext.
- **Langkah perbaikan**:
  1. `session_manager.go:529-531`: ubah `default:` menjadi `q.Set("encrypt", "false")` (login tetap terenkripsi, data tidak). Jangan set `trustservercertificate` di cabang ini.
  2. Ganti label opsi `disable` untuk MSSQL di `ConnectionDialog.tsx:1377` menjadi `"disable (only login encrypted)"` khusus driver mssql.
  3. Untuk koneksi baru MSSQL (`ConnectionDialog.tsx:270`) ubah default menjadi `setSslMode('required')`. SQL Server selalu punya sertifikat (self-signed bila tidak dikonfigurasi), jadi `required` (= `encrypt=true` + trust) hampir selalu berhasil.
  4. Tambahkan opsi `strict` (TDS 8.0, SQL Server 2022 / Azure) di dropdown MSSQL dan petakan ke `encrypt=strict` + `trustservercertificate=false`.
- **Test yang harus ditambah** (`internal/manager/session_manager_test.go`):
  - `TestMSSQLDSN_DefaultSSLKeepsLoginEncrypted`: `cfg.SSLMode=""` → DSN hasil `createDriver` (ekspos lewat helper baru `buildMSSQLDSN(cfg, host, port) string` agar bisa dites) berisi `encrypt=false` dan tidak berisi `encrypt=disable`.
  - `TestMSSQLDSN_Strict`: `SSLMode="strict"` → `encrypt=strict`.
- **Kriteria selesai**:
  - [ ] Tidak ada jalur kode yang menghasilkan `encrypt=disable` kecuali user memilih opsi eksplisit.
  - [ ] Koneksi baru MSSQL default ke `required`.

### MS-05 — Backup SQL native MSSQL kehilangan baris dan tidak bisa direstore
- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - `internal/services/backup_tools.go:890-912` (`backupDatabaseNativeSQL`, `SELECT * FROM [t]` dengan `Offset` bertambah).
  - `internal/driver/executor.go:56-61` (`wrapSelectForPaging` untuk `mssql`: `ORDER BY (SELECT NULL) OFFSET ...`).
  - `internal/services/backup_tools.go:621-667` (`formatSQLValue`) dan `:692-697` (`escapeSQLString` → `'...'` tanpa `N`).
  - `internal/driver/executor.go:155-162,214` (nilai sudah dinormalisasi menjadi string: biner → `"0x.."`, waktu → 6 digit fraksi).
  - Akar sebagian di kode bersama (paging backup tanpa urutan stabil), lihat plan_shared.md.
- **Masalah**:
  1. Chunk pertama memakai `SELECT * FROM [t]` (tanpa urutan), chunk berikutnya dibungkus `ORDER BY (SELECT NULL) OFFSET n`. SQL Server tidak menjamin urutan yang sama antar query, terutama pada heap dan plan paralel. Hasilnya baris bisa ganda atau hilang.
  2. Nilai string ditulis `'teks'` tanpa prefiks `N`. Saat restore ke kolom `nvarchar` di database dengan collation non-UTF8, karakter di luar code page (mis. 日本, emoji) menjadi `?`.
  3. Nilai `varbinary`/`binary`/`image` sudah berupa string `"0x..."` dari executor, lalu `formatSQLValue` mengutipnya menjadi `'0x...'`. Konversi implisit `varchar` → `varbinary` tidak diizinkan, jadi INSERT gagal (atau, untuk `binary` lewat CONVERT, menyimpan teks ASCII).
  4. Waktu dengan fraksi diformat `2006-01-02 15:04:05.000000` (`executor.go:214`). Literal string dengan lebih dari 3 digit fraksi **ditolak** oleh tipe `datetime` (error 241 "Conversion failed when converting date and/or time from character string"). **perlu verifikasi** di server: `SELECT CAST('2024-01-01 10:00:00.123000' AS datetime)`.
  5. Kolom computed dan `rowversion`/`timestamp` ikut di `INSERT` (`colHeader` dari semua kolom hasil `SELECT *`) → error 271/273 saat restore.
- **Dampak**: File backup terlihat sukses tetapi isinya tidak lengkap atau gagal saat direstore. Ini kehilangan data yang baru ketahuan saat dibutuhkan.
- **Cara reproduksi**: Buat heap 50.000 baris dengan `chunkSize` kecil (mis. 1000), backup ke `.sql`, hitung `INSERT` unik per id → ada duplikat/selisih (**perlu verifikasi**, hasil bergantung plan). Untuk poin 2-5: tabel `CREATE TABLE dbo.b(id int primary key, n nvarchar(10), v varbinary(4), d datetime, c AS id*2, rv rowversion)`, isi `(1, N'日本', 0x0102, '2024-01-01 10:00:00.123')`, backup lalu restore ke DB baru → gagal.
- **Langkah perbaikan**:
  1. Di `backupDatabaseNativeSQL`, untuk MSSQL pakai `driver.RowStreamer` (`MSSQLDriver.StreamQuery`, `mssql.go:766`) agar seluruh tabel dibaca dalam satu query. Jika tetap memakai chunk, tambahkan `ORDER BY` kolom PK (`tStruct.PrimaryKeys`, di-quote) ke `querySQL`.
  2. Bangun daftar kolom INSERT dari `tStruct.Columns`, buang kolom computed dan rowversion. Untuk itu tambahkan field ke `driver.ColumnMeta` (mis. `IsComputed bool`, `IsGenerated`) dan isi di `GetTableStructure` (`sys.columns.is_computed`, `TYPE_NAME(system_type_id) = 'timestamp'`). Jangan pakai `SELECT *`; pilih kolom yang sama.
  3. Tambahkan fungsi `formatMSSQLLiteral(v any, dataType string) string` di `backup_tools.go` dan pakai untuk `driverLower == "mssql"`:
     - string untuk tipe `n*char`/`ntext`/`xml`/`sql_variant` → `N'...'`; tipe lain → `N'...'` juga aman.
     - tipe biner (`binary`, `varbinary`, `image`, `rowversion`) dan string berawalan `0x` → tulis tanpa kutip: `0x0102`.
     - `datetime`/`smalldatetime` → `CONVERT(datetime, '2024-01-01T10:00:00.123', 126)` (maks 3 digit); `datetime2`/`datetimeoffset`/`time` → literal ISO 8601 `'2024-01-01T10:00:00.1234567'`.
     - `bit` → `1`/`0`.
  4. Tulis `GO` setelah setiap `CREATE TABLE`/`CREATE TRIGGER`/`SET IDENTITY_INSERT` agar file kompatibel dengan `sqlcmd` dan SSMS.
  5. Urutkan pembuatan tabel berdasarkan dependensi FK, atau buat FK setelah semua data (`ALTER TABLE ... ADD CONSTRAINT` di akhir). Koordinasikan dengan SH- karena logika urutan bersama.
- **Test yang harus ditambah** (`internal/services/backup_tools_test.go`):
  - `TestFormatMSSQLLiteral`: `("日本","nvarchar")` → `N'日本'`; `("0x0102","varbinary")` → `0x0102`; `("2024-01-01 10:00:00.123000","datetime")` → `CONVERT(datetime, '2024-01-01T10:00:00.123', 126)`; `(true,"bit")` → `1`; `("O'Brien","varchar")` → `N'O''Brien'`.
  - Integration: backup + restore tabel contoh di atas → `SELECT n, v, d FROM dbo.b` identik, jumlah baris sama.
- **Kriteria selesai**:
  - [ ] Round-trip backup/restore untuk tipe `nvarchar`, `varbinary`, `datetime`, `datetime2(7)`, `datetimeoffset`, `uniqueidentifier`, `decimal(38,10)`, `bit`, computed, rowversion berhasil dan identik.
  - [ ] Jumlah baris hasil restore sama dengan sumber untuk heap 50.000 baris.

### MS-06 — Read-only bisa ditembus lewat `OPENQUERY`/`OPENROWSET`/`OPENDATASOURCE`
- **Kategori / Prio / Effort**: BUG / P0 / S
- **Lokasi**: `internal/driver/splitter.go:1021-1096` (`IsReadOnlySafeQueryForDialect`, daftar kata terlarang di `:1074-1090`). `internal/manager/session_manager.go:506-508` (hanya `ApplicationIntent=ReadOnly`). Akar masalah di kode bersama, lihat plan_shared.md.
- **Masalah**: Isi literal string dibuang sebelum pengecekan kata kunci. `OPENQUERY(linked, 'DELETE ...')` dan `OPENROWSET('SQLNCLI', '...', 'EXEC ...')` menjalankan teks di dalam string. Probe:
  ```
  ro("SELECT * FROM OPENQUERY(LS, 'DELETE FROM t')") = true
  ro("SELECT * FROM OPENROWSET('SQLNCLI','Server=.;Trusted_Connection=yes;','EXEC xp_cmdshell ''whoami''')") = true
  ro("SELECT NEXT VALUE FOR dbo.seq") = true   // mengubah state sequence
  ```
  `ApplicationIntent=ReadOnly` hanya petunjuk routing untuk Availability Group. Pada server biasa tidak membatasi apa pun.
- **Dampak**: Koneksi yang ditandai read-only tetap bisa mengubah data di linked server atau menjalankan perintah lewat ad hoc distributed query. **perlu verifikasi**: butuh linked server atau opsi `Ad Hoc Distributed Queries` aktif. Kode tidak menghalanginya.
- **Cara reproduksi**: Pada server dengan linked server `LS` ke dirinya sendiri, koneksi read-only, jalankan `SELECT * FROM OPENQUERY(LS, 'SET NOCOUNT ON; DELETE FROM db.dbo.t1; SELECT 1')`.
- **Langkah perbaikan**:
  1. Di `splitter.go:1074` tambahkan kata terlarang khusus dialek `mssql`: `OPENQUERY`, `OPENROWSET`, `OPENDATASOURCE`, `OPENXML` (opsional), `NEXT` diikuti `VALUE FOR` (cek frasa `NEXT VALUE FOR`), `WRITETEXT`, `UPDATETEXT`, `SP_`, `XP_`. Lakukan hanya bila `d == "mssql" || d == "sqlserver"` supaya dialek lain tidak terdampak.
  2. Dokumentasikan di UI (ConnectionDialog, checkbox read-only) bahwa untuk MSSQL perlindungan sesungguhnya adalah login dengan role `db_datareader` saja.
- **Test yang harus ditambah** (`internal/driver/splitter_test.go`): `TestReadOnlyMSSQLBlocksPassThrough` dengan tiga input di atas → semua `false`; `SELECT * FROM dbo.t WHERE note = 'openquery'` → `true` (kata di dalam string tidak boleh memblokir).
- **Kriteria selesai**:
  - [ ] Tiga query probe ditolak pada koneksi read-only.
  - [ ] Test read-only lama tetap lulus.

### MS-07 — Pool 4 koneksi habis oleh koneksi yang di-pin per tab
- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**: `internal/driver/mssql/mssql.go:39-49` (`openPool`: `SetMaxOpenConns(4)`), `:686-694` (`Execute` → `tabSessionMgr().Acquire`), `internal/driver/tab_session.go:62-76` (`Acquire` mengambil `pool.Conn` dan menahannya sampai tab ditutup).
- **Masalah**: Setiap tab query yang pernah dijalankan memegang satu koneksi dari pool database tersebut secara permanen. Pool default database hanya punya 4 koneksi dan juga dipakai explorer (`ListObjects`, `GetTableStructure`), grid (`ApplyChanges`), `ServerInfo`, dan `Ping`. Dengan 4 tab query terbuka, semua operasi lain menunggu koneksi bebas tanpa batas waktu (kecuali ctx punya deadline).
- **Dampak**: Aplikasi tampak hang saat membuka tabel atau me-refresh explorer setelah user membuka beberapa tab.
- **Cara reproduksi** (**perlu verifikasi** dengan server): buka 4 tab worksheet pada koneksi MSSQL yang sama, jalankan `SELECT 1` di masing-masing, lalu expand tabel di explorer → loading terus.
- **Langkah perbaikan**:
  1. Pisahkan pool untuk tab: di `MSSQLDriver` tambah map `tabPools map[string]*sql.DB` atau cukup naikkan batas: `db.SetMaxOpenConns(0)` (tanpa batas) untuk pool yang dipakai `TabSessionManager`, dan pertahankan batas kecil untuk pool metadata.
  2. Implementasi paling sederhana: buat dua pool per database: `metaPool` (MaxOpen 4) untuk metadata/grid dan `sessPool` (MaxOpen 0, MaxIdle 0) untuk `TabSessionManager`. `NewTabSessionManager(m.sessDBFor)`.
  3. Tambahkan batas jumlah tab sesi (mis. 32) dan tutup sesi idle > 30 menit tanpa transaksi aktif (koordinasi dengan SH- karena `tab_session.go` kode bersama).
- **Test yang harus ditambah**: integration `TestMSSQL_ManyTabsDoNotStarveMetadata`: buka 6 tab (`Execute` dengan `TabID` berbeda), lalu `ListObjects` dengan `context.WithTimeout(5s)` → tidak error.
- **Kriteria selesai**:
  - [ ] Dengan 10 tab aktif, explorer dan grid tetap responsif.

### MS-08 — Paging server-side MSSQL gagal untuk JOIN/kolom tanpa nama dan tidak deterministik
- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**: `internal/driver/executor.go:56-61` (`wrapSelectForPaging`, cabang mssql) dan `:347-357` (retry hanya untuk pesan "duplicate column", "specified more than once", "ambiguous"). `frontend/src/App.tsx:1662` (query grid tabel `SELECT * FROM ...` tanpa `ORDER BY` default). Akar di kode bersama, lihat plan_shared.md.
- **Masalah**: Untuk `Offset > 0`, query dibungkus `SELECT * FROM (<q>) AS dhub_page ORDER BY (SELECT NULL) OFFSET n ROWS FETCH NEXT m ROWS ONLY`. Probe memastikan JOIN dan `COUNT(*)` ikut dibungkus.
  - Pesan error SQL Server untuk kolom ganda adalah 8156 "The column 'id' was specified **multiple times** for 'dhub_page'" dan untuk kolom tanpa nama 8155 "No column name was specified for column 1". Keduanya tidak cocok dengan string retry, jadi halaman 2 langsung error.
  - `ORDER BY (SELECT NULL)` tidak menjamin urutan stabil, jadi halaman 2 bisa berisi baris yang sudah tampil di halaman 1.
- **Dampak**: "Load more"/halaman berikutnya gagal untuk query JOIN di worksheet. Grid tabel tanpa sort menampilkan baris ganda/hilang antar halaman.
- **Cara reproduksi**: Worksheet: `SELECT * FROM sys.objects o JOIN sys.schemas s ON o.schema_id = s.schema_id` (ada kolom `name` ganda) → klik halaman berikutnya → error 8156.
- **Langkah perbaikan**:
  1. `executor.go:350-353`: tambahkan `strings.Contains(errLower, "specified multiple times")` dan `strings.Contains(errLower, "no column name was specified")` ke kondisi retry.
  2. Grid tabel (`App.tsx:1662`): untuk `effectiveDriver === 'mssql'` dan `sortConfigs` kosong, tambahkan `ORDER BY` kolom PK (`primaryKeys` sudah diketahui di fungsi ini) agar urutan stabil. Karena query mengandung ` ORDER BY `, wrapper tidak dipakai dan offset dilakukan client-side; untuk performa lebih baik, frontend bisa langsung menulis `OFFSET x ROWS FETCH NEXT y ROWS ONLY` seperti `buildTableTabSql` (`App.tsx:802-804`) dan mengirim `offset: 0`.
  3. Jangan bungkus query yang mengandung ` FOR JSON`/` FOR XML`/` FOR BROWSE` (tambahkan ke daftar kata di `executor.go:40`).
- **Test yang harus ditambah** (`internal/driver/executor_test.go`): `TestWrapSelectForPagingMSSQL_ForJsonSkipped`: `SELECT * FROM t FOR JSON PATH`, offset 100 → `ok=false`. Integration: JOIN dengan kolom ganda, offset 100 → tidak error.
- **Kriteria selesai**:
  - [ ] Halaman 2 query JOIN berhasil.
  - [ ] Grid tabel dengan PK tidak menampilkan baris ganda antar halaman.

### MS-09 — Hanya result set pertama yang tampil; hasil `OUTPUT`/`sp_who2`/batch prosedural dibuang
- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**: `internal/driver/executor.go:367-376` (`NextResultSet` hanya untuk `isMySQLFamily`), `:410-441` (cabang non-SELECT memakai `ExecContext`, hasil baris dibuang), `internal/driver/splitter.go:864-889` (`IsQueryReturningRows`). Akar di kode bersama, lihat plan_shared.md.
- **Masalah**: Probe: `IsQueryReturningRows("INSERT INTO t OUTPUT inserted.id VALUES (1)") = false`, `IsQueryReturningRows("sp_who2") = false`. Batch yang diawali `DECLARE`, `IF`, `BEGIN`, `SET NOCOUNT ON` lalu `SELECT` juga dianggap non-query. `EXEC sp_help 'dbo.t'` mengembalikan 6-8 result set, hanya yang pertama ditampilkan.
- **Dampak**: Fitur T-SQL yang sangat umum (`OUTPUT inserted.*`, `sp_help`, `sp_who2`, procedure dengan banyak SELECT) tidak menampilkan hasil.
- **Cara reproduksi**: `EXEC sp_help 'sys.objects'` → hanya satu grid. `INSERT INTO dbo.t1 OUTPUT inserted.id VALUES (5)` → tidak ada grid.
- **Langkah perbaikan**: Selesai otomatis bila MS-01 diterapkan (setiap batch dijalankan dengan `QueryContext` + loop `NextResultSet`). Bila MS-01 ditunda, minimal:
  1. Di `executor.go:367` ubah kondisi menjadi `if isMySQLFamily || dialect == "mssql" || dialect == "sqlserver"`.
  2. Untuk dialek mssql, pakai `QueryContext` untuk semua statement (go-mssqldb mendukungnya untuk DML) dan baca `NextResultSet`. Hitung `RowsAffected` = 0 jika tidak ada kolom (atau lihat MS-26).
- **Test yang harus ditambah**: integration `EXEC sp_help 'sys.objects'` → `len(res.Results) >= 2`; `INSERT ... OUTPUT inserted.id VALUES (5)` → satu result dengan kolom `id` = 5.
- **Kriteria selesai**:
  - [ ] Semua result set procedure tampil sebagai tab hasil terpisah.

### MS-10 — `ApplyChanges` menolak update/delete pada tabel yang punya trigger
- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**: `internal/driver/mssql/mssql.go:925-935` dan `:951-961` (`ApplyChanges`, `if ra != 1 { return error }`). Library: `go-mssqldb@v1.11.2/token.go:1239-1246` (`rowCount` menjumlahkan semua `DONEINPROC` dan `DONE`).
- **Masalah**: go-mssqldb menjumlahkan row count semua statement di respons, termasuk statement di dalam trigger (kalau trigger tidak memakai `SET NOCOUNT ON`). Update satu baris pada tabel dengan audit trigger yang meng-INSERT satu baris ke tabel audit menghasilkan `RowsAffected() == 2`. Kode lalu rollback dengan pesan "row may have changed or been deleted".
- **Dampak**: Tabel dengan trigger audit (umum di aplikasi bisnis) tidak bisa diedit dari grid.
- **Cara reproduksi** (**perlu verifikasi**): `CREATE TABLE dbo.a(id int primary key, v int); CREATE TABLE dbo.a_log(id int); CREATE TRIGGER dbo.trg ON dbo.a AFTER UPDATE AS INSERT dbo.a_log SELECT id FROM inserted;` isi satu baris, edit `v` di grid → error "update affected 2 rows".
- **Langkah perbaikan**:
  1. Ubah statement update/delete agar row count diambil dari `@@ROWCOUNT` statement utama:
     ```go
     stmt := fmt.Sprintf("SET NOCOUNT ON; UPDATE %s SET %s WHERE %s; SELECT CAST(@@ROWCOUNT AS bigint);", prefix, ...)
     var ra int64
     if err := tx.QueryRowContext(ctx, stmt, vals...).Scan(&ra); err != nil { return 0, err }
     ```
     `@@ROWCOUNT` sesudah statement DML mencerminkan statement itu, bukan isi trigger. **perlu verifikasi** di server dengan contoh di atas.
  2. Lakukan hal yang sama untuk `delete` dan (opsional) `insert`.
  3. Catatan: `SET NOCOUNT ON` berlaku untuk sisa sesi koneksi pool; ini tidak masalah karena koneksi di-reset saat kembali ke pool (`sp_reset_connection`).
- **Test yang harus ditambah**: integration `TestMSSQL_ApplyChangesWithTrigger`: skenario di atas → `ApplyChanges` mengembalikan `1, nil` dan `dbo.a_log` berisi 1 baris.
- **Kriteria selesai**:
  - [ ] Edit grid berhasil pada tabel dengan trigger tanpa `SET NOCOUNT ON`.
  - [ ] Update yang benar-benar mengenai 0 baris tetap ditolak.

### MS-11 — `ApplyChanges` tidak mengonversi nilai sesuai tipe kolom (biner, datetime)
- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**: `internal/driver/mssql/mssql.go:861-968` (`ApplyChanges`, nilai `c.Changes[k]` dan `c.PrimaryKey[k]` langsung jadi argumen). `internal/driver/executor.go:160-162` (biner dibaca sebagai string `"0x..."`), `:214` (datetime → 6 digit fraksi).
- **Masalah**: Nilai dari frontend berupa string/float64 JSON. go-mssqldb mengirim Go `string` sebagai `nvarchar`.
  - Kolom `varbinary`/`binary`/`image`: SQL Server melarang konversi implisit `nvarchar` → `varbinary` (error 257). Edit sel biner, atau tabel dengan PK biner, selalu gagal.
  - PK `datetime` dengan nilai `"2024-01-01 10:00:00.123000"` (format dari executor) gagal dikonversi ke `datetime` (error 241, **perlu verifikasi**).
  - Parameter `nvarchar` terhadap kolom `varchar` ber-index memaksa konversi kolom → index scan (lambat di tabel besar).
- **Dampak**: Edit grid gagal untuk tipe biner dan PK datetime; update bisa lambat dan mengunci banyak baris.
- **Cara reproduksi**: Tabel `CREATE TABLE dbo.bin(id int primary key, b varbinary(10))`, isi `(1, 0x01)`, edit `b` jadi `0x02` di grid → error "Implicit conversion from data type nvarchar to varbinary is not allowed".
- **Langkah perbaikan**:
  1. Di awal `ApplyChanges`, ambil tipe kolom sekali: `SELECT c.name, TYPE_NAME(c.user_type_id) FROM sys.columns c WHERE c.object_id = OBJECT_ID(QUOTENAME(@p1)+'.'+QUOTENAME(@p2))`. Simpan di `map[string]string`.
  2. Tambahkan fungsi `convertMSSQLParam(v any, sqlType string) (any, error)`:
     - tipe biner + string berawalan `0x`/`0X` → `hex.DecodeString` → `[]byte`.
     - `uniqueidentifier` → biarkan string (konversi implisit valid).
     - `datetime`/`smalldatetime`/`datetime2`/`date`/`time`/`datetimeoffset` → parse string ke `time.Time` (format `2006-01-02 15:04:05.999999999` dan dengan offset `Z07:00`), lalu kirim sebagai `time.Time` (untuk `datetimeoffset` pakai `mssql.DateTimeOffset(t)`).
     - `varchar`/`char`/`text` → `mssql.VarChar(s)` agar tidak terjadi konversi kolom.
     - `bit` → `bool`; `decimal`/`numeric`/`money` → biarkan string (SQL Server mengonversi tanpa kehilangan presisi). Hindari float64 untuk decimal: jika nilai float64, format dengan `strconv.FormatFloat(f, 'f', -1, 64)` sebagai string.
  3. Pakai `convertMSSQLParam` untuk semua `vals = append(vals, ...)` di cabang insert/update/delete.
- **Test yang harus ditambah**: unit `TestConvertMSSQLParam` dengan tabel input → output: `("0x0A0B","varbinary")` → `[]byte{0x0a,0x0b}`; `("2024-01-01 10:00:00.123","datetime")` → `time.Time` 10:00:00.123; `("abc","varchar")` → `mssql.VarChar("abc")`; `(1.5,"decimal")` → `"1.5"`. Integration: edit `varbinary` berhasil.
- **Kriteria selesai**:
  - [ ] Edit sel `varbinary`, `datetime`, `datetimeoffset`, `uniqueidentifier`, `decimal(38,10)` berhasil dan nilainya identik saat dibaca ulang.
  - Catatan: untuk string > 8000 byte pakai `mssql.VarCharMax`, bukan `mssql.VarChar`.

### MS-12 — Edit `datetimeoffset` membuang offset; `timestamp` (rowversion) dianggap tanggal
- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**: `frontend/src/components/grid/gridFormatters.ts:50-84` (`getColumnInputType`: `upper.includes('TIMESTAMP') || upper.includes('DATETIME')` → `'datetime-local'`), `:141-148` (`normalizeDateCommitValue` menghapus `[+-]HH:MM` di baris 143), `:108-118` (`formatToDateInputValue` memotong fraksi detik).
- **Masalah**: Tipe `DATETIMEOFFSET` mengandung kata `DATETIME`, jadi dianggap `datetime-local`. Saat commit, offset dihapus (`s.replace(/([+-]\d{2}:?\d{2})$/, '')`). Nilai tanpa offset disimpan sebagai `+00:00`. Fraksi detik juga hilang. Di MSSQL, tipe `timestamp` adalah `rowversion` (biner 8 byte, tidak bisa diedit), tetapi tetap diberi editor tanggal karena mengandung `TIMESTAMP`.
- **Dampak**: Mengedit sel `datetimeoffset` `2024-05-01 10:00:00+07:00` menyimpan `2024-05-01 10:00:00+00:00`, yaitu 7 jam bergeser. Data waktu rusak tanpa peringatan.
- **Cara reproduksi**: `CREATE TABLE dbo.tz(id int primary key, t datetimeoffset)`; isi `'2024-05-01 10:00:00 +07:00'`; ubah menit lewat editor grid; baca ulang → offset `+00:00`.
- **Langkah perbaikan**:
  1. `getColumnInputType`: tambahkan parameter opsional `driver?: string`. Bila driver `mssql`/`sqlserver`: `DATETIMEOFFSET` → `'text'`; `TIMESTAMP`/`ROWVERSION` → `'text'` (dan sebaiknya read-only); `DATETIME2` dengan presisi > 0 → `'text'` agar fraksi tidak hilang.
  2. Perbarui semua pemanggil `getColumnInputType` di `DataGrid.tsx` untuk mengirim `driver`.
  3. Tandai kolom `timestamp`/`rowversion` dan kolom computed sebagai tidak bisa diedit di grid (butuh field `isComputed` dari MS-05 langkah 2).
- **Test yang harus ditambah**: unit `getColumnInputType('datetimeoffset', 'mssql') === 'text'`; `getColumnInputType('timestamp', 'mssql') === 'text'`; `getColumnInputType('timestamp', 'postgres') === 'datetime-local'` (tidak berubah).
- **Kriteria selesai**:
  - [ ] Edit `datetimeoffset` mempertahankan offset dan fraksi.

### MS-13 — Index metadata memasukkan kolom `INCLUDE` sebagai kolom kunci
- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**: `internal/driver/mssql/mssql.go:449-486` (`GetTableStructure`, bagian "4. Indexes").
- **Masalah**: Query membaca semua baris `sys.index_columns`, termasuk `is_included_column = 1`, lalu `ORDER BY i.name, ic.key_ordinal`. Kolom included punya `key_ordinal = 0`, jadi justru muncul **sebelum** kolom kunci. `IndexMeta.Columns` lalu berisi `[included..., key...]`. Arah sort (`is_descending_key`) dan filter (`has_filter`, `filter_definition`) diabaikan.
- **Dampak**: Panel struktur menampilkan index yang salah. DDL (`generateMSSQLDDL`), schema diff, dan backup membuat index dengan kolom kunci yang berbeda dari aslinya.
- **Cara reproduksi**: `CREATE INDEX IX_t ON dbo.t(a) INCLUDE (b);` → struktur menampilkan kolom `b, a`; DDL `CREATE INDEX [IX_t] ON [dbo].[t] ([b], [a]);`.
- **Langkah perbaikan**:
  1. Tambahkan kolom `ic.is_included_column, ic.is_descending_key, i.has_filter, i.filter_definition` ke SELECT.
  2. Ubah `ORDER BY` menjadi `ORDER BY i.name, ic.is_included_column, ic.key_ordinal, ic.index_column_id`.
  3. Masukkan kolom included ke field baru `IndexMeta.IncludedColumns []string` (tambah di `internal/driver/driver.go` dengan tag `json:"includedColumns,omitempty"`); kolom kunci ke `Columns`. Simpan arah DESC (mis. `ColumnOrders []string`) dan `Filter string`.
  4. Di `generateMSSQLDDL` tulis `CREATE [UNIQUE] [CLUSTERED|NONCLUSTERED] INDEX [n] ON t ([a] DESC) INCLUDE ([b]) WHERE <filter>;`.
- **Test yang harus ditambah**: `TestGenerateMSSQLDDL_IndexInclude` (unit): `IndexMeta{Name:"IX_t", Columns:["a"], IncludedColumns:["b"], Filter:"([a]>(0))"}` → DDL mengandung `CREATE INDEX [IX_t] ON [dbo].[t] ([a]) INCLUDE ([b]) WHERE ([a]>(0));`. Integration: struktur index contoh di atas → `Columns == ["a"]`, `IncludedColumns == ["b"]`.
- **Kriteria selesai**:
  - [ ] Kolom kunci dan included terpisah di metadata dan DDL.

### MS-14 — DDL tabel dari `generateMSSQLDDL` tidak akurat
- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**: `internal/driver/mssql/mssql.go:572-680` (`generateMSSQLDDL`), `:339-355` (perakitan `fullType` di `GetTableStructure`).
- **Masalah** (masing-masing terverifikasi dari kode):
  - `IDENTITY(1,1)` ditulis tetap (`:581`); seed/increment asli diabaikan.
  - Nama PK dibuat `PK_<table>` (`:599`); nama constraint asli, `CLUSTERED/NONCLUSTERED` hilang.
  - `CheckConstraints`, `Triggers`, `Comment` sudah dibaca (`:488-554`) tetapi tidak ditulis ke DDL.
  - Kolom computed ditulis sebagai kolom biasa dengan tipe hasilnya.
  - `fullType` hanya menangani char/binary/decimal. `datetime2(0)`, `time(3)`, `datetimeoffset(2)`, `float(24)` kehilangan presisi; `varchar(max)` benar.
  - Nama default constraint hilang (default ditulis inline tanpa nama), collation kolom hilang.
- **Dampak**: "Copy DDL", backup native (MS-05), dan schema diff (MS-24) menghasilkan tabel berbeda dari sumber.
- **Cara reproduksi**: `CREATE TABLE dbo.d(id int IDENTITY(100,5) CONSTRAINT PK_custom PRIMARY KEY NONCLUSTERED, t datetime2(0), c AS id*2, CONSTRAINT CK_d CHECK (id > 0));` → lihat DDL di DHub.
- **Langkah perbaikan**:
  1. Ganti query kolom ke `sys.columns` (lebih lengkap dari INFORMATION_SCHEMA):
     ```sql
     SELECT c.column_id, c.name, TYPE_NAME(c.user_type_id) AS type_name, c.max_length, c.precision, c.scale,
            c.is_nullable, c.is_identity, c.is_computed, cc.definition AS computed_def, cc.is_persisted,
            ic.seed_value, ic.increment_value, dc.name AS default_name, dc.definition AS default_def,
            c.collation_name, CAST(ep.value AS nvarchar(max)) AS comment
     FROM sys.columns c
     LEFT JOIN sys.computed_columns cc ON cc.object_id = c.object_id AND cc.column_id = c.column_id
     LEFT JOIN sys.identity_columns ic ON ic.object_id = c.object_id AND ic.column_id = c.column_id
     LEFT JOIN sys.default_constraints dc ON dc.parent_object_id = c.object_id AND dc.parent_column_id = c.column_id
     LEFT JOIN sys.extended_properties ep ON ep.class = 1 AND ep.major_id = c.object_id AND ep.minor_id = c.column_id AND ep.name = 'MS_Description'
     WHERE c.object_id = OBJECT_ID(QUOTENAME(@p1) + '.' + QUOTENAME(@p2))
     ORDER BY c.column_id;
     ```
     Ini sekaligus memperbaiki MS-18. Ingat: `max_length` untuk `nvarchar/nchar` dalam byte (bagi 2), `-1` = `max`.
  2. Fungsi baru `formatMSSQLType(typeName string, maxLen, prec, scale int) string` dengan aturan: `(n)varchar/(n)char/(var)binary` → panjang/`max`; `decimal/numeric` → `(p,s)`; `datetime2/time/datetimeoffset` → `(scale)`; `float` → `(53)` hanya bila `prec != 53`.
  3. Ambil nama PK dan tipe index dari `sys.key_constraints` + `sys.indexes` (`type_desc`). Tambahkan field `PrimaryKeyName`, `PrimaryKeyClustered` di `driver.TableStructure` (atau simpan di `IndexMeta` dengan `IsPrimary`).
  4. Di `generateMSSQLDDL`: tulis `IDENTITY(seed,inc)`, `AS (<def>) [PERSISTED]` untuk computed, `CONSTRAINT [df] DEFAULT <def>`, `COLLATE <c>` bila beda dari default DB (opsional), `CONSTRAINT [ck] CHECK <def>`, lalu setelah `);` tulis `GO` dan trigger (`Statement` sudah berisi `CREATE TRIGGER ...`) dipisah `GO`, serta `EXEC sys.sp_addextendedproperty` untuk komentar.
- **Test yang harus ditambah**: perluas `TestGenerateMSSQLDDL` di `mssql_test.go` dengan kasus: identity seed 100 inc 5 → `IDENTITY(100,5)`; computed `c AS ([id]*(2))`; check `CONSTRAINT [CK_d] CHECK ([id]>(0))`; PK nonclustered bernama `PK_custom` → `CONSTRAINT [PK_custom] PRIMARY KEY NONCLUSTERED ([id])`. Unit `TestFormatMSSQLType`: `("datetime2",8,27,0)` → `datetime2(0)`; `("nvarchar",-1,0,0)` → `nvarchar(max)`; `("nvarchar",20,0,0)` → `nvarchar(10)`.
- **Kriteria selesai**:
  - [ ] DDL tabel contoh bisa dijalankan di DB kosong dan `sp_help` hasilnya sama dengan sumber.

### MS-15 — Create/Alter Table MSSQL mengabaikan sebagian input user
- **Kategori / Prio / Effort**: BUG / P1 / L
- **Lokasi**: `frontend/src/components/modals/CreateTableModal.tsx:1679-1736` (`generateCreateTableSql`, cabang mssql) dan `:1173-1231` (`generateAlterSql`, cabang mssql).
- **Masalah**:
  - CREATE: `checkConstraints`, `foreignKeys`, `triggers`, `tableComment` tidak dipakai sama sekali di cabang mssql, padahal UI menyediakan tab FK (dengan "Reference Schema" untuk mssql, `:4386`) dan trigger. Cabang oracle saja sudah menulis CHECK.
  - CREATE: default selain angka/`CURRENT_TIMESTAMP`/`NULL` dibungkus kutip (`:1703-1704`), jadi `GETDATE()`, `NEWID()`, `SYSUTCDATETIME()` menjadi string `'GETDATE()'`.
  - ALTER: perubahan default tidak menghasilkan statement apa pun (hanya `typeChanged || nullChanged`, `:1206-1211`). FK/CHECK/trigger/komentar/PK juga tidak. Index yang dihapus tidak di-DROP.
  - ALTER: `DROP COLUMN` gagal bila kolom punya default constraint, CHECK, atau index (SQL Server mewajibkan constraint di-drop dulu). `ALTER COLUMN` gagal untuk kolom yang punya default/index.
  - Script ALTER tidak dibungkus transaksi, jadi kegagalan di tengah meninggalkan tabel setengah berubah.
- **Dampak**: User mengira FK/CHECK/trigger sudah dibuat, padahal tidak. Default fungsi menghasilkan data salah. Mengubah default diam-diam tidak terjadi.
- **Cara reproduksi**: Create table baru, tambah kolom `created_at datetime2` default `GETDATE()`, tambah FK ke tabel lain → preview SQL tidak berisi FK dan berisi `DEFAULT 'GETDATE()'`.
- **Langkah perbaikan**:
  1. CREATE: deteksi default ekspresi: jika cocok `/^[A-Za-z_][\w.]*\s*\(.*\)$/` (pemanggilan fungsi) atau diawali `(` → tulis apa adanya. Tambahkan daftar khusus T-SQL: `GETDATE()`, `GETUTCDATE()`, `SYSDATETIME()`, `SYSUTCDATETIME()`, `SYSDATETIMEOFFSET()`, `NEWID()`, `NEWSEQUENTIALID()`, `CURRENT_TIMESTAMP`. String biasa ditulis `N'...'`.
  2. CREATE: tambahkan `CONSTRAINT [ck] CHECK (expr)` dan `CONSTRAINT [fk] FOREIGN KEY (...) REFERENCES [refSchema].[refTable] (...) [ON DELETE ...] [ON UPDATE ...]` ke `lines`, seperti cabang postgres. Tambahkan `generateTriggerDDL` untuk tiap trigger, dipisah baris `GO` (karena `CREATE TRIGGER` harus statement pertama di batch; ini juga bergantung pada MS-01). Komentar tabel/kolom: `EXEC sys.sp_addextendedproperty @name=N'MS_Description', @value=N'...', @level0type=N'SCHEMA', @level0name=N'dbo', @level1type=N'TABLE', @level1name=N't';`.
  3. ALTER: untuk perubahan default, drop default constraint lama lalu tambah baru:
     ```sql
     DECLARE @df sysname = (SELECT name FROM sys.default_constraints WHERE parent_object_id = OBJECT_ID(N'[dbo].[t]') AND parent_column_id = COLUMNPROPERTY(OBJECT_ID(N'[dbo].[t]'), N'col', 'ColumnId'));
     IF @df IS NOT NULL EXEC(N'ALTER TABLE [dbo].[t] DROP CONSTRAINT ' + QUOTENAME(@df));
     ALTER TABLE [dbo].[t] ADD CONSTRAINT [DF_t_col] DEFAULT (GETDATE()) FOR [col];
     ```
     Pakai pola yang sama sebelum `DROP COLUMN`.
  4. ALTER: tambahkan DROP/ADD untuk index, CHECK, FK, trigger yang berubah (bandingkan dengan `original*`), `DROP INDEX [n] ON [s].[t]`.
  5. Bungkus hasil ALTER mssql dengan `SET XACT_ABORT ON; BEGIN TRANSACTION; ... COMMIT TRANSACTION;` (setelah MS-01 selesai, karena `DECLARE @df` butuh satu batch).
  6. Semua identifier lewat `quoteSqlIdentifier('mssql', ...)` (MS-03).
- **Test yang harus ditambah**: unit test `generateCreateTableSql({driver:'mssql', ...})` dengan FK + CHECK + default `GETDATE()` → mengandung `FOREIGN KEY`, `CHECK (`, `DEFAULT GETDATE()`. `generateAlterSql` dengan default berubah dari `0` ke `1` → mengandung `DROP CONSTRAINT` dan `ADD CONSTRAINT ... DEFAULT 1 FOR [col]`.
- **Kriteria selesai**:
  - [ ] Semua isian tab FK/CHECK/trigger/komentar tercermin di preview SQL MSSQL.
  - [ ] Drop kolom yang punya default berhasil.

### MS-16 — Named instance dan host IPv6 merusak DSN
- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**: `internal/manager/session_manager.go:497-500` (`Host: fmt.Sprintf("%s:%d", host, port)`), `internal/driver/mssql/mssql.go:96-99` (`dbFor` mem-parse ulang DSN).
- **Masalah**: Diuji dengan program Go kecil:
  ```
  "srv\SQLEXPRESS" -> sqlserver://srv%5CSQLEXPRESS:1433  url.Parse error: invalid URL escape "%5C"
  "::1"            -> sqlserver://::1:1433  (tanpa bracket; net.SplitHostPort di go-mssqldb gagal)
  ```
  go-mssqldb mendukung instance lewat path URL (`sqlserver://host/SQLEXPRESS`, `msdsn/conn_str.go:914-918`) dan memakai SQL Browser (UDP 1434) bila port tidak diberikan.
- **Dampak**: Tidak bisa terhubung ke SQL Server Express/named instance (sangat umum di Windows) atau ke alamat IPv6.
- **Cara reproduksi**: Host `localhost\SQLEXPRESS` → error "unable to parse connection string: invalid URL format".
- **Langkah perbaikan**:
  1. Pisahkan instance: `if i := strings.IndexByte(host, '\\'); i >= 0 { instance = host[i+1:]; host = host[:i] }`.
  2. Bangun host dengan `net.JoinHostPort(host, strconv.Itoa(port))`. Bila `instance != ""` dan user tidak mengisi port secara eksplisit, jangan sertakan port: `u.Host = host` (IPv6 tetap dibungkus `[...]`), `u.Path = "/" + instance`.
  3. Untuk koneksi via SSH tunnel, instance tidak bisa di-resolve lewat SQL Browser; tampilkan error jelas "Named instance via SSH butuh port eksplisit".
  4. Ekstrak logika ke fungsi `buildMSSQLDSN(cfg, host, port) (string, error)` agar bisa dites (dipakai juga di MS-04).
- **Test yang harus ditambah**: `TestBuildMSSQLDSN`: host `srv\SQLEXPRESS`, port 0 → `sqlserver://srv/SQLEXPRESS?...`; host `::1`, port 1433 → host `[::1]:1433`; host `db.local`, port 1500 → `db.local:1500`. Semua hasil harus lolos `msdsn.Parse` (import `github.com/microsoft/go-mssqldb/msdsn`).
- **Kriteria selesai**:
  - [ ] Ketiga test lulus dan koneksi ke SQL Express berhasil (verifikasi manual di Windows).

### MS-17 — Backup/restore lewat `sqlcmd` salah perilaku
- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**: `internal/services/schema_backup_service.go:992-1032` (backup), `:1433-1490` (restore).
- **Masalah**:
  - `BACKUP DATABASE ... TO DISK = N'<filePath>'` dijalankan **oleh server**, jadi path adalah path di mesin server, bukan di komputer user. Untuk server remote atau container, file tidak muncul di lokal atau gagal karena folder tidak ada.
  - `-C` (trust server certificate) selalu dipasang dan TLS dari pengaturan koneksi (`SSLMode`, CA) diabaikan.
  - `-S host,port` memakai `conn.Host` asli. Bila koneksi memakai SSH tunnel, sqlcmd tidak lewat tunnel.
  - Restore `.sql` memakai `sqlcmd -i` tanpa `-b`, jadi error di tengah script tidak membuat exit code non-zero dan DHub melaporkan sukses.
  - `RESTORE DATABASE ... WITH REPLACE` gagal bila ada koneksi aktif ke DB itu, termasuk pool DHub sendiri (`MSSQLDriver.pools`, `mssql.go:73-123`). Tidak ada opsi `SINGLE_USER`.
- **Dampak**: User mendapat backup di tempat yang tidak diharapkan atau restore yang dilaporkan sukses padahal gagal sebagian.
- **Cara reproduksi**: Koneksi ke SQL Server di docker, backup `.bak` ke `/home/user/x.bak` → error "Operating system error 3 (path not found)" atau file berada di container.
- **Langkah perbaikan**:
  1. UI backup `.bak`: ubah label menjadi "Path di server" dan tampilkan default `SERVERPROPERTY('InstanceDefaultBackupPath')`. Jangan cek keberadaan file lokal setelah selesai.
  2. Tambahkan `-b` pada semua pemanggilan sqlcmd dengan `-i`/`-Q`.
  3. Petakan TLS: `-N` (encrypt) bila `SSLMode` bukan disable; `-C` hanya bila mode `require/required/prefer/preferred`.
  4. Bila `conn.SSHEnabled`, buka tunnel (pakai sesi yang ada dari `SessionManager`) dan pakai `127.0.0.1,<localPort>`; atau tolak dengan pesan jelas.
  5. Sebelum restore `.bak`: tutup pool DHub untuk DB target (tambahkan method `ClosePool(database string)` di `MSSQLDriver`), lalu opsional `ALTER DATABASE [db] SET SINGLE_USER WITH ROLLBACK IMMEDIATE` (dengan konfirmasi) dan `SET MULTI_USER` setelahnya.
- **Test yang harus ditambah**: unit test untuk builder argumen sqlcmd (ekstrak ke fungsi `buildSqlcmdArgs(conn, mode, file) []string`): SSL `verify-full` → berisi `-N` dan tidak berisi `-C`; restore `.sql` → berisi `-b`.
- **Kriteria selesai**:
  - [ ] Restore `.sql` yang berisi error dilaporkan gagal.
  - [ ] Label UI menjelaskan bahwa `.bak` ditulis di server.

### MS-18 — Komentar kolom salah sambung
- **Kategori / Prio / Effort**: BUG / P2 / S
- **Lokasi**: `internal/driver/mssql/mssql.go:315-319` (`GetTableStructure`, join `sys.extended_properties`).
- **Masalah**: `ep.minor_id = c.ORDINAL_POSITION`. `minor_id` adalah `column_id`, sedangkan `ORDINAL_POSITION` di INFORMATION_SCHEMA adalah urutan tanpa celah. Setelah kolom di tengah di-drop, keduanya berbeda. Tidak ada filter `ep.class = 1`, jadi extended property kelas lain dengan `major_id` sama (mis. class 7 = index, `minor_id` = `index_id`) ikut tersambung dan menggandakan baris kolom.
- **Dampak**: Komentar muncul di kolom yang salah; kolom bisa tampil dua kali di struktur dan DDL.
- **Cara reproduksi**: `CREATE TABLE dbo.c(a int, b int, c int); ALTER TABLE dbo.c DROP COLUMN b; EXEC sp_addextendedproperty 'MS_Description','komentar c','SCHEMA','dbo','TABLE','c','COLUMN','c';` → di DHub komentar tidak muncul di `c` (column_id 3, ordinal 2).
- **Langkah perbaikan**: Selesai bila MS-14 langkah 1 diterapkan. Perbaikan minimal: ganti join menjadi `ep.class = 1 AND ep.major_id = OBJECT_ID(...) AND ep.minor_id = COLUMNPROPERTY(OBJECT_ID(...), c.COLUMN_NAME, 'ColumnId')`.
- **Test yang harus ditambah**: integration skenario di atas → `Columns[1].Name == "c"` dan `Comment == "komentar c"`, `len(Columns) == 2`.
- **Kriteria selesai**: [ ] Komentar tampil di kolom yang benar setelah drop kolom.

### MS-19 — `verify-ca` gagal lewat SSH dan sama dengan `verify-full`
- **Kategori / Prio / Effort**: BUG / P2 / S
- **Lokasi**: `internal/manager/session_manager.go:514-528`.
- **Masalah**: Dengan `trustservercertificate=false`, go-mssqldb selalu memverifikasi hostname (`msdsn/conn_str.go:351+`). Jadi `verify-ca` berperilaku seperti `verify-full`. `hostNameInCertificate` hanya diset untuk `verify-full` + SSH (`:526-528`). Untuk `verify-ca` + SSH, hostname yang dicek adalah `127.0.0.1` sehingga selalu gagal.
- **Dampak**: User yang memilih `verify-ca` lewat bastion SSH tidak bisa terhubung.
- **Langkah perbaikan**:
  1. Untuk `verify-ca` dan `verify-full`, bila `cfg.SSHEnabled`, selalu set `hostNameInCertificate = cfg.Host` (host asli).
  2. Ubah label `verify-ca` untuk MSSQL di `ConnectionDialog.tsx:1396` menjadi "verify (CA + hostname)" dan hilangkan opsi duplikat, atau implementasikan verifikasi CA saja dengan `tls.Config.VerifyPeerCertificate` lewat `mssql.NewConnectorConfig` (lebih rumit; tidak wajib).
- **Test yang harus ditambah**: `TestBuildMSSQLDSN_VerifyCAWithSSH`: `SSLMode=verify-ca`, `SSHEnabled=true`, `Host=db.example.com` → DSN berisi `hostnameincertificate=db.example.com`.
- **Kriteria selesai**: [ ] Test lulus.

### MS-20 — `driverCapabilities` untuk MSSQL salah
- **Kategori / Prio / Effort**: BUG / P2 / S
- **Lokasi**: `frontend/src/utils/driverCapabilities.ts:211-218` (`mssql`), `:340-345` (`getDriverCapabilities`), dipakai di `DatabaseExplorer.tsx:3670,3808` (sequence), `SqlWorksheet.tsx:2280` (savepoint), `SchemaFilterModal.tsx:19`, `RightSidebar.tsx:77`, `ConsoleList.tsx:259` (system DB).
- **Masalah**: `mssql` mewarisi `DEFAULT_RELATIONAL` dengan `supportsSequences: false` (padahal `ListObjects` mengembalikan sequence, `mssql.go:262-284`, dan `ServerInfo` melaporkan `SupportsSequences`), `supportsSavepoints: false` (padahal `QueryService.Savepoint` mendukung `SAVE TRANSACTION`, `query_service.go:434`), `supportsIdentityColumns: false`, `systemDatabases: []`, `systemSchemas: []`. `getDriverCapabilities('sqlserver')` jatuh ke default (quote `"`, port 5432).
- **Dampak**: Sequence MSSQL tidak pernah tampil di explorer. Tombol savepoint tersembunyi. `master/model/msdb/tempdb` tidak ditandai sebagai system DB.
- **Langkah perbaikan**:
  1. Di objek `mssql` tambahkan: `supportsSequences: true`, `supportsSavepoints: true`, `supportsIdentityColumns: true`, `systemDatabases: ['master', 'model', 'msdb', 'tempdb']`, `systemSchemas: ['sys', 'INFORMATION_SCHEMA', 'guest']`.
  2. Di `getDriverCapabilities` tambahkan `if (key === 'sqlserver') return CAPABILITY_MAP.mssql;`.
  3. Periksa bahwa `RollbackToSavepoint` di UI memakai nama yang sama (`ROLLBACK TRANSACTION [name]`, `query_service.go:462`).
- **Test yang harus ditambah**: unit `getDriverCapabilities('sqlserver').identifierQuote === '[]'`, `getDriverCapabilities('mssql').supportsSequences === true`.
- **Kriteria selesai**: [ ] Sequence MSSQL tampil di explorer; tombol savepoint muncul saat transaksi manual aktif.

### MS-21 — Error metadata ditelan
- **Kategori / Prio / Effort**: BUG / P2 / S
- **Lokasi**: `internal/driver/mssql/mssql.go:166-172` (`ListDatabases`), `:190-196` (`ListSchemas`), `:237-242`, `:250-260`, `:271-282` (`ListObjects`), `:334-336` (`continue` saat scan error), `:395`, `:425`, `:467`, `:496`, `:521`, `:545-554`, `:558-563` (`GetTableStructure`: semua sub-query `if err == nil {...}`, `_ = db.QueryRowContext(...)`).
- **Masalah**: Tidak ada `rows.Err()` setelah loop. Scan error dilewati diam-diam. Kegagalan query PK/FK/index (mis. izin `VIEW DEFINITION` tidak ada, timeout, ctx dibatalkan) menghasilkan struktur tanpa PK. Tabel yang tidak ada menghasilkan struktur kosong tanpa error.
- **Dampak**: Tanpa PK, grid tidak bisa mengedit atau, lebih buruk, fallback ke WHERE semua kolom di frontend (`gridFormatters.ts:503-516`). User tidak tahu ada masalah izin.
- **Langkah perbaikan**:
  1. Setelah setiap loop `for rows.Next()` tambahkan `if err := rows.Err(); err != nil { return nil, err }`.
  2. Kembalikan error scan, jangan `continue`.
  3. Di `GetTableStructure`, kembalikan error untuk query kolom dan PK. Untuk query opsional (trigger, komentar) boleh dilewati tetapi catat di field baru `TableStructure.Warnings []string`.
  4. Bila `len(structure.Columns) == 0` setelah query kolom, kembalikan `fmt.Errorf("table %s.%s not found or not accessible", schema, table)`.
- **Test yang harus ditambah**: integration `GetTableStructure(ctx, "master", "dbo", "tidak_ada")` → error. Integration dengan ctx yang sudah dibatalkan → error, bukan struktur kosong.
- **Kriteria selesai**: [ ] Tidak ada lagi pola `if err == nil {` / `_ = db.QueryRowContext` untuk query wajib.

### MS-22 — Literal SQL untuk MSSQL salah (boolean, tanpa `N'...'`)
- **Kategori / Prio / Effort**: BUG / P2 / S
- **Lokasi**: `frontend/src/components/grid/gridFormatters.ts:20-48` (`formatSqlLiteral`: boolean → `TRUE/FALSE`, string → `'...'`), pemakaian di `:481-516` (`buildUpdateSql`), `:699`, `:744`, `:765-794`, `:920` (copy as INSERT/UPDATE). `internal/driver/mssql/mssql.go:797-812` (`formatSQLVal` untuk `GenerateDMLPreview`).
- **Masalah**: `TRUE`/`FALSE` tanpa kutip bukan literal T-SQL (dianggap nama kolom). Kolom `bit` dikecualikan dari jalur numerik (`rawType.includes('bit')`). String tanpa `N` merusak karakter Unicode di kolom `nvarchar` pada collation non-UTF8. Biner `"0x.."` dikutip menjadi string.
- **Dampak**: SQL yang disalin dari grid atau preview DML gagal dijalankan atau menyimpan `?` untuk teks non-Latin.
- **Langkah perbaikan**:
  1. `formatSqlLiteral`: jika driver `mssql`/`sqlserver`: boolean → `1`/`0`; tipe mengandung `binary`/`image` dan nilai cocok `/^0x[0-9a-f]*$/i` → tanpa kutip; string lain → `N'...'`.
  2. Pastikan semua pemanggil meneruskan `driver` (saat ini `buildUpdateSql` memanggil `formatSqlLiteral(newVal, colDataType)` tanpa driver, `:481`).
  3. `mssql.go:797-812` (`formatSQLVal`): string → `"N'" + ... + "'"`; `[]byte` → `"0x" + hex`; `time.Time` → `'2006-01-02T15:04:05.9999999'`.
- **Test yang harus ditambah**: unit frontend `formatSqlLiteral(true,'bit','mssql') === '1'`; `formatSqlLiteral('日本','nvarchar','mssql') === "N'日本'"`. Perbarui `TestGenerateDMLPreview` (`mssql_test.go:78-129`) agar mengharapkan `N'Alice'`.
- **Kriteria selesai**: [ ] Copy-as-SQL dari grid MSSQL bisa dijalankan apa adanya.

### MS-23 — User Manager MSSQL tidak atomik dan salah database
- **Kategori / Prio / Effort**: BUG / P2 / M
- **Lokasi**: `frontend/src/components/users/UserManager.tsx:327-349` (list), `:633-654` (create), `:978-980` (ganti password), `:1032-1040` (drop).
- **Masalah**:
  - Create mengirim `CREATE LOGIN ...; CREATE USER ...; ALTER ROLE ...` tanpa transaksi. Bila `CREATE USER` gagal, login sudah terlanjur dibuat.
  - `CREATE USER` dan `ALTER ROLE db_datareader` dijalankan di `connection.databaseName` (default `master`). Preset "readonly" memberi akses baca ke `master`, bukan ke DB aplikasi.
  - Password ditulis `'...'` tanpa `N`.
  - List memuat login Windows (`type IN ('U','G')`), tetapi "ganti password" memakai `ALTER LOGIN ... WITH PASSWORD` yang hanya valid untuk SQL login.
  - Drop: `DROP USER` hanya di DB koneksi, lalu `DROP LOGIN`; user di DB lain menjadi yatim (orphaned). `DROP LOGIN` gagal bila login sedang punya sesi.
- **Langkah perbaikan**:
  1. Tambahkan pilihan "Database target" di modal create (dropdown dari `ListDatabases`). Bangun SQL:
     ```sql
     SET XACT_ABORT ON; BEGIN TRAN;
     CREATE LOGIN [u] WITH PASSWORD = N'p', CHECK_POLICY = ON;
     EXEC(N'USE [db]; CREATE USER [u] FOR LOGIN [u]; ALTER ROLE [db_datareader] ADD MEMBER [u];');
     COMMIT;
     ```
     (butuh MS-01 agar satu batch; atau jalankan per langkah dan lakukan kompensasi `DROP LOGIN` bila langkah berikut gagal).
  2. Sembunyikan tombol ganti password untuk `type_desc` `WINDOWS_LOGIN`/`WINDOWS_GROUP`.
  3. Drop: tampilkan daftar DB tempat login dipetakan (`sys.database_principals.sid` di tiap DB via `sp_MSforeachdb` tidak dianjurkan; cukup query per DB online) dan beri opsi drop user di semua DB tersebut. Tampilkan sesi aktif (`sys.dm_exec_sessions WHERE login_name = ...`) sebelum drop.
  4. Semua identifier/literal lewat helper dari MS-03.
- **Test yang harus ditambah**: unit test builder SQL create (ekstrak ke fungsi murni `buildMssqlCreateUserSql(user, pass, db, preset)`): password `a'b` → `N'a''b'`; preset readonly → berisi `USE [db]` dan `db_datareader`.
- **Kriteria selesai**: [ ] Gagal di tengah tidak meninggalkan login tanpa user. [ ] Preset readonly memberi akses ke DB yang dipilih.

### MS-24 — Schema diff ke MSSQL menghasilkan ALTER yang gagal
- **Kategori / Prio / Effort**: BUG / P2 / M
- **Lokasi**: `internal/services/schema_diff_service.go:387-388` (ADD kolom MSSQL, `defClause` hanya diisi untuk postgres di `:382-386`), `:964-965` (`buildModifyColumnSQL` mssql).
- **Masalah**: `ALTER TABLE t ADD [c] int NOT NULL` tanpa default gagal pada tabel berisi data. `ALTER COLUMN` tidak menangani default constraint, index yang bergantung, atau perubahan default.
- **Langkah perbaikan**:
  1. Untuk `mssql`, isi `defClause` dari `sc.DefaultValue` (nilai dari `sys.default_constraints.definition` sudah berupa ekspresi ber-kurung, aman ditulis apa adanya).
  2. Bila `NOT NULL` dan tidak ada default, tulis komentar peringatan `-- WARNING: kolom NOT NULL tanpa default akan gagal bila tabel berisi data` atau tambahkan `DEFAULT` sementara + `WITH VALUES`.
  3. `buildModifyColumnSQL` mssql: bila default berbeda, pakai pola drop/add default constraint dari MS-15 langkah 3.
- **Test yang harus ditambah**: `TestBuildModifyColumnSQL_MSSQLDefaultChange` di `backup_tools_test.go` (sudah ada test mssql di `:254`): default `((0))` → `((1))` → hasil mengandung `DROP CONSTRAINT` dan `DEFAULT ((1)) FOR [c]`.
- **Kriteria selesai**: [ ] Migration SQL dari diff bisa dijalankan pada tabel berisi data.

### MS-25 — `GO n` dijalankan sekali saja
- **Kategori / Prio / Effort**: BUG / P2 / S
- **Lokasi**: `internal/driver/splitter.go:169-205` (`parseMSSQLGoLine` membaca angka lalu membuangnya), `:329-340`.
- **Masalah**: Probe: `"SELECT 1\nGO 3\nSELECT 2"` → `["SELECT 1", "SELECT 2"]`. SSMS/sqlcmd menjalankan batch sebelumnya 3 kali.
- **Langkah perbaikan**: Bagian dari MS-01 (`MSSQLBatch.Repeat`). Di executor, ulangi batch `Repeat` kali. Batasi maksimum (mis. 10.000) untuk mencegah salah ketik.
- **Test yang harus ditambah**: `TestSplitMSSQLBatches_GoCount`: `"INSERT t VALUES (1)\nGO 3"` → `Repeat == 3`.
- **Kriteria selesai**: [ ] `INSERT ... GO 3` menambah 3 baris.

### MS-26 — Pesan `PRINT`/`RAISERROR` tidak ditampilkan
- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Lokasi**: `internal/driver/executor.go:334-441` (tidak ada penangkapan pesan). Library mendukung `github.com/golang-sql/sqlexp` (`go.mod:10`).
- **Masalah**: Output `PRINT 'x'`, `RAISERROR('x',0,1)`, `SET STATISTICS IO ON`, dan "(n rows affected)" per statement tidak sampai ke user. SSMS menampilkannya di tab "Messages".
- **Langkah perbaikan**:
  1. Di eksekusi batch MSSQL (MS-01), pakai `sqlexp.ReturnMessage`:
     ```go
     retmsg := &sqlexp.ReturnMessage{}
     rows, err := conn.QueryContext(ctx, batch, retmsg)
     for active := true; active; {
         switch m := retmsg.Message(ctx).(type) {
         case sqlexp.MsgNotice: messages = append(messages, m.Message.String())
         case sqlexp.MsgRowsAffected: // tambahkan ke RowsAffected
         case sqlexp.MsgNext: // scan result set dari rows
         case sqlexp.MsgNextResultSet: active = rows.NextResultSet()
         case sqlexp.MsgError: lastErr = m.Error
         }
     }
     ```
     Contoh lengkap ada di `go-mssqldb@v1.11.2/messages_example_test.go`.
  2. Simpan pesan di `StatementResult.Warnings` (field sudah ada) atau field baru `Messages`.
  3. Frontend: tampilkan tab "Messages" bila ada pesan.
- **Test yang harus ditambah**: integration `PRINT 'halo'; SELECT 1;` → Messages berisi `halo`, satu result set.
- **Kriteria selesai**: [ ] `PRINT` tampil di UI.

### MS-27 — Opsi koneksi MSSQL yang belum ada
- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Lokasi**: `internal/manager/session_manager.go:485-535`, `frontend/src/components/modals/ConnectionDialog.tsx`.
- **Masalah**: Tidak ada pilihan jenis autentikasi. go-mssqldb sudah mendukung: Windows integrated (SSPI di Windows, `auth_windows.go`; NTLM dengan `DOMAIN\user` di Linux/macOS, `auth_unix.go`), Kerberos (`integratedauth/krb5`), dan Azure AD (paket `azuread`, driver name `azuresql`). Saat ini, username kosong di Windows diam-diam memakai SSPI, tanpa penjelasan di UI. Tidak ada `app name` (sesi DHub tampil sebagai "go-mssqldb" di Activity Monitor server), `dial timeout`, `MultiSubnetFailover`, `packet size`.
- **Langkah perbaikan**:
  1. Tambahkan field `AuthMethod` (`sql`, `windows`, `azure-ad-password`, `azure-ad-interactive`, `azure-ad-default`) di `store.ConnectionConfig` dan dropdown di ConnectionDialog bila driver mssql.
  2. `windows`: jangan set `u.User` (SSPI) atau kirim `DOMAIN\user` + password (NTLM).
  3. Azure AD: import `github.com/microsoft/go-mssqldb/azuread`, buka dengan `sql.Open(azuread.DriverName, dsn)` dan param `fedauth=ActiveDirectoryPassword|ActiveDirectoryInteractive|ActiveDirectoryDefault`. `openPool` perlu menerima nama driver.
  4. Selalu set `q.Set("app name", "DHub")` dan `q.Set("dial timeout", "15")`.
  5. Named instance: lihat MS-16.
- **Test yang harus ditambah**: `TestBuildMSSQLDSN_AppName` → DSN berisi `app+name=DHub`.
- **Kriteria selesai**: [ ] User Windows bisa memilih Windows Authentication secara eksplisit. [ ] Sesi DHub terlihat dengan nama "DHub" di `sys.dm_exec_sessions.program_name`.

### MS-28 — Execution plan grafis / actual plan
- **Kategori / Prio / Effort**: FITUR / P2 / L
- **Lokasi**: `internal/driver/mssql/mssql.go:706-721` (EXPLAIN → `SHOWPLAN_XML`), `SqlWorksheet.tsx:1867` (tombol Explain/Analyze).
- **Masalah**: Hanya estimated plan dan tampil sebagai sel XML mentah. "Analyze" untuk MSSQL memakai jalur yang sama dengan Explain (tidak ada actual plan).
- **Langkah perbaikan**:
  1. Setelah MS-02, tambahkan prefiks `EXPLAIN ANALYZE ` di backend MSSQL: `SET STATISTICS XML ON`, jalankan query (hanya untuk SELECT, seperti pembatasan postgres di `SqlWorksheet.tsx:1850-1862`), ambil result set terakhir yang berkolom `Microsoft SQL Server 2005 XML Showplan`, lalu `SET STATISTICS XML OFF` di `defer`.
  2. Frontend: parser XML showplan sederhana (operator `RelOp` → pohon dengan `PhysicalOp`, `EstimateRows`, `ActualRows`, `EstimatedTotalSubtreeCost`) dan render dengan komponen plan yang sudah dipakai postgres bila ada.
- **Kriteria selesai**: [ ] Explain MSSQL menampilkan pohon operator, bukan XML mentah.

### MS-29 — Activity Monitor MSSQL kurang informasi
- **Kategori / Prio / Effort**: FITUR / P2 / S
- **Lokasi**: `frontend/src/components/monitor/ActivityMonitor.tsx:99-100` (query), `:294-295` (`KILL ${proc.id}`).
- **Masalah**: Hanya `sys.dm_exec_requests` (sesi yang sedang menjalankan request). Sesi idle yang memegang transaksi terbuka (penyebab blocking paling umum) tidak tampil. `blocking_session_id`, `wait_type`, `open_transaction_count` tidak ditampilkan. `KILL ${proc.id}` tidak memvalidasi bahwa id adalah bilangan bulat.
- **Langkah perbaikan**:
  1. Query baru berbasis `sys.dm_exec_sessions s LEFT JOIN sys.dm_exec_requests r` dengan `WHERE s.is_user_process = 1 AND s.session_id <> @@SPID`, kolom `s.session_id, s.login_name, s.host_name, s.program_name, DB_NAME(s.database_id), r.command, r.wait_type, r.blocking_session_id, s.open_transaction_count, r.total_elapsed_time/1000, s.status, t.text`.
  2. `KILL`: `const id = Number(proc.id); if (!Number.isInteger(id) || id <= 50) return alertError(...)` (session id ≤ 50 umumnya sistem).
- **Kriteria selesai**: [ ] Sesi idle dengan transaksi terbuka dan rantai blocking terlihat.

### MS-30 — Drop database tidak menangani koneksi aktif
- **Kategori / Prio / Effort**: FITUR / P2 / S
- **Lokasi**: `frontend/src/components/layout/DatabaseExplorer.tsx:2258-2266` (`DROP DATABASE [x]`), `internal/driver/mssql/mssql.go:73-123` (pool per database tetap terbuka).
- **Masalah**: SQL Server menolak `DROP DATABASE` bila ada koneksi ke DB itu ("Cannot drop database because it is currently in use"). Pool DHub sendiri (`m.pools[db]`, tab yang di-pin) biasanya masih terbuka.
- **Langkah perbaikan**:
  1. Tambahkan method `ClosePool(database string)` di `MSSQLDriver` yang menutup pool dan sesi tab untuk database tersebut; panggil dari service sebelum drop.
  2. Tambahkan checkbox "Close existing connections" yang mengirim `ALTER DATABASE [x] SET SINGLE_USER WITH ROLLBACK IMMEDIATE; DROP DATABASE [x];` (dijalankan dari `master`).
- **Kriteria selesai**: [ ] Drop DB yang baru saja dibuka di DHub berhasil.

### MS-31 — Hasil `FOR JSON`/`FOR XML` terpecah ke banyak baris
- **Kategori / Prio / Effort**: FITUR / P2 / S
- **Lokasi**: `internal/driver/executor.go:457-520` (`scanRowsResultSet`).
- **Masalah**: SQL Server mengirim hasil `FOR JSON`/`FOR XML` (tanpa `TYPE`) sebagai beberapa baris ~2033 karakter dalam satu kolom bernama `JSON_F52E2B61-18A1-11d1-B105-00805F49916B` atau `XML_F52E2B61-...`. Grid menampilkan potongan JSON yang tidak valid.
- **Langkah perbaikan**: Di jalur MSSQL, jika result set punya tepat satu kolom dan namanya berawalan `JSON_F52E2B61-` atau `XML_F52E2B61-`, gabungkan semua baris menjadi satu string dan beri nama kolom `JSON`/`XML`.
- **Test yang harus ditambah**: unit untuk fungsi penggabung baru `mergeForJSONRows(cols, rows)`: 3 baris `["{\"a\":", "1", "}"]` → 1 baris `{"a":1}`.
- **Kriteria selesai**: [ ] `SELECT * FROM sys.objects FOR JSON PATH` menampilkan satu sel JSON valid.

### MS-32 — Insert baris via grid ke kolom IDENTITY/rowversion/computed
- **Kategori / Prio / Effort**: BUG / P2 / S
- **Lokasi**: `internal/driver/mssql/mssql.go:874-898` (`ApplyChanges`, cabang insert).
- **Masalah**: Semua key di `c.Changes` menjadi kolom INSERT. Bila frontend mengirim nilai (termasuk `null` atau string kosong) untuk kolom IDENTITY, rowversion, atau computed, SQL Server menolak (error 544/273/271). **perlu verifikasi**: periksa payload `RowChange` dari `DataGrid.tsx` saat menambah baris baru di tabel dengan kolom `id int IDENTITY`.
- **Langkah perbaikan**:
  1. Dengan peta tipe kolom dari MS-11 langkah 1 (tambahkan `is_identity`, `is_computed`), buang kolom computed/rowversion dari INSERT.
  2. Untuk IDENTITY: bila nilai `nil`/kosong, buang kolom; bila diisi, bungkus `SET IDENTITY_INSERT [s].[t] ON; INSERT ...; SET IDENTITY_INSERT [s].[t] OFF;` dalam transaksi yang sama.
- **Test yang harus ditambah**: integration insert dengan `Changes{"id": nil, "name": "x"}` pada tabel IDENTITY → sukses, id terisi otomatis.
- **Kriteria selesai**: [ ] Tambah baris dari grid berhasil pada tabel IDENTITY.

### MS-33 — Object explorer belum lengkap untuk SQL Server
- **Kategori / Prio / Effort**: FITUR / P3 / M
- **Lokasi**: `internal/driver/mssql/mssql.go:203-286` (`ListObjects`).
- **Masalah**: Procedure dan function sama-sama `Type: "routine"` (`ROUTINE_TYPE` dibaca tetapi dibuang, `:254-258`). Synonym (`sys.synonyms`), user-defined table type (`sys.table_types`), tabel temporal/history (`sys.tables.temporal_type`), dan tabel eksternal tidak dibedakan.
- **Langkah perbaikan**: Simpan `rType` ke field baru (mis. `ObjectSummary.Subtype = "procedure" | "function"`), tambahkan query `sys.synonyms` (`Type: "synonym"`), tandai `temporal_type = 1` sebagai history table. Frontend: ikon terpisah. Drop routine (`DatabaseExplorer.tsx:2956`) lalu cukup memakai `DROP PROCEDURE` atau `DROP FUNCTION` sesuai subtype.
- **Kriteria selesai**: [ ] Procedure dan function tampil di folder terpisah.

### MS-34 — `ListDatabases` menampilkan DB yang tidak bisa diakses
- **Kategori / Prio / Effort**: FITUR / P3 / S
- **Lokasi**: `internal/driver/mssql/mssql.go:157-173`.
- **Masalah**: Semua DB `ONLINE` tampil; membuka DB tanpa akses menghasilkan error login.
- **Langkah perbaikan**: tambahkan kolom `HAS_DBACCESS(name) AS has_access` dan kirim ke frontend (atau filter `WHERE HAS_DBACCESS(name) = 1` dengan opsi "show all").
- **Kriteria selesai**: [ ] DB tanpa akses ditandai/disembunyikan.

### MS-35 — Presisi tampilan `real` dan `datetime2(7)`
- **Kategori / Prio / Effort**: BUG / P3 / S
- **Lokasi**: `internal/driver/executor.go:212-215` (format waktu 6 digit), `:222-257` (tidak ada penanganan float32). Library mengembalikan `real` sebagai `float64(float32)`.
- **Masalah**: `real` 3.14 tampil `3.140000104904175`. `datetime2(7)` `...1234567` tampil `...123456`; bila nilai ini dipakai sebagai PK di `ApplyChanges`, WHERE tidak cocok (update 0 baris).
- **Langkah perbaikan**: di cabang `mssql` `normalizeScannedValue`: untuk `dataType == "REAL"` dan `float64` → `strconv.FormatFloat(v, 'g', -1, 32)`; untuk `DATETIME2`/`TIME`/`DATETIMEOFFSET` pakai 7 digit (`.9999999`); untuk `DATETIME` 3 digit.
- **Test yang harus ditambah**: `TestNormalizeScannedValueMSSQL`: `(float64(float32(3.14)),"REAL")` → `"3.14"`; `time` dengan 123456700 ns, tipe `DATETIME2` → `"...:00.1234567"`.
- **Kriteria selesai**: [ ] Test lulus.

### MS-36 — Race di `dbFor`: pool ditutup setelah dikembalikan
- **Kategori / Prio / Effort**: BUG / P3 / S
- **Lokasi**: `internal/driver/mssql/mssql.go:73-123` (`dbFor`, eviksi `:106-119`).
- **Masalah**: `dbFor` mengembalikan `*sql.DB` lalu melepas mutex. Goroutine lain yang meminta DB ke-9 bisa mengeviksi pool itu (`Stats().InUse == 0` karena pemanggil pertama belum mengambil koneksi) dan menutupnya. Pemanggil pertama lalu mendapat "sql: database is closed".
- **Langkah perbaikan**: Jangan eviksi pool yang dipakai dalam N detik terakhir (simpan `lastUsed time.Time` per pool), atau gunakan reference count (`acquire/release`). Alternatif sederhana: eviksi hanya pool dengan `lastUsed` > 1 menit.
- **Kriteria selesai**: [ ] Test konkuren (`go test -race`) yang membuka 20 database paralel tidak menghasilkan "database is closed" (integration).

### MS-37 — `StreamQuery` tidak memahami `GO` dan banyak result set
- **Kategori / Prio / Effort**: BUG / P3 / S
- **Lokasi**: `internal/driver/mssql/mssql.go:766-778`, `internal/driver/executor.go:541-580` (`StreamQueryWithDialect`).
- **Masalah**: SQL dikirim utuh. Query export yang mengandung baris `GO` menghasilkan syntax error; hanya result set pertama yang diekspor. Request dengan `TabID` juga tidak memakai sesi tab (tabel temp `#t` dari tab tidak terlihat).
- **Langkah perbaikan**: Tolak SQL dengan lebih dari satu batch (`len(SplitMSSQLBatches(sql)) > 1`) dengan pesan jelas, dan bila `req.TabID != ""` pakai `tabSessionMgr().Acquire`.
- **Kriteria selesai**: [ ] Export dari query yang memakai `#temp` di tab yang sama berhasil.

### MS-38 — Tidak ada integration test MSSQL
- **Kategori / Prio / Effort**: TEKNIS / P3 / M
- **Lokasi**: `internal/driver/mssql/mssql_test.go` (hanya unit), `docker-compose.yml` (tidak ada layanan mssql).
- **Langkah perbaikan**:
  1. Tambahkan layanan ke `docker-compose.yml`:
     ```yaml
     mssql:
       image: mcr.microsoft.com/mssql/server:2022-latest
       environment:
         ACCEPT_EULA: "Y"
         MSSQL_SA_PASSWORD: "DHub_Test_Pass1!"
       ports: ["1433:1433"]
     ```
  2. Buat `internal/driver/mssql/mssql_integration_test.go` dengan build tag `//go:build integration` dan `DHUB_MSSQL_DSN` dari env (skip bila kosong).
  3. Masukkan test integration yang disebut di MS-01, 02, 07, 09, 10, 11, 13, 18, 21, 32.
- **Kriteria selesai**: [ ] `DHUB_MSSQL_DSN=... go test -tags integration ./internal/driver/mssql/...` lulus.

## 3. Fitur yang belum ada

| ID | Fitur | Alasan |
| :--- | :--- | :--- |
| MS-26 | Tab Messages (`PRINT`, `RAISERROR`, statistik) | Dipakai sehari-hari untuk debugging procedure; SSMS/DataGrip menampilkannya. |
| MS-27 | Windows/Integrated auth, Azure AD, named instance, `app name` | Mayoritas instalasi SQL Server korporat memakai Windows auth atau Azure AD. |
| MS-28 | Plan grafis dan actual plan | Alat utama tuning query di SQL Server. |
| MS-29 | Activity Monitor lengkap (blocking, sesi idle) | Diagnosa blocking adalah kasus paling sering. |
| MS-30 | Drop database dengan menutup koneksi | Tanpa ini drop DB hampir selalu gagal. |
| MS-31 | Gabung hasil `FOR JSON`/`FOR XML` | Tanpa ini output JSON tidak bisa dipakai. |
| MS-33 | Synonym, beda procedure/function, tabel temporal | Navigasi objek setara SSMS. |
| MS-34 | Penanda DB tanpa akses | Mengurangi error membingungkan di explorer. |

Fitur lain yang wajar diharapkan tetapi belum dimasukkan sebagai temuan terpisah (prioritas P3, kerjakan setelah semua di atas): generate script `CREATE/ALTER` untuk procedure/function/view dengan `CREATE OR ALTER`, tampilan "Dependencies" (`sys.sql_expression_dependencies`), editor extended properties, Agent jobs (`msdb.dbo.sysjobs`), dan import data dengan bulk copy (`mssql.CopyIn`).

## 4. Fitur yang sebaiknya tidak ada (HAPUS)

### MS-39 — Field Client Certificate/Key di tab SSL untuk MSSQL
- **Kategori / Prio / Effort**: HAPUS / P2 / S
- **Lokasi**: `frontend/src/components/modals/ConnectionDialog.tsx:1403-1475` (field CA di sekitar baris 1407, Client Certificate `:1435`, Client Key `:1456` tampil untuk semua driver bila SSL aktif); `internal/manager/session_manager.go:485-535` hanya membaca `SSLCAPath`.
- **Alasan**: SQL Server tidak memakai sertifikat klien untuk autentikasi TLS, dan backend mengabaikan `SSLCertPath`/`SSLKeyPath`. Field ini membuat user mengira koneksi diamankan dengan mTLS.
- **Risiko bila dibiarkan**: Rasa aman palsu; waktu terbuang mencari kenapa sertifikat "tidak dipakai".
- **Cara menghapus**: bungkus blok Client Certificate dan Client Key dengan `{driver !== 'mssql' && (...)}`. Jangan hapus data tersimpan di store (tetap kompatibel). Tambahkan teks bantuan "Untuk SQL Server hanya CA certificate yang dipakai".
- **Kriteria selesai**: [ ] Field tidak tampil untuk MSSQL.

### MS-40 — Opsi trigger `BEFORE` untuk MSSQL
- **Kategori / Prio / Effort**: HAPUS / P3 / S
- **Lokasi**: `frontend/src/components/modals/CreateTableModal.tsx:4556` (`<option value="BEFORE">` selalu tampil), `:2476` (default `AFTER` untuk mssql sudah benar).
- **Alasan**: T-SQL hanya punya `AFTER`/`FOR` dan `INSTEAD OF`. Memilih `BEFORE` menghasilkan SQL yang pasti gagal.
- **Cara menghapus**: render `<option value="BEFORE">` hanya bila `driver !== 'mssql'`. Saat memuat trigger lama untuk mssql, petakan nilai `BEFORE` (tidak mungkin ada) ke `AFTER`.
- **Kriteria selesai**: [ ] Dropdown timing untuk MSSQL hanya berisi `AFTER` dan `INSTEAD OF`.

### MS-41 — Alias `"main"` di `dbFor` dan fallback diam-diam ke `dbo`
- **Kategori / Prio / Effort**: HAPUS / P3 / S
- **Lokasi**: `internal/driver/mssql/mssql.go:75` (`database == "main"` diarahkan ke pool default), `:197-199` (`ListSchemas` mengembalikan `["dbo"]` bila hasil kosong).
- **Alasan**: `main` adalah konsep SQLite. Di SQL Server `main` bisa saja nama database sungguhan, dan kode ini akan diam-diam menjalankan query di database default. Fallback `dbo` menyembunyikan kasus user yang tidak punya izin melihat schema.
- **Risiko bila dibiarkan**: Query berjalan di database yang salah bila ada DB bernama `main`.
- **Cara menghapus**: Cari pemanggil yang mengirim `"main"` untuk mssql (`grep -rn '"main"' internal/services frontend/src` dan pastikan cabang mssql memetakan ke `""`), lalu hapus `|| database == "main"`. Ubah fallback `ListSchemas` menjadi: bila kosong, kembalikan `SCHEMA_NAME()` (schema default user) hasil query, bukan konstanta.
- **Kriteria selesai**: [ ] Database bernama `main` di SQL Server bisa dibuka dan query berjalan di DB tersebut.

## 5. Urutan pengerjaan

**Fase 1: keamanan dan kehilangan data (P0, kecil dulu)**
1. MS-02 (S, frontend 1 baris + backend kecil). Tidak ada dependensi.
2. MS-04 (S). Sekalian ekstrak `buildMSSQLDSN` yang juga dipakai MS-16, MS-19, MS-27.
3. MS-06 (S). Koordinasi dengan pemilik plan_shared.md karena `splitter.go`.
4. MS-03 (M). Tambah helper `mssqlString` di `utils/sqlIdentifier.ts` dulu, lalu ganti semua lokasi.
5. MS-01 (L). Butuh koordinasi dengan SH- (splitter/executor bersama). MS-09 dan MS-25 ikut selesai sebagian.
6. MS-05 (M). Bergantung pada field `IsComputed` (dibuat di MS-14 langkah 1) dan sebaiknya setelah MS-01 (agar file berisi `GO`).

**Fase 2: hasil salah pada kasus umum (P1)**
7. MS-07 (S).
8. MS-10, MS-11 (satu PR, keduanya di `ApplyChanges`). MS-32 ikut di PR yang sama karena memakai peta tipe kolom yang sama.
9. MS-12 (S, frontend).
10. MS-14 → MS-13 → MS-18 (satu PR; MS-14 mengganti query kolom yang juga memperbaiki MS-18).
11. MS-08 (M, sebagian kode bersama).
12. MS-09 (bila belum selesai lewat MS-01).
13. MS-15 (L, frontend). Setelah MS-03.
14. MS-16 (S) dan MS-17 (M).

**Fase 3: P2**
15. MS-20, MS-21, MS-22, MS-39 (cepat).
16. MS-19, MS-23, MS-24, MS-25, MS-26 (MS-26 setelah MS-01).
17. MS-27, MS-29, MS-30, MS-31, MS-28.

**Fase 4: P3**
18. MS-33, MS-34, MS-35, MS-36, MS-37, MS-38, MS-40, MS-41. MS-38 sebaiknya dimulai paralel sejak Fase 1 agar test integration tersedia.

**File rawan konflik bila dikerjakan paralel**:
- `internal/driver/mssql/mssql.go`: MS-02, MS-07, MS-10, MS-11, MS-13, MS-14, MS-18, MS-21, MS-32, MS-36, MS-41. Kerjakan berurutan atau bagi per fungsi (`GetTableStructure` vs `ApplyChanges` vs `Execute`).
- `internal/driver/splitter.go` dan `executor.go` (kode bersama): MS-01, MS-06, MS-08, MS-09, MS-25, MS-26, MS-35. Wajib koordinasi dengan pemilik plan_shared.md.
- `internal/manager/session_manager.go:485-535`: MS-04, MS-16, MS-19, MS-27.
- `frontend/src/components/modals/CreateTableModal.tsx`: MS-03, MS-15, MS-40.
- `frontend/src/components/grid/gridFormatters.ts`: MS-12, MS-22.
- `internal/services/backup_tools.go`: MS-05, MS-24.

## 6. Catatan untuk pelaksana

- **Menjalankan test unit**:
  - `go test ./internal/driver/mssql/... ./internal/driver/ ./internal/manager/ ./internal/services/`
  - `go vet ./internal/driver/mssql/...`
  - Frontend: `cd frontend && npm test` (bila tersedia) dan `npx tsc --noEmit`.
- **Menyiapkan SQL Server lokal** (tidak dijalankan saat review):
  ```bash
  docker run -d --name dhub-mssql -e ACCEPT_EULA=Y -e 'MSSQL_SA_PASSWORD=DHub_Test_Pass1!' \
    -p 1433:1433 mcr.microsoft.com/mssql/server:2022-latest
  # tunggu ~20 detik, lalu:
  docker exec -it dhub-mssql /opt/mssql-tools18/bin/sqlcmd -S localhost -U sa -P 'DHub_Test_Pass1!' -C -Q "SELECT @@VERSION"
  export DHUB_MSSQL_DSN='sqlserver://sa:DHub_Test_Pass1!@127.0.0.1:1433?database=master&encrypt=true&trustservercertificate=true'
  ```
  Di Apple Silicon pakai `mcr.microsoft.com/azure-sql-edge` (fitur lebih sedikit, tanpa SQL Agent).
- **Memverifikasi klaim "perlu verifikasi"**: MS-05 poin 4 (`SELECT CAST('2024-01-01 10:00:00.123000' AS datetime)` harus error 241), MS-06 (butuh linked server: `EXEC sp_addlinkedserver @server=N'LS', @srvproduct=N'', @provider=N'MSOLEDBSQL', @datasrc=N'localhost'`), MS-07 (buka 4 tab), MS-10 (skenario trigger), MS-32 (lihat payload di devtools Network/console Wails).
- **Probe tanpa mengubah repo**: buat file test di `/tmp` dan jalankan `go test -overlay overlay.json -run TestNama ./internal/driver/` dengan `overlay.json` berisi `{"Replace":{"<repo>/internal/driver/zz_probe_test.go":"/tmp/probe_test.go"}}`. Cara ini dipakai saat review untuk MS-01, MS-06, MS-08, MS-09, MS-25.
- **Jebakan umum T-SQL**:
  - `CREATE PROCEDURE/VIEW/TRIGGER/FUNCTION` harus menjadi statement pertama di batch; pisahkan dengan `GO` saat membuat script.
  - `]` di identifier di-escape menjadi `]]`; `'` di literal menjadi `''`; literal Unicode butuh prefiks `N`.
  - `max_length` di `sys.columns` untuk `nchar/nvarchar` dalam byte (bagi 2); `-1` berarti `max`.
  - `uniqueidentifier` dari go-mssqldb adalah 16 byte dengan urutan byte campuran; normalisasi di `executor.go:155-158` sudah benar selama param DSN `guid conversion` tidak diaktifkan. Jangan menambah `guid conversion=true` tanpa mengubah normalisasi.
  - `RowsAffected()` go-mssqldb menjumlahkan semua row count di respons, termasuk dari trigger (lihat MS-10).
  - `SET` session (`SHOWPLAN`, `NOCOUNT`, `XACT_ABORT`, `IDENTITY_INSERT`) menempel di koneksi tab yang di-pin. Selalu kembalikan ke kondisi awal di `defer`.
  - `encrypt=disable` ≠ `encrypt=false`. Yang pertama mematikan TLS sepenuhnya, termasuk untuk login.
