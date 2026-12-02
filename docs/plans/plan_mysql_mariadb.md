# Rencana Perbaikan Driver MySQL & MariaDB — DHub

Tanggal review: 2026-11-27. Commit basis: `f61b076`.

Dokumen ini adalah rencana kerja mandiri hasil audit mendalam atas dukungan **MySQL (5.7 / 8.0 / 8.4 / 9.0)** dan **MariaDB (10.3–10.11 / 11.4 / 11.7)** di DHub, mencakup driver backend beserta seluruh subpaketnya, manajer koneksi & TLS, lapisan service (query, backup/restore, DDL, schema diff, data diff, export/import), kode bersama cabang MySQL/MariaDB, hingga komponen UI frontend.

---

## 0. Cakupan

### Pustaka Pihak Ketiga & Lingkungan Build
- **Go**: `go 1.26.0` di `go.mod` (dijalankan melalui `/home/tss/sdk/go1.25.0/bin/go` yang otomatis memakai toolchain Go `1.26.0`).
- **Driver SQL**: `github.com/go-sql-driver/mysql v1.10.1` (`go.mod:8`; kode sumber diperiksa langsung dari `/home/tss/project/pkg/mod/github.com/go-sql-driver/mysql@v1.10.1`).
- **CLI Eksternal (opsional saat runtime)**: `mysqldump` / `mysql` dan `mariadb-dump` / `mariadb` (dengan fallback generator/parser SQL portabel internal di `backup_tools.go`).

### Daftar File yang Diaudit

| Lapisan | File | Baris | Peran |
|---|---|---:|---|
| Driver utama | `internal/driver/mysql/mysql.go` | 591 | Registrasi driver `mysql`, pool metadata + manajer sesi, introspeksi `information_schema`, `SHOW CREATE` |
| Driver utama | `internal/driver/mariadb/mariadb.go` | 584 | Registrasi driver `mariadb` (~98% identik dengan `mysql.go`, ditambah objek `SEQUENCE` & `MariaDBDefault`) |
| Konektor & init | `internal/driver/mysqlconn/mysqlconn.go` | 108 | `OpenPool` berbasis `driver.Connector`, injeksi `SET SESSION TRANSACTION READ ONLY` & `initSQL` per koneksi baru |
| Metadata & tipe | `internal/driver/mysqlmeta/mysqlmeta.go` | 322 | Parsing `DefaultValue` MySQL vs MariaDB, deteksi biner, `FormatRead` (`0x...`), `ConvertForWrite`, `LoadColumnTypes` |
| Deteksi versi | `internal/driver/mysqlmeta/server_info.go` | 150 | Parsing `VERSION()` & `@@version_comment` (MySQL, MariaDB, Percona, TiDB, Aurora) dan matriks fitur per versi |
| Introspeksi skema | `internal/driver/mysqlschema/schema.go` | 167 | Query `information_schema.statistics` & `key_column_usage` (indeks prefix, `DESC`, `INVISIBLE`/`IGNORED`, FK) |
| Detail tabel | `internal/driver/mysqlschema/table_details.go` | 91 | Statistik ukuran/baris/engine/collation tabel dan daftar partisi dari `information_schema.partitions` |
| Sesi per-tab | `internal/driver/mysqlsession/session.go` | 527 | `sessionPool` terpisah, LRU sesi per tab (`maxSessions=16`), pelacakan `USE` & `inTx`, `KILL QUERY <connID>` |
| Klasifikasi SQL | `internal/driver/mysql_stmt.go` | 148 | Klasifikasi `BEGIN`/`COMMIT`/`ROLLBACK` dan DDL yang memicu *implicit commit* di MySQL/MariaDB |
| Grid write-back | `internal/driver/mysqlapply/apply.go`, `preview.go` | 255 | Generator & eksekutor `INSERT`/`UPDATE`/`DELETE` dari DataGrid (`ErrNoRowKey`, `ErrRowChanged`) |
| Format literal | `internal/driver/sqlfmt/mysql.go` | 65 | Pengutipan identifier backtick dan literal string MySQL (`\0`, `\n`, `\r`, `\Z`, `\\`, `\'`) |
| Suite integrasi | `internal/driver/mysqlsuite/suite.go` | 507 | Suite test integrasi bersama untuk MySQL & MariaDB (`//go:build integration`) |
| Konfigurasi & TLS | `internal/manager/mysql_config.go`, `mysql_tls.go`, `session_manager.go` | 1.074 | Pembentukan `mysqldriver.Config`, pemetaan mode TLS fail-closed, SSH tunnel, pembuatan driver |
|Kode bersama | `internal/driver/executor.go`, `splitter.go`, `tab_session.go` | 2.551 | Eksekusi query, pushdown `LIMIT`, normalisasi `BIGINT`/biner, pemisah statement (`DELIMITER`, `/*!`, `/*M!`), validator read-only |
| Services | `internal/services/query_service.go`, `backup_tools.go`, `schema_backup_service.go`, `schema_ddl_service.go`, `schema_diff_service.go`, `export_service.go`, `data_diff_service.go`, `schema_service.go` | 7.645 | Orkestrasi transaksi manual, backup/restore CLI & native SQL, DDL generator, schema/data diff, CSV/JSON/SQL export-import |
| Frontend | `driverCapabilities.ts`, `sqlIdentifier.ts`, `rowKey.ts`, `ConnectionDialog.tsx`, `CreateTableModal.tsx`, `RenameTableModal.tsx`, `ExplorerSchemaModals.tsx`, `BackupRestoreModal.tsx`, `UserManager.tsx`, `DatabaseExplorer.tsx`, `DataGrid.tsx`, `gridFormatters.ts`, `SqlWorksheet.tsx`, `ActivityMonitor.tsx`, `ExplainPlanPanel.tsx`, `App.tsx` | — | Kapabilitas UI, dialog koneksi, Table Designer, manajemen user/privilege, tree explorer, editor grid, visual explain, monitor |

### Status Awal Test & Analisis Statis
- `go test ./internal/driver/mysql/... ./internal/driver/mariadb/... ./internal/driver/mysqlconn/... ./internal/driver/mysqlschema/... ./internal/driver/mysqlsession/... ./internal/driver/mysqlapply/... ./internal/driver/mysqlmeta/... ./internal/driver/sqlfmt/... ./internal/driver ./internal/manager/...` → **LULUS** (`mysql`: 5 test, `mariadb`: 2 test, `mysqlschema`: 2 test, `mysqlsession`: 1 test, `mysqlapply`: 6 test, `mysqlmeta`: 8 test, `driver`: test splitter/executor/stmt MySQL lulus, `manager`: 14 test; `mysqlconn` & `sqlfmt`: **0 file test**).
- `go vet` pada seluruh paket di atas → **LULUS bersih (exit 0)**.

### Perilaku `go-sql-driver/mysql@v1.10.1` yang Diverifikasi dari Source
1. **`ParseTime: false` (`mysql_config.go:55`, `packets.go:902`)**: Nilai `DATE`, `DATETIME`, `TIMESTAMP`, `TIME` dikembalikan sebagai `[]byte` teks mentah (lalu diubah ke `string` di `executor.go:166`), sehingga nilai `'0000-00-00'`, pecahan mikrodetik, dan zona waktu asli server tidak rusak oleh konversi `time.Time`.
2. **`ClientFoundRows: true` (`mysql_config.go:59`, `packets.go:294`)**: `RowsAffected()` pada `UPDATE` melaporkan *matched rows* (bukan *changed rows*), sehingga edit baris dengan nilai sama tidak memicu positif palsu `ErrRowChanged`.
3. **Protokol teks vs biner (`connection.go:340`, `packets.go:869-900`)**: `QueryContext` tanpa argumen memakai *text protocol*; `LONGLONG` di-scan sebagai `uint64` (jika `UNSIGNED`) atau `int64`, yang dinormalisasi menjadi `string` bila di luar batas aman IEEE-754 JS `2^53 - 1` (`executor.go:118-134`). Sebaliknya `ExecContext` dengan argumen memakai *binary prepared statement* (`COM_STMT_PREPARE` + `EXECUTE` + `CLOSE`) karena `InterpolateParams: false`.
4. **`rows.Close()` menguras sisa paket (`rows.go:114-123`, `packets.go:936-963`)**: Menutup `sql.Rows` sebelum selesai membaca tetap mengunduh dan membuang seluruh sisa baris dari jaringan. Pushdown `LIMIT` (`appendLimitMySQL` di `executor.go:75`) sangat krusial untuk mencegah pembengkakan memori/jaringan.
5. **Pembatalan `ctx` memutus TCP (`connection.go:574-578, 747-770`)**: Membatalkan `context.Context` menutup soket TCP tanpa `COM_QUIT` dan me-rollback transaksi terbuka. Pembatalan aman harus lewat `KILL QUERY <connID>` di koneksi terpisah (`mysqlsession/session.go:484`).
6. **`ResetSession` tidak mereset state server (`connection.go:779-805`)**: Saat `*sql.Conn` dikembalikan ke pool, driver hanya mengecek koneksi hidup tanpa mengirim `COM_RESET_CONNECTION` — variabel `@user`, `SET SESSION`, database aktif `USE`, `TEMPORARY TABLE`, dan `LOCK TABLES` tetap menempel!
7. **Handshake collation 1-byte (`collations.go:19-249`, `packets.go:341-350`)**: Paket login MySQL hanya menampung `collation_id <= 255`. Collation dengan ID `> 255` (`utf8mb4_0900_as_cs`, `utf8mb4_0900_bin`, `utf8mb4_uca1400_ai_ci`) diabaikan diam-diam bila `charset` tidak disetel.

---

## 1. Ringkasan temuan

Rekap per prioritas: **P0 = 5**, **P1 = 11**, **P2 = 8**, **P3 = 4** (Total: **28 temuan** — `BUG`: 19, `FITUR`: 5, `HAPUS`: 2, `TEKNIS`: 2).

| ID | Judul | Kategori | Prio | Effort |
|---|---|---|---|---|
| `MY-01` | Table Designer (`CreateTableModal`) menghapus `UNSIGNED`, `ZEROFILL`, `COLLATE` kolom, dan `INVISIBLE` saat `ALTER TABLE` | `BUG` | P0 | M |
| `MY-02` | Table Designer merusak `DEFAULT` ekspresi vs literal, merusak indeks `FULLTEXT`/`SPATIAL`/prefix/`DESC`, dan rentan injeksi SQL | `BUG` | P0 | M |
| `MY-03` | Restore CLI (`mysql`/`mariadb`) mengabaikan opsi SSL/TLS dan membocorkan password lewat `MYSQL_PWD` | `BUG` | P0 | M |
| `MY-04` | Backup/Restore SQL portabel & Export `sql_insert` merusak kolom biner, gagal pada generated column, dan salah mem-parsing dump | `BUG` | P0 | M |
| `MY-05` | Bypass mode Read-Only lewat executable comment MariaDB (`/*m!...*/` / `/*M!...*/` + `INTO OUTFILE`) dan `EXPLAIN ANALYZE` DML | `BUG` | P0 | S |
| `MY-06` | Kebocoran state sesi (`USE`, `@var`, `TEMPORARY TABLE`, `LOCK TABLES`) di `sessionPool` & desinkronisasi DB pada transaksi manual | `BUG` | P1 | M |
| `MY-07` | Map tipe kolom case-sensitive di `mysqlmeta`, kegagalan impor JSON bersarang, dan absennya tipe `VECTOR` MySQL 9.0 di `IsBinaryType` | `BUG` | P1 | S |
| `MY-08` | `formatSqlLiteral` di DataGrid tidak meng-escape backslash `\`, mengutip literal hex biner, dan memakai `VALUES(col)` yang usang | `BUG` | P1 | S |
| `MY-09` | Editor tanggal/waktu DataGrid memotong mikrodetik, merusak `TIME` negatif/`>24h`, dan mengubah `'0000-00-00'` menjadi `NULL` | `BUG` | P1 | S |
| `MY-10` | `UserManager` gagal mencabut (`REVOKE`) privilege, menaikkan scope ke `*.*` tanpa sengaja, dan salah menangani Role MariaDB | `BUG` | P1 | M |
| `MY-11` | Visual Explain tidak mengenali JSON `EXPLAIN`/`ANALYZE` MariaDB, node subquery/CTE/UNION MySQL, dan versi MySQL `< 8.0.18` | `BUG` | P1 | M |
| `MY-12` | Schema Diff menghasilkan DDL salah untuk default `BIT`, collation lintas-engine, indeks fungsional/`FULLTEXT`, View, dan Sequence | `BUG` | P1 | M |
| `MY-13` | `GetDatabaseDDL` menghilangkan Routines, Triggers, Events, Sequences MariaDB, serta penjaga urutan `FOREIGN_KEY_CHECKS` | `BUG` | P1 | S |
| `MY-14` | Ekspor JSON/JSONL menggandakan escape kolom `JSON`, dan Impor CSV/JSON lambat (1 baris per round-trip) tanpa `INSERT IGNORE` | `BUG` | P1 | M |
| `MY-15` | Move View lintas database memakai `RENAME TABLE` yang selalu gagal, dan fallback Explorer mengarah ke DB sistem `'mysql'` | `BUG` | P1 | S |
| `MY-16` | `ClassifyMySQLStatement` melewatkan `SET LOCAL autocommit=1`/replikasi/executable DDL, dan `CancelExecution` gagal di RDS/Aurora | `BUG` | P1 | S |
| `MY-17` | Default SSL/TLS `disable` pada koneksi baru mengirim kredensial cleartext & menggagalkan cold-login `caching_sha2_password` | `HAPUS` | P2 | S |
| `MY-18` | Collation ID `> 255` (`utf8mb4_0900_as_cs`, `utf8mb4_uca1400_ai_ci`) diabaikan diam-diam & bug target SSH tunnel / `unixSocket` | `BUG` | P2 | S |
| `MY-19` | Activity Monitor gagal pada MySQL `< 8.0.22` / `5.7`, memotong `SHOW GLOBAL VARIABLES` di 500 baris, dan memotong InnoDB Status | `BUG` | P2 | S |
| `MY-20` | Pesan `SHOW WARNINGS` hilang pada `EXPLAIN`, `OPTIMIZE`/`CHECK`/`REPAIR TABLE`, dan `SELECT` | `BUG` | P2 | S |
| `MY-21` | Integrasi `GetServerInfo` ke frontend untuk kapabilitas dinamis per versi MySQL/MariaDB & modal Create/Alter Sequence MariaDB | `FITUR` | P2 | M |
| `MY-22` | Manajemen Event Scheduler lengkap (status, jadwal, toggle `ENABLE`/`DISABLE`, indikator `@@event_scheduler`, Create Event) | `FITUR` | P2 | M |
| `MY-23` | Tampilan dan manajemen Partisi Tabel (`RANGE`, `LIST`, `HASH`, `KEY`) di Table Designer dan Database Explorer | `FITUR` | P2 | M |
| `MY-24` | Manajemen Role MySQL 8.0+ & MariaDB (`CREATE/DROP ROLE`, `GRANT role TO user`, `SET DEFAULT ROLE`) di `UserManager` | `FITUR` | P2 | M |
| `MY-25` | Penampilan & penyuntingan ramah pengguna untuk tipe Spatial/GIS (`WKT`/`SRID`) dan `VECTOR` (MySQL 9.0 / MariaDB 11.7) | `FITUR` | P3 | M |
| `MY-26` | Hapus kode mati `BeginTx`, wrapper `formatSQLVal`, cabang `DROP SEQUENCE` di MySQL, dan perbaiki flag `compress` DSN | `HAPUS` | P3 | S |
| `MY-27` | Konsolidasi ~98% duplikasi kode antara `internal/driver/mysql/mysql.go` dan `internal/driver/mariadb/mariadb.go` | `TEKNIS` | P3 | M |
| `MY-28` | Tambah cakupan unit test untuk `mysqlconn`, `sqlfmt`, `mysqlsession`, dan generator `ALTER TABLE` MySQL/MariaDB | `TEKNIS` | P3 | M |

---

## 2. Detail temuan

### MY-01 — Table Designer (`CreateTableModal`) menghapus `UNSIGNED`, `ZEROFILL`, `COLLATE` kolom, dan `INVISIBLE` saat `ALTER TABLE`
- **Kategori / Prio / Effort**: `BUG` / `P0` / `M`
- **Lokasi**:
  - `frontend/src/components/modals/CreateTableModal.tsx:518-530` (`parseColumnType`)
  - `frontend/src/components/modals/CreateTableModal.tsx:652-733` (`generateAlterSql` cabang MySQL/MariaDB)
  - `frontend/src/components/modals/CreateTableModal.tsx:1451-1489` (`generatedSql` `CREATE TABLE`)
  - `frontend/src/components/modals/CreateTableModal.tsx:2069-2087` (inisialisasi `mappedCols` saat mode edit)
  - `frontend/src/components/modals/CreateTableModal.tsx:3587-3637` (panel properti kolom: checkbox Hidden & select Collation)
- **Masalah**:
  1. Backend mengisi `ColumnMeta.DataType` dari `information_schema.columns.column_type` (`internal/driver/mysql/mysql.go:351`, `mariadb.go:354`), misalnya `bigint unsigned`, `int(10) unsigned zerofill`, atau `decimal(10,2) unsigned`. Namun `parseColumnType` membuang seluruh kata setelah `)` atau setelah spasi pertama:
     ```ts
     // CreateTableModal.tsx:521-529
     if (openParen !== -1 && closeParen > openParen) {
       const base = clean.substring(0, openParen).trim().toUpperCase();
       const lenOrVals = clean.substring(openParen + 1, closeParen).trim();
       return { baseType: base, length: lenOrVals }; // "unsigned zerofill" hilang!
     }
     return { baseType: clean.split(/\s+/)[0].toUpperCase(), length: '' }; // "unsigned" hilang!
     ```
     Akibatnya `colDef` di `generateAlterSql` (`:656-659`) menulis ulang kolom bertipe `BIGINT UNSIGNED` menjadi `BIGINT` bertanda dan membuang `ZEROFILL`.
  2. Checkbox **"Hidden"** (`:3588-3599`) tidak memiliki atribut `checked` maupun `onChange` (uncontrolled dummy input), field `col.isInvisible` dari backend (`mysql.go:349`) tidak pernah dipetakan ke `ColumnDefinition`, dan kata kunci `INVISIBLE` tidak pernah ditulis di `colDef`.
  3. Dropdown **"Collation"** di dalam *Column Properties* (`:3625-3626`) salah diikat ke state `collation` level tabel (`value={collation} onChange={(e) => setCollation(e.target.value)}`), sedangkan `col.characterSet` dan `col.collation` milik kolom diabaikan di `mappedCols` dan `colDef`.
- **Dampak**: Mengubah komentar, urutan, atau nama kolom pada tabel yang memiliki kolom `BIGINT UNSIGNED` akan menjalankan `CHANGE COLUMN ... BIGINT`, yang gagal error jika ada data `> 9223372036854775807` atau diam-diam menurunkan batas maksimum kolom menjadi setengahnya, menghapus `ZEROFILL`, mengubah kolom `INVISIBLE` menjadi tampak pada `SELECT *`, dan menghapus collation khusus kolom (mis. kolom token `utf8mb4_bin` berubah menjadi case-insensitive).
- **Cara reproduksi**:
  1. Jalankan di MySQL 8.0 / MariaDB 10.11:
     ```sql
     CREATE TABLE accounts (
       id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
       token VARCHAR(64) COLLATE utf8mb4_bin NOT NULL,
       secret VARCHAR(32) INVISIBLE
     );
     ```
  2. Klik kanan tabel `accounts` → **Edit Table / Design Table**.
  3. Tambahkan komentar `'ID utama'` pada kolom `id` dan `'Token peka huruf'` pada `token`, klik perubahan pada `secret`, lalu periksa tab **SQL Preview**.
  4. Terlihat `CHANGE COLUMN \`id\` \`id\` BIGINT NOT NULL AUTO_INCREMENT COMMENT 'ID utama'` (`UNSIGNED` hilang), `CHANGE COLUMN \`token\` \`token\` VARCHAR(64) NOT NULL ...` (`COLLATE utf8mb4_bin` hilang), dan `INVISIBLE` hilang bila `secret` ikut diubah.
- **Langkah perbaikan**:
  1. Tambahkan properti `unsigned?: boolean`, `zerofill?: boolean`, `isInvisible?: boolean`, `characterSet?: string`, dan `collation?: string` pada tipe `ColumnDefinition` di `CreateTableModal.tsx`.
  2. Perbarui `parseColumnType(rawType)` agar mengekstrak flag `/\bunsigned\b/i` dan `/\bzerofill\b/i` dari bagian sesudah tanda kurung maupun sesudah nama tipe dasar:
     ```ts
     const unsigned = /\bunsigned\b/i.test(clean);
     const zerofill = /\bzerofill\b/i.test(clean)
     ```
     Catatan: di MySQL/MariaDB `ZEROFILL` otomatis mengimplikasikan `UNSIGNED`, dan di MySQL 8.0.17+ `ZEROFILL` terdepresiasi (tetap pertahankan saat membaca tabel lama agar diff tidak memicu perubahan palsu).
  3. Petakan `col.isInvisible`, `col.characterSet`, dan `col.collation` di `mappedCols` (`:2070-2086`), tetapi hanya simpan `col.collation` sebagai override eksplisit bila berbeda dari collation default tabel (`structure.tableInfo?.collation`) supaya tidak mengotori setiap kolom `VARCHAR`.
  4. Hubungkan checkbox Hidden (`:3594`) ke `checked={Boolean(activeCol.isInvisible)}` + `updateColumn(activeCol.id, { isInvisible: e.target.checked })`, dan hubungkan dropdown Collation kolom (`:3625`) ke `activeCol.collation || ''`.
  5. Sertakan `UNSIGNED`, `ZEROFILL`, `CHARACTER SET ... COLLATE ...`, dan `INVISIBLE` (urutan sintaks MySQL & MariaDB: sesudah `DEFAULT`/`ON UPDATE`/`AUTO_INCREMENT` atau sesuai grammar: di MySQL `INVISIBLE` diletakkan di constraint kolom, di MariaDB `INVISIBLE` sesudah atribut kolom — baik MySQL 8.0.23+ maupun MariaDB 10.3+ menerima `... NOT NULL DEFAULT ... INVISIBLE COMMENT '...'`) baik pada `CREATE TABLE` (`:1451-1489`) maupun `generateAlterSql` (`:656-732`), serta masukkan kelima properti tersebut ke pengecekan `isModified` (`:698-708`).
- **Test yang harus ditambah**:
  - Unit test Vitest di `frontend/src/components/modals/__tests__/CreateTableModal.mysql.test.ts` (ekstrak helper murni `parseColumnType` & `buildMySQLAlterTableSql` agar mudah dites):
    - `parses unsigned and zerofill modifiers` (`"bigint unsigned"`, `"int(10) unsigned zerofill"`, `"decimal(12,4) unsigned"`).
    - `preserves UNSIGNED, COLLATE, and INVISIBLE when editing column comment` → memastikan DDL keluarannya tetap memuat `BIGINT UNSIGNED`, `COLLATE utf8mb4_bin`, dan `INVISIBLE`, serta kolom yang tidak disentuh menghasilkan `0` pernyataan `CHANGE COLUMN`.
- **Kriteria selesai**:
  - [ ] Membuka tabel berkolom `UNSIGNED`, `ZEROFILL`, `COLLATE` khusus, dan `INVISIBLE` di Designer tanpa perubahan menghasilkan diff `ALTER TABLE` kosong (no-op).
  - [ ] Mengubah komentar/nama kolom tersebut mempertahankan `UNSIGNED`, `ZEROFILL`, `COLLATE`, dan `INVISIBLE`.
  - [ ] Checkbox Hidden dan dropdown Collation kolom bekerja independen dari collation tabel.

---

### MY-02 — Table Designer merusak `DEFAULT` ekspresi vs literal, merusak indeks `FULLTEXT`/`SPATIAL`/prefix/`DESC`, dan rentan injeksi SQL
- **Kategori / Prio / Effort**: `BUG` / `P0` / `M`
- **Lokasi**:
  - `frontend/src/components/modals/CreateTableModal.tsx:671-686, 706` (emisi `DEFAULT` & `COMMENT` kolom pada `ALTER TABLE`)
  - `frontend/src/components/modals/CreateTableModal.tsx:754-815` (diff indeks pada `ALTER TABLE`)
  - `frontend/src/components/modals/CreateTableModal.tsx:908-910, 1472-1549` (`COMMENT` dan `CREATE TABLE`)
  - `frontend/src/components/modals/CreateTableModal.tsx:2113-2132` (inisialisasi `mappedIndexes` dari `structure.indexes`)
  - `frontend/src/utils/sqlIdentifier.ts:44-47` (`quoteMySqlString`)
- **Masalah**:
  1. **Korupsi `DEFAULT` ekspresi vs literal**: Backend (`internal/driver/mysqlmeta/mysqlmeta.go:69-111`) sudah membedakan `DefaultKind` (`"literal"`, `"expression"`, `"null"`, `"none"`). Namun `CreateTableModal.tsx:673-680` mengabaikan `defaultKind`:
     ```ts
     const val = col.defaultValue.trim();
     const isKeyword = val.toUpperCase() === 'CURRENT_TIMESTAMP' || val.toUpperCase() === 'NULL' || !isNaN(Number(val));
     colDef += isKeyword ? ` DEFAULT ${val}` : ` DEFAULT '${val}'`;
     ```
     - Ekspresi `CURRENT_TIMESTAMP(3)`, MariaDB `current_timestamp()`, `uuid()`, atau MySQL 8 `(json_object())` dianggap bukan keyword lalu dikutip menjadi string `'CURRENT_TIMESTAMP(3)'` atau `'uuid()'`.
     - Sebaliknya literal string `'NULL'` berubah menjadi `DEFAULT NULL`, dan kode pos `'00123'` (`!isNaN(Number('00123')) === true`) ditulis `DEFAULT 00123` (kehilangan nol di depan).
  2. **Injeksi SQL / kutipan rusak**: Baris `:678` menulis ``DEFAULT '${val}'`` **tanpa escaping sama sekali**, sedangkan `:685, :789, :909, :1486, :1521, :1547` hanya melakukan `.replace(/'/g, "\\'")` tanpa menggandakan backslash `\`. Komentar seperti `Folder C:\arsip\` menghasilkan `COMMENT 'Folder C:\arsip\''` yang tidak tertutup.
  3. **Korupsi diff indeks**:
     - `mappedIndexes` (`:2125-2129`) meng-hardcode `order: 'ASC', length: ''` dan mengabaikan `idx.subParts` (panjang prefix `VARCHAR(500)` → `col(191)`), `idx.descending` (`DESC` di MySQL 8.0+ / MariaDB 10.8+), `idx.isVisible` (`INVISIBLE` di MySQL 8.0+ / `IGNORED` di MariaDB 10.6+), dan `idx.expression`.
     - Diff indeks di `:804` membandingkan `(origIdxMatch.isUnique ? 'UNIQUE' : 'INDEX') === idx.type`. Untuk setiap indeks `FULLTEXT` atau `SPATIAL`, `'INDEX' === 'FULLTEXT'` **selalu `false`**, sehingga setiap kali tabel disimpan (meski hanya mengubah komentar tabel!), Designer melakukan `DROP INDEX` + `ADD FULLTEXT KEY` dan menghancurkan panjang prefix serta arah `DESC` pada indeks yang dibangun ulang.
- **Dampak**: Kegagalan `ALTER TABLE` atau kerusakan diam-diam pada generator default dinamis (`uuid()`, `CURRENT_TIMESTAMP(6)`), injeksi DDL dari nilai default/komentar, pembangunan ulang indeks `FULLTEXT` berukuran jutaan baris tanpa alasan, dan kegagalan `Error 1071: Specified key was too long` ketika prefix `col(191)` hilang.
- **Cara reproduksi**:
  1. Buat tabel:
     ```sql
     CREATE TABLE articles (
       id CHAR(36) DEFAULT (uuid()) PRIMARY KEY,
       created_at DATETIME(3) DEFAULT CURRENT_TIMESTAMP(3),
       slug VARCHAR(500),
       body TEXT,
       INDEX idx_slug (slug(100) DESC),
       FULLTEXT INDEX ft_body (body)
     );
     ```
     *(Pada MariaDB gunakan `id UUID DEFAULT uuid() PRIMARY KEY` dan tanpa `DESC` bila `< 10.8`).*
  2. Buka `articles` di Table Designer, jangan ubah kolom/indeks apa pun, hanya ubah komentar tabel menjadi ` Path C:\blog\ `, lalu buka SQL Preview.
  3. SQL Preview menampilkan `DROP INDEX \`ft_body\`, ADD FULLTEXT KEY \`ft_body\` (\`body\`)` dan komentar tabel berakhiran `\'` yang gagal sintaks; bila `id` atau `created_at` disentuh, `DEFAULT` berubah menjadi `'uuid()'` / `'CURRENT_TIMESTAMP(3)'`.
- **Langkah perbaikan**:
  1. Simpan `defaultKind: 'none' | 'null' | 'literal' | 'expression'` di `ColumnDefinition` (inisialisasi dari `col.defaultKind`), dan sediakan toggle/pilihan di UI kolom untuk membedakan *Literal*, *Expression*, *NULL*, dan *None*:
     - Jika `defaultKind === 'expression'`: untuk MySQL 8.0.13+, bungkus ekspresi selain `CURRENT_TIMESTAMP[(n)]` dengan tanda kurung `DEFAULT (${expr})` bila belum berkurung; untuk MariaDB dapat ditulis `DEFAULT (${expr})` atau `DEFAULT ${expr}`.
     - Jika `defaultKind === 'literal'`: selalu gunakan `quoteMySqlString(val)` dari `frontend/src/utils/sqlIdentifier.ts:44` (yang menggandakan `\` menjadi `\\` dan `'` menjadi `''`).
  2. Ganti seluruh `.replace(/'/g, "\\'")` pada `COMMENT` kolom, indeks, dan tabel di MySQL/MariaDB dengan `quoteMySqlString(...)`.
  3. Pada `mappedIndexes` (`:2113-2132`), petakan `length: idx.subParts?.[colIdx] ? String(idx.subParts[colIdx]) : ''`, `order: idx.descending?.[colIdx] ? 'DESC' : 'ASC'`, `isVisible: idx.isVisible !== false`, dan `expression: idx.expression || ''`.
  4. Perbaiki perbandingan tipe indeks di `:804` agar memakai `origIdxMatch.type` (`'UNIQUE' | 'FULLTEXT' | 'SPATIAL' | 'BTREE' | 'HASH'`) yang dinormalisasi ke `'INDEX' | 'UNIQUE' | 'FULLTEXT' | 'SPATIAL'`, serta bandingkan pula `subParts`, `descending`, dan `isVisible` sebelum memutuskan `DROP INDEX` + `ADD`. Saat menulis klausa indeks MySQL vs MariaDB, gunakan `INVISIBLE` untuk `mysql` dan `IGNORED` untuk `mariadb` bila `isVisible === false`.
- **Test yang harus ditambah**:
  - Unit test Vitest `CreateTableModal.mysql.test.ts`:
    - `formats literal vs expression defaults accurately for MySQL 8 and MariaDB` (`'00123'`, `'NULL'`, `CURRENT_TIMESTAMP(6)`, `uuid()`, `C:\path\'quote`).
    - `does not drop and recreate untouched FULLTEXT, SPATIAL, prefix, or DESC indexes`.
    - `emits prefix length, DESC, and INVISIBLE vs IGNORED on index creation/modification`.
- **Kriteria selesai**:
  - [ ] Seluruh literal string dan `COMMENT` pada DDL MySQL/MariaDB di-escape menggunakan `quoteMySqlString` (aman terhadap `\` dan `'`).
  - [ ] Ekspresi `CURRENT_TIMESTAMP(n)` dan `(uuid())` tidak terbungkus kutip tunggal, sedangkan literal `'00123'` dan `'NULL'` tetap terbungkus kutip tunggal.
  - [ ] Indeks `FULLTEXT`, `SPATIAL`, ber-prefix `col(100)`, `DESC`, dan `INVISIBLE`/`IGNORED` tidak mengalami rebuild palsu saat properti lain diedit.

---

### MY-03 — Restore CLI (`mysql`/`mariadb`) mengabaikan opsi SSL/TLS dan membocorkan password lewat `MYSQL_PWD`
- **Kategori / Prio / Effort**: `BUG` / `P0` / `M`
- **Lokasi**:
  - `internal/services/schema_backup_service.go:1203-1242` (`RestoreDatabaseWithOptions` cabang `mysql`/`mariadb`)
  - `internal/services/schema_backup_service.go:599-630` (`BackupDatabaseWithOptions` cabang `mysql`/`mariadb`)
  - `internal/services/schema_backup_service.go:1612-1653` (`mysqlBackupSSLArgs`)
  - `internal/services/schema_backup_service.go:52-74` (`withSSHTunnel`)
- **Masalah**:
  1. **TLS tidak dipasang pada Restore CLI**: Berbeda dari `BackupDatabaseWithOptions` (`:626`), fungsi `RestoreDatabaseWithOptions` (`:1203-1210`) **sama sekali tidak memanggil `mysqlBackupSSLArgs`**!
     ```go
     // schema_backup_service.go:1204-1210
     args := []string{
         "--protocol=TCP",
         "-h", host,
         "-P", fmt.Sprintf("%d", port),
         "-u", conn.Username,
     }
     // mysqlBackupSSLArgs TIDAK dipanggil!
     ```
  2. **Kebocoran & inkompatibilitas `MYSQL_PWD`**: Baris `:1241` menaruh password di `cmd.Env = append(cmd.Env, "MYSQL_PWD="+conn.Password)`. Di Linux multi-user, environment proses dapat dibaca lewat `/proc/<pid>/environ`, dan **client resmi MySQL 9.0 telah menghapus dukungan `MYSQL_PWD`** sehingga restore selalu gagal autentikasi — padahal jalur backup (`:600-615`) sudah membuat file sementara `--defaults-extra-file` bermode `0600`.
  3. **Ketidakcocokan `mysqlBackupSSLArgs`, SSH tunnel, dan Unix socket**:
     - Saat `conn.SSLMode == ""` tanpa file sertifikat, `mysql_tls.go:34` mematikan TLS (`false`), tetapi `mysqlBackupSSLArgs` tidak mengirim flag apa pun sehingga `mysqldump` memakai default client; sebaliknya saat `conn.SSLMode == ""` **dengan** file sertifikat, `:1641` melewati `--ssl-ca`/`--ssl-cert`/`--ssl-key` karena `mode == ""`.
     - Saat SSH tunnel aktif + `SSLMode == "verify-identity"`, `withSSHTunnel` (`:71`) mengganti `conn.Host` menjadi `"127.0.0.1"`. Memanggil `mysqldump --ssl-mode=VERIFY_IDENTITY -h 127.0.0.1` mencocokkan sertifikat server terhadap `127.0.0.1` alih-alih nama host asli sehingga selalu ditolak!
     - Opsi `unixSocket` di `conn.OptionsJSON` diabaikan karena `--protocol=TCP` dipaksa keras di `:623` dan `:1204`.
- **Dampak**: Restore ke database produksi ber-mTLS atau `verify-identity` gagal atau berjalan tanpa verifikasi CA/hostname (rentan serangan MITM saat mengalirkan seluruh data produksi), password terekspos di tabel proses OS, restore gagal pada client MySQL 9.0+, dan backup/restore gagal total pada koneksi soket Unix maupun SSH tunnel + `verify-identity`.
- **Cara reproduksi**:
  1. Konfigurasikan koneksi MySQL/MariaDB dengan `SSLMode = "verify-ca"` + `SSLCAPath` + `SSLCertPath` + `SSLKeyPath` dan password non-kosong.
  2. Jalankan **Restore Database** memakai binary `mysql` / `mariadb` lokal (mis. client MySQL 9.0 atau server dengan `REQUIRE X509`).
  3. Koneksi ditolak karena sertifikat client tidak dikirim (dan pada client MySQL 9.0 ditolak `Access denied (using password: NO)` karena `MYSQL_PWD` diabaikan).
- **Langkah perbaikan**:
  1. Ekstrak helper bersama `writeMySQLDefaultsExtraFile(conn store.ConnectionConfig, section string) (path string, cleanup func(), err error)` (menggunakan section `[client]` agar berlaku untuk `mysqldump`, `mariadb-dump`, `mysql`, dan `mariadb`, dengan escape nilai string `.cnf` yang benar terhadap `"`, `\`, `#`, dan newline) dan gunakan baik di `BackupDatabaseWithOptions` maupun `RestoreDatabaseWithOptions`. Hapus penggunaan `MYSQL_PWD`.
  2. Panggil `mysqlBackupSSLArgs(conn, isMariaDBTool)` di `RestoreDatabaseWithOptions` persis seperti pada jalur backup (`--defaults-extra-file=...` harus tetap menjadi argumen pertama!).
  3. Perbaiki `mysqlBackupSSLArgs`:
     - Jika `SSLMode == ""` namun salah satu dari `SSLCAPath`/`SSLCertPath`/`SSLKeyPath` terisi, perlakukan `mode = "required"` (selaras dengan `mysql_tls.go:38`); jika `SSLMode == ""` tanpa file sertifikat, kirim `--ssl-mode=DISABLED` (MySQL) / `--skip-ssl` (MariaDB) atau sesuaikan setelah `MY-17`.
     - Deteksi kapabilitas binary secara akurat berdasarkan nama/output `--version` binary (`mariadb-dump` / `mariadb` memakai `--ssl-verify-server-cert` / `--ssl`, sedangkan `mysqldump` / `mysql` MySQL 8+ memakai `--ssl-mode=...`).
     - Untuk kombinasi SSH tunnel + `verify-identity`, simpan `originalHost` sebelum `withSSHTunnel` menimpa `conn.Host = "127.0.0.1"`; karena CLI `mysql` memverifikasi CN/SAN terhadap nilai `-h`, turunkan ke `VERIFY_CA` hanya jika user menyetujui atau dokumentasikan batasan CLI terhadap tunnel lokal (berbeda dengan Go driver di `mysql_tls.go:100` yang dapat menyetel `tlsCfg.ServerName = originalHost` secara terpisah dari alamat dial TCP `127.0.0.1`).
  4. Baca `unixSocket` dari `conn.OptionsJSON`: bila terisi dan `!conn.SSHEnabled`, gunakan `--protocol=SOCKET --socket=<path>` sebagai pengganti `--protocol=TCP -h ... -P ...`.
- **Test yang harus ditambah**:
  - Unit test di `internal/services/schema_backup_service_mysql_test.go`:
    - `TestMySQLRestoreArgs_IncludesDefaultsFileAndSSL`: memastikan argumen pertama `--defaults-extra-file=...`, `MYSQL_PWD` tidak ada di `cmd.Env`, dan flag `--ssl-mode=VERIFY_CA` / `--ssl-ca` / `--ssl-cert` / `--ssl-key` hadir pada `mysql` maupun `mariadb`.
    - `TestWriteMySQLDefaultsExtraFile_EscapesSpecialPassword`: password berisi `#`, `"`, `\`, dan spasi ditulis aman dengan izin file `0600`.
    - `TestMySQLBackupRestoreArgs_UnixSocket`: memastikan `--protocol=SOCKET` dan `--socket=...` dipakai ketika `unixSocket` aktif tanpa SSH.
- **Kriteria selesai**:
  - [ ] `RestoreDatabaseWithOptions` tidak lagi memakai `MYSQL_PWD` dan menggunakan `--defaults-extra-file` bermode `0600`.
  - [ ] Seluruh mode SSL (`disable`, `preferred`, `required`, `verify-ca`, `verify-identity`) dan sertifikat mTLS diteruskan secara konsisten baik saat backup maupun restore.
  - [ ] Koneksi MySQL/MariaDB berbasis `unixSocket` dapat melakukan backup dan restore CLI.

---

### MY-04 — Backup/Restore SQL portabel & Export `sql_insert` merusak kolom biner, gagal pada generated column, dan salah mem-parsing dump
- **Kategori / Prio / Effort**: `BUG` / `P0` / `M`
- **Lokasi**:
  - `internal/services/backup_tools.go:621-697` (`formatSQLValue`, `escapeSQLString`)
  - `internal/services/backup_tools.go:846-1044` (`backupDatabaseNativeSQL`)
  - `internal/services/backup_tools.go:1179-1486` (`streamSQLStatements`, `restoreDatabaseNativeSQL`)
  - `internal/services/export_service.go:824-835` (`ExportToFile` cabang `sql_insert`)
  - *(Untuk perbaikan parser/formatter umum lintas-driver di `backup_tools.go`, lihat `plan_shared.md`; bagian di bawah merinci dampak & penanganan spesifik MySQL/MariaDB.)*
- **Masalah**:
  1. **Korupsi data `BINARY`/`VARBINARY`/`BLOB`/`GEOMETRY` menjadi string `'0x...'`**: Ketika tombol "Download Backup Tools" dipakai, DHub memasang skrip wrapper `DHUB_PORTABLE_BACKUP_TOOL_V1` (`backup_tools.go:331-349`) yang menjalankan `backupDatabaseNativeSQL`. Baik `drv.Execute` maupun `drv.StreamQuery` telah menormalisasi `[]byte` kolom biner menjadi `string` `"0xdeadbeef"` melalui `mysqlmeta.FormatRead` (`internal/driver/executor.go:147`). Saat nilai tersebut masuk ke `formatSQLValue` (`backup_tools.go:664`), ia jatuh ke cabang `default` (`string`, bukan `[]byte`!) sehingga ditulis sebagai `'0xdeadbeef'` (string teks 10 karakter!) alih-alih literal hex `0xdeadbeef`. Bug yang persis sama terjadi pada fitur **Export → SQL INSERT** (`export_service.go:828`), padahal banner UI di `ExportModal.tsx:219` mengklaim menggunakan literal hex `0x...`.
  2. **Generated columns (`VIRTUAL` / `STORED`) membuat hasil backup tidak bisa di-restore**: `backupDatabaseNativeSQL` (`:918-960`) menjalankan `SELECT *` dan memasukkan seluruh kolom ke daftar `INSERT INTO tbl (...) VALUES (...)`. MySQL & MariaDB menolak nilai eksplisit untuk generated column dengan `Error 3105: The value specified for generated column '...' in table '...' is not allowed`.
  3. **Parser restore `streamSQLStatements` (`:1179-1486`) merusak sintaks MySQL/MariaDB**:
     - Tidak mengenali komentar baris `#` milik MySQL: tanda petik tunggal di dalam `# data user's backup` mengaktifkan `inSingleQuote` dan menggabungkan/merusak sisa file dump!
     - Tidak menangani escape backslash `\"` di dalam `"..."` (`inDoubleQuote` di `:1307-1319`).
     - Menganggap `--1` (tanpa spasi setelah `--`) sebagai komentar baris.
     - Membuang executable comment khusus MariaDB `/*M!100300 ... */` sebagai komentar biasa (`:1341-1352`), padahal `mariadb-dump` menaruh atribut sequence/charset/page_compressed di dalam `/*M!...*/`.
  4. **Paginasi `LIMIT 2000 OFFSET n` tanpa snapshot konsisten (`:890-907`)**: Setiap batch diambil lewat query terpisah di `metaPool` tanpa `START TRANSACTION WITH CONSISTENT SNAPSHOT` dan tanpa `ORDER BY`, serta tidak mengekspor `Sequences` MariaDB, `Routines`, maupun `Events` walau opsi dicentang.
- **Dampak**: Kehilangan/korupsi data biner secara diam-diam pada setiap backup portabel dan ekspor SQL INSERT, kegagalan total restore pada tabel bergenerated column, dan rusaknya restore file hasil `mysqldump`/`mariadb-dump` yang memuat komentar `#` atau `/*M!...*/`.
- **Cara reproduksi**:
  1. Buat tabel:
     ```sql
     CREATE TABLE items (
       id INT PRIMARY KEY,
       raw_hash BINARY(4) NOT NULL,
       price DECIMAL(10,2) NOT NULL,
       price_with_tax DECIMAL(10,2) GENERATED ALWAYS AS (price * 1.11) STORED
     );
     INSERT INTO items (id, raw_hash, price) VALUES (1, 0xDEADBEEF, 100.00);
     ```
  2. Ekspor tabel dengan **Export → SQL INSERT** (atau jalankan **Backup Database** menggunakan portable backup tool).
  3. File SQL berisi `INSERT INTO \`items\` (\`id\`, \`raw_hash\`, \`price\`, \`price_with_tax\`) VALUES (1, '0xdeadbeef', 100.00, 111.00);`.
  4. Saat di-restore ke MySQL/MariaDB: gagal `Error 3105` pada `price_with_tax`, dan bila kolom generated dihapus pun `'0xdeadbeef'` gagal `Error 1406: Data too long for column 'raw_hash'` (10 byte ASCII vs `BINARY(4)`).
- **Langkah perbaikan**:
  1. Buat fungsi formatter khusus dialek MySQL `formatMySQLDumpValue(colType string, val any) string` (memanfaatkan `sqlfmt.MySQLString` di `internal/driver/sqlfmt/mysql.go:22` untuk string agar `\0`, `\r`, `\n`, `\Z`, `\\`, `\'` ikut ter-escape!):
     - Jika `mysqlmeta.IsBinaryType(colType)` dan `val` berupa `string` berawalan `"0x"` dengan digit hex valid: keluarkan langsung tanpa tanda kutip (`0xdeadbeef`, atau `_binary ''` jika `"0x"` kosong).
     - Jika `colType` adalah `"bit"`: keluarkan integer/bit literal tanpa kutip (`b'...'` atau angka).
  2. Pada `backupDatabaseNativeSQL` untuk MySQL/MariaDB:
     - Saring keluar kolom yang memiliki `col.IsGenerated == true` (`VIRTUAL GENERATED` / `STORED GENERATED` dari `GetTableStructure`) dari daftar kolom `SELECT` dan `INSERT INTO`.
     - Gunakan satu koneksi bertransaksi `SET SESSION TRANSACTION ISOLATION LEVEL REPEATABLE READ; START TRANSACTION WITH CONSISTENT SNAPSHOT;` bila `opts.SingleTransaction` aktif, dan alirkan baris memakai `StreamQuery` (tanpa loop `OFFSET`).
     - Sertakan DDL `SEQUENCE` (MariaDB), `PROCEDURE`/`FUNCTION` (`opts.IncludeRoutines`), dan `EVENT` (`opts.IncludeEvents`) menggunakan `GetObjectDDL` dengan pembungkus `DELIMITER ;;`.
  3. Pada `streamSQLStatements` untuk dialek `mysql`/`mariadb` (lihat juga `plan_shared.md`): dukung komentar `#` sampai akhir baris, wajibkan whitespace/kontrol setelah `--`, tangani `\"` di dalam `"..."`, dan pertahankan `/*M!...*/` / `/*m!...*/` sama seperti `/*!...*/`.
- **Test yang harus ditambah**:
  - `internal/services/backup_tools_mysql_test.go`:
    - `TestFormatMySQLDumpValue_BinaryHexAndEscapes`: menguji `BINARY(4)` `"0xdeadbeef"` → `0xdeadbeef`, `"0x"` → `_binary ''`, string berisi `\n`, `\0`, `\`, `'` → ter-escape via `sqlfmt.MySQLString`.
    - `TestStreamSQLStatements_MySQLHashCommentsAndMariaDBExecComments`: menguji `# user's comment`, `--1`, `"a\"b;c"`, dan `/*M!100600 ... */`.
    - Test integrasi di `mysqlsuite` untuk round-trip portable backup & restore tabel dengan `BINARY(16)` + kolom `GENERATED ALWAYS AS (...) VIRTUAL/STORED`.
- **Kriteria selesai**:
  - [ ] Export `sql_insert` dan portable backup menulis kolom `BINARY`/`VARBINARY`/`BLOB`/`GEOMETRY` sebagai literal hex `0x...` tanpa kutip.
  - [ ] Tabel dengan kolom `VIRTUAL`/`STORED GENERATED` berhasil di-backup dan di-restore tanpa `Error 3105`.
  - [ ] File dump yang memuat komentar `#` ber-apostrof, string `"a\"b;c"`, dan `/*M!...*/` ter-restore utuh tanpa salah potong statement.

---

### MY-05 — Bypass mode Read-Only lewat executable comment MariaDB (`/*m!...*/` / `/*M!...*/` + `INTO OUTFILE`) dan `EXPLAIN ANALYZE` DML
- **Kategori / Prio / Effort**: `BUG` / `P0` / `S`
- **Lokasi**:
  - `internal/driver/splitter.go:72-84` (`executableCommentLen`)
  - `internal/driver/splitter.go:1021-1097` (`IsReadOnlySafeQueryForDialect`)
  - `internal/driver/mysqlconn/mysqlconn.go:57-70` (`initConnector.Connect`)
  - *(Untuk arsitektur umum validator di `splitter.go`, lihat `plan_shared.md`; bagian ini menangani celah spesifik dialek MySQL & MariaDB.)*
- **Masalah**:
  1. **Bypass `/*m!...*/` dan koneksi MariaDB via driver `"mysql"`**: Di `splitter.go:74-84`:
     ```go
     func executableCommentLen(runes []rune, i int, isMySQLFamily, isMariaDB bool) int {
         // ...
         if isMariaDB && i+3 < len(runes) && runes[i+2] == 'M' && runes[i+3] == '!' {
             return 4
         }
         return 0
     }
     ```
     - Parser leksikal server MariaDB (`sql_lex.cc`) mengeksekusi baik `/*M!...*/` maupun huruf kecil `/*m!...*/`! Karena pemeriksaan di atas peka huruf besar (`'M'`), payload `SELECT * FROM users /*m! INTO OUTFILE '/tmp/leak.csv' */` pada driver `"mariadb"` dianggap komentar biasa oleh `sanitizeSQL` (`hasExec = false`), lolos `IsReadOnlySafeQueryForDialect`, lalu **dieksekusi oleh MariaDB** — dan `SET SESSION TRANSACTION READ ONLY` di server **mengizinkan `SELECT ... INTO OUTFILE`**!
     - Lebih umum lagi, banyak pengguna menghubungkan server MariaDB memakai pilihan driver `"MySQL"` (`isMariaDB == false`), sehingga huruf besar `/*M! INTO OUTFILE '/tmp/leak.csv' */` pun lolos 100%!
  2. **`EXPLAIN ANALYZE` / `ANALYZE FORMAT=JSON` pada `REPLACE` tanpa `INTO`**: Di MySQL/MariaDB kata `INTO` pada `REPLACE` bersifat opsional (`REPLACE users VALUES (1, 'admin')`). Pernyataan `EXPLAIN ANALYZE REPLACE users VALUES (1, 'admin')` (MySQL 8.0) atau `ANALYZE FORMAT=JSON REPLACE users VALUES (1, 'admin')` (MariaDB) diawali kata baca yang diizinkan (`EXPLAIN` / `ANALYZE FORMAT`) dan **benar-benar mengeksekusi DML di server**, sementara kata `"REPLACE"` belum masuk daftar blokir `containsStandaloneWord` (`:1074-1090`)! (Koneksi server-side `TRANSACTION READ ONLY` menahan tabel InnoDB reguler, tetapi **tidak** menahan tabel `TEMPORARY`, dan validator client diuji sebagai batas pertahanan pertama).
  3. **Kata kunci & fungsi pengunci di mode Read-Only**: Kata `"HANDLER"`, `"DO"`, `"LOCK"`, `"UNLOCK"`, `"FLUSH"`, `"RESET"`, `"PURGE"`, `"INSTALL"`, `"UNINSTALL"`, `"BINLOG"`, `"PREPARE"`, `"DEALLOCATE"` serta fungsi pengunci global `GET_LOCK` / `RELEASE_LOCK` / `RELEASE_ALL_LOCKS` belum diblokir pada koneksi read-only.
- **Dampak**: Koneksi yang ditandai **Read-Only** dapat mengeksfiltrasi/menulis file di server MariaDB lewat `INTO OUTFILE` di dalam `/*m!...*/` atau `/*M!...*/`, mengeksekusi `REPLACE` pada tabel temporary lewat `EXPLAIN ANALYZE`, atau menahan advisory lock produksi lewat `SELECT GET_LOCK('job_lock', 3600)`.
- **Cara reproduksi**:
  1. Buka koneksi MariaDB dengan opsi **Read-Only = ON**.
  2. Jalankan:
     ```sql
     SELECT 1 /*m! INTO OUTFILE '/tmp/dhub_ro_bypass.txt' */;
     ```
  3. `ValidateReadOnlyScript("mariadb", ...)` mengembalikan `nil` (tidak diblokir di DHub) dan query diteruskan ke server MariaDB.
- **Langkah perbaikan**:
  1. Di `executableCommentLen` (`splitter.go:72-84`), kenali `/*!`, `/*M!`, dan `/*m!` untuk **semua** dialek `isMySQLFamily` (`mysql` maupun `mariadb`):
     ```go
     if !isMySQLFamily || i+2 >= len(runes) || runes[i] != '/' || runes[i+1] != '*' {
         return 0
     }
     if runes[i+2] == '!' {
         return 3
     }
     if i+3 < len(runes) && (runes[i+2] == 'M' || runes[i+2] == 'm') && runes[i+3] == '!' {
         return 4
     }
     return 0
     ```
     Ini 100% aman untuk MySQL murni (yang menganggap `/*M!...*/` komentar biasa; menolaknya di mode read-only justru melindungi server MariaDB yang dihubungkan lewat driver `"mysql"`).
  2. Tambahkan `"REPLACE"`, `"HANDLER"`, `"DO"`, `"LOCK"`, `"UNLOCK"`, `"FLUSH"`, `"RESET"`, `"PURGE"`, `"INSTALL"`, `"UNINSTALL"`, `"BINLOG"`, `"PREPARE"`, `"DEALLOCATE"`, `"GET_LOCK"`, `"RELEASE_LOCK"`, `"RELEASE_ALL_LOCKS"` ke pemeriksaan `IsReadOnlySafeQueryForDialect` untuk keluarga MySQL/MariaDB.
  3. Untuk `EXPLAIN ANALYZE ...` (MySQL) dan `ANALYZE [FORMAT=...] ...` (MariaDB), pastikan kata kerja target setelah `EXPLAIN [ANALYZE] [FORMAT=...]` hanya boleh `SELECT`, `WITH`, `TABLE`, atau `VALUES`.
- **Test yang harus ditambah**:
  - Tambahkan ke `internal/driver/splitter_mysql_test.go`:
    - `SELECT 1 /*m! INTO OUTFILE '/tmp/x' */` pada `"mariadb"` dan `"mysql"` → wajib ditolak `ValidateReadOnlyScript`.
    - `SELECT 1 /*M! INTO OUTFILE '/tmp/x' */` pada `"mysql"` → wajib ditolak `ValidateReadOnlyScript`.
    - `EXPLAIN ANALYZE REPLACE t VALUES (1)` dan `ANALYZE FORMAT=JSON REPLACE t VALUES (1)` → wajib ditolak.
    - `SELECT GET_LOCK('prod', 60)` → wajib ditolak pada dialek `"mysql"` & `"mariadb"`.
- **Kriteria selesai**:
  - [ ] Baik `/*!`, `/*M!`, maupun `/*m!` ditolak oleh `IsReadOnlySafeQueryForDialect` pada kedua driver (`mysql` dan `mariadb`).
  - [ ] `EXPLAIN ANALYZE` / `ANALYZE FORMAT=JSON` hanya mengizinkan target query baca (`SELECT`/`WITH`/`TABLE`) pada mode read-only.
  - [ ] Fungsi advisory lock `GET_LOCK` dan statement `REPLACE`/`HANDLER`/`DO`/`LOCK`/`FLUSH` tertolak di `ValidateReadOnlyScript`.

---

### MY-06 — Kebocoran state sesi (`USE`, `@var`, `TEMPORARY TABLE`, `LOCK TABLES`) di `sessionPool` & desinkronisasi DB pada transaksi manual
- **Kategori / Prio / Effort**: `BUG` / `P1` / `M`
- **Lokasi**:
  - `internal/driver/mysqlsession/session.go:186-201` (`CloseSession`)
  - `internal/driver/mysqlsession/session.go:226-258` (`getOrCreateSession`, LRU eviction)
  - `internal/driver/mysqlsession/session.go:287-294, 327-387` (`newTabSession`, `Execute`, `executePooled`, `StreamQuery`)
  - `internal/services/query_service.go:148-175, 298-367` (`ExecuteQuery` cabang `activeTxSession != nil`, `BeginTransaction`)
  - *(Untuk alur umum `activeTxSession` di `query_service.go`, lihat juga `plan_shared.md`.)*
- **Masalah**:
  1. **Salah database & kebocoran state saat koneksi didaur ulang `sessionPool`**: Saat tab ditutup (`CloseSession` di `:199`) atau dieviksi LRU (`:256`), `sess.conn.Close()` tidak menutup soket TCP melainkan mengembalikannya ke `m.sessionPool` (`MaxIdleConns = 2`). Di `go-sql-driver/mysql@v1.10.1` (`connection.go:779`), `ResetSession` **tidak mengirim `COM_RESET_CONNECTION`**. Jika Tab 1 menjalankan `USE db_staging; SET SESSION foreign_key_checks = 0; SET @secret = 'xyz';` lalu ditutup, kemudian Tab 2 dibuka, `newTabSession` (`:291`) menginisialisasi `sess.currentDB = m.defaultDB` (mis. `"db_prod"`), padahal koneksi fisik di `sessionPool` masih aktif di `"db_staging"`! Ketika Tab 2 menjalankan query untuk `"db_prod"`, baris `:327` mengecek `if targetDB != "" && targetDB != sess.currentDB` → **`false`**, sehingga `USE db_prod` **dilewati** dan query Tab 2 dieksekusi terhadap `"db_staging"` dengan `foreign_key_checks = 0`!
  2. **Koneksi kotor di `metaPool` saat `m.defaultDB == ""`**: Koneksi MySQL/MariaDB sering disimpan dengan `databaseName` kosong agar menampilkan seluruh database (`ConnectionDialog.tsx:1008`). Pada `executePooled` (`:376-383`) dan `StreamQuery` (`:149-156`), `USE req.Database` dijalankan di `metaPool`, lalu `if m.defaultDB != ""` bernilai `false` sehingga database tetap menempel pada koneksi pool metadata.
  3. **Transaksi manual memotong `mysqlsession.Manager`**: Di `query_service.go:172`, ketika `activeTxSession != nil`, query dieksekusi langsung lewat `driver.ExecuteStatementsWithDialect(ctx, activeTxSession.Tx, req, drvDialect)` tanpa melewati `mysqlsession.Manager.Execute`. Akibatnya:
     - Mengganti dropdown database (`req.Database`) saat transaksi manual terbuka tidak menjalankan `USE` pada koneksi transaksi.
     - Menjalankan `USE db2;` di worksheet saat transaksi terbuka tidak memperbarui `sess.currentDB` maupun `res.ActiveDatabase`, sehingga setelah `COMMIT` pelacakan `sess.currentDB` menjadi salah!
  4. **Pool starvation jika semua sesi `inTx == true`**: Jika 16 tab memiliki `inTx == true`, loop eviksi di `:235-248` tidak menemukan kandidat (`oldestID == ""`), namun tetap memanggil `m.newTabSession(ctx)` hingga batas `MaxOpenConns = 20` habis dan tab ke-21 menggantung selama 5 menit.
- **Dampak**: Eksekusi `UPDATE`/`DELETE`/`DROP` pada database yang salah setelah menutup dan membuka tab baru, kebocoran `foreign_key_checks=0`/`sql_mode`/`@user_var`/`TEMPORARY TABLE`/`LOCK TABLES` antar tab, perilaku `USE` yang rusak di tengah transaksi manual, atau aplikasi membeku saat banyak tab menahan transaksi.
- **Cara reproduksi**:
  1. Hubungkan ke MySQL/MariaDB dengan `DatabaseName = "db_a"` (buat juga `db_b`).
  2. Di Tab 1, pilih `db_b` pada dropdown worksheet, jalankan `SELECT DATABASE();` (mengembalikan `db_b`), lalu tutup Tab 1.
  3. Buka Tab 2 baru (dropdown default `db_a`), jalankan `SELECT DATABASE();`.
  4. Karena `sessionPool` mendaur ulang koneksi idle dari Tab 1 dan `sess.currentDB` di Tab 2 disetel `"db_a"`, `USE db_a` dilewati dan `SELECT DATABASE()` mengembalikan **`db_b`**!
- **Langkah perbaikan**:
  1. Matikan caching koneksi idle pada `sessionPool`: setel `sessionPool.SetMaxIdleConns(0)` di `mysqlsession.NewManager` (`session.go:74`)! Pembuatan tab baru adalah aksi interaktif manusia (jarang, ~1x per tab), sehingga menutup koneksi TCP saat tab ditutup/dieviksi menjamin server MySQL/MariaDB langsung membersihkan 100% `@vars`, `SET SESSION`, `TEMPORARY TABLE`, `LOCK TABLES`, transaksi gantung, dan state `USE` tanpa biaya tambahan pada query berikutnya. Untuk `SessionReset` eksplisit pada tab yang sama, buang `sess.conn` dengan menutupnya (yang kini langsung menutup TCP karena `MaxIdleConns=0`) dan buat `newTabSession` segar.
  2. Pada `newTabSession` (`:287`), jika `m.defaultDB != ""` pastikan koneksi baru sudah berada di `m.defaultDB` (atau selalu setel `currentDB: m.defaultDB` yang kini terjamin akurat karena `MaxIdleConns=0` selalu membuka koneksi baru dengan `DBName = m.defaultDB`).
  3. Pada `getOrCreateSession` (`:235-251`), bila `len(m.sessions) >= m.maxSessions` dan `oldestID == ""` (semua sesi sedang `inTx`), kembalikan error eksplisit yang ramah pengguna: `"batas maksimum tab bertransaksi aktif (16) tercapai; lakukan COMMIT atau ROLLBACK pada tab lain terlebih dahulu"` alih-alih menggantung di pool.
  4. Untuk transaksi manual di `query_service.go`: teruskan `req` melalui metode `ExecuteInSessionTx` pada `mysqlsession.Manager` (atau panggil `sess.conn` melalui `Manager.Execute` karena `sql.Tx` di atas `sql.Conn` sudah mengikat koneksi yang sama, atau sinkronkan `USE req.Database` + `extractUseDatabase` ke state sesi `Manager`).
- **Test yang harus ditambah**:
  - Unit test di `internal/driver/mysqlsession/session_test.go` menggunakan fake `sql/driver.Connector`:
    - `TestSessionManager_CloseTabDoesNotLeakDatabaseOrVars`: Tab 1 `USE db_b` → `CloseSession` → Tab 2 `targetDB = db_a` memastikan koneksi segar dibuka (bukan bekas `db_b`).
    - `TestSessionManager_EvictionSkipsInTxAndFailsFastWhenAllInTx`: 16 tab `inTx=true`, tab ke-17 langsung mengembalikan error tanpa deadlock.
    - `TestSessionManager_ManualTxTracksDatabaseSwitch`: `BeginSessionTx` → `USE db_b` → `Commit` → query berikutnya ke `db_a` tetap mengirim `USE db_a`.
- **Kriteria selesai**:
  - [ ] Menutup tab atau me-reset sesi benar-benar menutup koneksi sesi lama (`sessionPool.SetMaxIdleConns(0)`), tanpa kebocoran `USE`, `@var`, `TEMPORARY TABLE`, atau `LOCK TABLES`.
  - [ ] Pergantian database (baik lewat dropdown maupun statement `USE`) selama transaksi manual tetap tersinkronisasi dengan `sess.currentDB` dan `res.ActiveDatabase`.
  - [ ] Saat seluruh slot sesi menahan transaksi terbuka, permintaan sesi baru langsung gagal cepat dengan pesan jelas (tidak menggantung 5 menit).

---

### MY-07 — Map tipe kolom case-sensitive di `mysqlmeta`, kegagalan impor JSON bersarang, dan absennya tipe `VECTOR` MySQL 9.0 di `IsBinaryType`
- **Kategori / Prio / Effort**: `BUG` / `P1` / `S`
- **Lokasi**:
  - `internal/driver/mysqlmeta/mysqlmeta.go:151-269` (`IsBinaryType`, `FormatRead`, `ConvertForWrite`, `LoadColumnTypes`, `ConvertRow`)
  - `internal/services/export_service.go:1118, 1162` (`importJSONToTable`, `importJSONLToTable`)
- **Masalah**:
  1. **Lookup nama kolom peka huruf besar/kecil**: Nama kolom di MySQL & MariaDB selalu *case-insensitive*. `LoadColumnTypes` (`:251`) menyimpan `types[name] = strings.ToLower(dt)` memakai nama asli dari `information_schema.columns` (mis. `"id"`, `"payload"`), lalu `ConvertRow` (`:264`) memanggil `ConvertForWrite(types[k], v)` secara case-sensitive. Jika pengguna mengedit hasil query `SELECT ID, Payload FROM files` (di mana `App.tsx:1197` meneruskan nama kolom hasil query `"ID"` dan `"Payload"`), `types["ID"]` bernilai `""`! Akibatnya nilai hex `"0xdeadbeef"` tidak didekode menjadi `[]byte`, melainkan dikirim sebagai string ASCII `'0xdeadbeef'` — memicu `ErrRowChanged` pada PK biner atau merusak isi kolom `BINARY`/`BLOB`.
  2. **Impor file JSON/JSONL bersarang ke kolom `JSON` gagal crash**: Di `export_service.go:1118` dan `:1162`, objek/array JSON bersarang dibaca sebagai `map[string]any` atau `[]any`. `ConvertForWrite("json", v)` (`mysqlmeta.go:228`) mengembalikan `v` tanpa perubahan, lalu `database/sql` langsung menolak dengan `sql: converting argument $2 type: unsupported type map[string]interface {}, a map`.
  3. **Tipe `VECTOR` MySQL 9.0 merusak UTF-8**: Di `go-sql-driver/mysql@v1.10.1/fields.go:116`, kolom `VECTOR` MySQL 9.0 melaporkan `DatabaseTypeName() == "VECTOR"` dengan payload byte biner IEEE-754 little-endian (`float32`). Karena `"VECTOR"` belum ada di `IsBinaryType` (`mysqlmeta.go:151-158`), `executor.go:166` melakukan `string(b)` mentah yang menghasilkan karakter UTF-8 rusak `\ufffd` pada serialisasi JSON ke Wails.
  4. **Literal `BIT` berbentuk `b'101'` / `0b101` ditolak**: `ConvertForWrite` cabang `"bit"` (`:190-200`) hanya memanggil `strconv.ParseUint(t, 10, 64)` sehingga menolak format standar MySQL `b'1'` atau `0b101`.
- **Dampak**: Edit grid gagal atau merusak data biner bila huruf besar/kecil kolom di `SELECT` berbeda dari definisi tabel, impor file JSON/JSONL dengan objek/array gagal total pada MySQL & MariaDB, dan `SELECT` tabel berkolom `VECTOR` di MySQL 9.0 menghasilkan string korup.
- **Cara reproduksi**:
  1. Buat tabel `CREATE TABLE bin_test (id BINARY(4) PRIMARY KEY, note VARCHAR(20)); INSERT INTO bin_test VALUES (0x01020304, 'awal');`.
  2. Di SQL Worksheet jalankan `SELECT ID, Note FROM bin_test;`, ubah sel `Note` menjadi `'baru'`, lalu klik **Save / Apply Changes**.
  3. `ApplyChanges` gagal dengan `row changed or missing (matched 0 rows, expected 1)` karena `WHERE ID = '0x01020304'` membandingkan string 10 byte dengan `BINARY(4)`.
- **Langkah perbaikan**:
  1. Normalisasi key map di `LoadColumnTypes` (`mysqlmeta.go:251`) menjadi `types[strings.ToLower(name)] = strings.ToLower(dt)`, dan di `ConvertRow` (`:264`) gunakan `types[strings.ToLower(k)]`! (Perhatikan juga MariaDB di mana kolom `JSON` disimpan sebagai `LONGTEXT` dengan `CHECK (json_valid(...))`: di `LoadColumnTypes` atau `ConvertForWrite`, bila `v` bertipe `map[string]any` atau `[]any`, marshal ke JSON `string` bahkan untuk kolom `LONGTEXT`/`TEXT`/`VARCHAR`/`JSON`!).
  2. Pada `ConvertForWrite`:
     - Jika `v` bertipe `map[string]any` atau `[]any` (terlepas apakah `colType` `"json"` di MySQL atau `"longtext"` di MariaDB): jalankan `json.Marshal(v)` dan kembalikan `string(b)`. Jika `colType == "json"` dan `v` berupa `string`, validasi dengan `json.Valid([]byte(v))` agar pesan error jelas.
     - Pada cabang `"bit"`, dukung awalan `b'...'` / `B'...'` dan `0b...` / `0B...` dengan `strconv.ParseUint(..., 2, 64)` di samping angka desimal.
  3. Untuk `VECTOR` MySQL 9.0 (`colType == "vector"`): di `FormatRead`, dekode slice `[]byte` kelipatan 4 byte (little-endian IEEE-754 `math.Float32frombits`) menjadi format teks resmi MySQL `[0.1,0.2,...]` (atau fallback `"0x..."` bila panjang bukan kelipatan 4), dan di `ConvertForWrite("vector", ...)` dukung penulisan balik array teks `"[0.1, 0.2]"` menjadi byte little-endian `float32` maupun `"0x..."`!
- **Test yang harus ditambah**:
  - Tambahkan ke `internal/driver/mysqlmeta/mysqlmeta_test.go`:
    - `TestConvertRow_CaseInsensitiveColumnLookup`: `types` berisi `"id": "binary"`, input row `"ID": "0x01020304"` → didekode menjadi `[]byte{1, 2, 3, 4}`.
    - `TestConvertForWrite_JSONMapAndSlice`: `map[string]any{"a": 1}` pada `colType = "json"` (MySQL) dan `"longtext"` (MariaDB) menghasilkan `'{"a":1}'`.
    - `TestConvertForWrite_BitBinaryLiterals`: `"b'101'"`, `"0b101"`, `"5"` semuanya menghasilkan `[]byte{5}`.
    - `TestFormatReadAndWrite_MySQL9Vector`: 8 byte float32 `[1.5, -2.25]` round-trip ke `"[1.5,-2.25]"` dan kembali ke 8 byte identik.
- **Kriteria selesai**:
  - [ ] `LoadColumnTypes` dan `ConvertRow` mencocokkan nama kolom secara case-insensitive (`strings.ToLower`).
  - [ ] Impor JSON/JSONL dengan objek/array bersarang ke kolom `JSON` MySQL maupun MariaDB berhasil tanpa error tipe argumen.
  - [ ] Nilai `BIT` berformat `b'101'`/`0b101` dan kolom `VECTOR` MySQL 9.0 terbaca serta tertulis tanpa korupsi.

---

### MY-08 — `formatSqlLiteral` di DataGrid tidak meng-escape backslash `\`, mengutip literal hex biner, dan memakai `VALUES(col)` yang usang
- **Kategori / Prio / Effort**: `BUG` / `P1` / `S`
- **Lokasi**:
  - `frontend/src/components/grid/gridFormatters.ts:20-48` (`formatSqlLiteral`)
  - `frontend/src/components/grid/gridFormatters.ts:481, 494` (`buildUpdateSql`)
  - `frontend/src/components/grid/gridFormatters.ts:744, 765, 777, 920-945` (`formatRowsForCopy` cabang `sql_insert`, `sql_update`, `sql_upsert`)
  - *(Untuk tanda tangan fungsi bersama di `gridFormatters.ts`, lihat `plan_shared.md`.)*
- **Masalah**:
  1. **Backslash `\` tidak di-escape untuk MySQL/MariaDB**: Di `formatSqlLiteral` (`:44-47`), penggandaan `\` hanya dilakukan untuk `driver === 'clickhouse'`, dan pemanggil di `:481, :744, :765, :920` bahkan **tidak meneruskan parameter `driver`**! Pada mode default MySQL & MariaDB (`NO_BACKSLASH_ESCAPES` mati), menyalin baris berisi `C:\Users\admin\` sebagai SQL INSERT/UPDATE menghasilkan `'C:\Users\admin\''` — backslash terakhir meng-escape tanda petik penutup sehingga menimbulkan syntax error atau SQL injection saat ditempel dan dijalankan di worksheet!
  2. **Kolom biner dikutip sebagai string**: Nilai `"0xdeadbeef"` dari kolom `BINARY`/`VARBINARY`/`BLOB`/`GEOMETRY` tidak dikenali sebagai tipe biner sehingga menghasilkan `'0xdeadbeef'` alih-alih `0xdeadbeef`.
  3. **Sintaks `VALUES(col)` usang di MySQL 8.0.20+**: Cabang `sql_upsert` (`:937-944`) menghasilkan `ON DUPLICATE KEY UPDATE col = VALUES(col)` yang menimbulkan `Warning 1287: 'VALUES function' is deprecated and will be removed in a future release` di MySQL 8.0.20+ / 8.4.
- **Dampak**: Fitur **Copy as SQL INSERT / UPDATE / UPSERT / WHERE IN** menghasilkan SQL rusak atau berbahaya ketika data memuat karakter `\` (seperti path Windows, regex, atau teks JSON ter-escape) maupun kolom biner, serta membanjiri warning pada MySQL 8.0/8.4.
- **Cara reproduksi**:
  1. Jalankan `SELECT 'C:\\temp\\' AS folder, _binary 0xABCD AS raw_bin;` pada koneksi MySQL/MariaDB.
  2. Klik kanan baris di DataGrid → **Copy Row as → SQL INSERT**.
  3. Clipboard berisi `INSERT INTO \`table\` (\`folder\`, \`raw_bin\`) VALUES ('C:\temp\'', '0xabcd');` — gagal sintaks saat dijalankan!
- **Langkah perbaikan**:
  1. Teruskan parameter `driver` ke **seluruh** pemanggilan `formatSqlLiteral` di `gridFormatters.ts` (`buildUpdateSql`, `sql_insert`, `sql_update`, `sql_upsert`, `sql_in`).
  2. Di `formatSqlLiteral(val, dataType, driver)`:
     - Untuk `driver === 'mysql' || driver === 'mariadb'`:
       - Jika `dataType` bertipe biner (`/\b(binary|varbinary|tinyblob|mediumblob|longblob|blob|geometry|point|linestring|polygon)\b/i`) dan `str` cocok `/^0x[0-9a-fA-F]*$/`: kembalikan `str === '0x' ? "_binary ''" : str`.
       - Untuk string lainnya, gunakan pengutipan lengkap MySQL (`\` → `\\`, `'` → `''`, `\0` → `\\0`, `\r` → `\\r`, `\n` → `\\n`, `\x1a` → `\\Z`) selaras dengan `sqlfmt.MySQLString` di backend!
  3. Pada cabang `sql_upsert` (`:937-944`), bedakan `mysql` vs `mariadb`:
     - Untuk `mariadb`: tetap gunakan `ON DUPLICATE KEY UPDATE col = VALUES(col)` (MariaDB tidak mendukung sintaks `AS new` milik MySQL 8.0.19+).
     - Untuk `mysql` (default MySQL 8.0+): gunakan `INSERT INTO \`t\` (...) VALUES (...) AS \`new_row\` ON DUPLICATE KEY UPDATE \`col\` = \`new_row\`.\`col\`` (atau gunakan `VALUES(col)` hanya bila `serverInfo` menunjukkan MySQL `< 8.0.19`).
- **Test yang harus ditambah**:
  - Unit test Vitest di `frontend/src/components/grid/__tests__/gridFormatters.mysql.test.ts`:
    - `escapes trailing backslashes, quotes, newlines, and NUL bytes for mysql and mariadb`.
    - `emits unquoted hex literal for BINARY/BLOB columns`.
    - `generates row alias upsert for MySQL 8 and VALUES(col) upsert for MariaDB`.
- **Kriteria selesai**:
  - [ ] Seluruh jalur Copy as SQL meneruskan `driver` ke `formatSqlLiteral`.
  - [ ] String berisi `\` dan `'` serta kolom `BINARY`/`BLOB` menghasilkan literal SQL MySQL/MariaDB yang valid dan bebas injeksi.
  - [ ] Copy as SQL UPSERT bebas warning depresiasi di MySQL 8.0/8.4 dan tetap valid di MariaDB.

---

### MY-09 — Editor tanggal/waktu DataGrid memotong mikrodetik, merusak `TIME` negatif/`>24h`, dan mengubah `'0000-00-00'` menjadi `NULL`
- **Kategori / Prio / Effort**: `BUG` / `P1` / `S`
- **Lokasi**:
  - `frontend/src/components/grid/gridFormatters.ts:74-164` (`getColumnInputType`, `formatToDateInputValue`, `normalizeDateCommitValue`)
  - `frontend/src/components/grid/DataGrid.tsx:2740-2845` (inline cell editor)
  - *(Rujuk `plan_shared.md` untuk perilaku input tanggal umum lintas-driver.)*
- **Masalah**:
  1. **Pemotongan pecahan detik (`.123456`)**: `getColumnInputType('DATETIME(6)')` mengembalikan `'datetime-local'`, lalu `formatToDateInputValue` (`:110`) menjalankan regex `/^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(?::\d{2})?)/` yang membuang `.123456`. Membuka sel berpresisi milidetik/mikrodetik di DataGrid langsung menghilangkan presisi sub-detik!
  2. **Korupsi tipe `TIME` MySQL/MariaDB**: Berbeda dari standar jam dinding `00:00`–`23:59`, tipe `TIME` di MySQL & MariaDB merepresentasikan durasi dari **`-838:59:59.000000` hingga `838:59:59.000000`**. Memetakan `TIME` ke `<input type="time">` ditambah regex `/(\d{2}:\d{2}(?::\d{2})?)/` (`:121`) **membuang tanda negatif `-`** (`-12:30:00` berubah menjadi `+12:30:00`!) dan **memotong digit ratusan jam** (`120:45:00` berubah menjadi `20:45:00`!)!
  3. **Zero-date `'0000-00-00'` berubah menjadi `NULL`**: Backend sengaja mematikan `ParseTime` agar `'0000-00-00'` dan `'0000-00-00 00:00:00'` selamat (`mysql_config_test.go:16`), tetapi `<input type="date">` / `<input type="datetime-local">` menolak tahun `0000` sebagai string kosong `""`, yang saat di-commit oleh `normalizeDateCommitValue` (`:152`) berubah menjadi `null`!
- **Dampak**: Kehilangan presisi timestamp finansial/log, perubahan tanda durasi negatif menjadi positif secara diam-diam pada kolom `TIME`, dan penghapusan nilai legacy `'0000-00-00'` menjadi `NULL` (atau gagal `Column cannot be null` pada kolom `NOT NULL`).
- **Cara reproduksi**:
  1. Buat tabel `CREATE TABLE shifts (id INT PRIMARY KEY, balance TIME, ts DATETIME(6)); INSERT INTO shifts VALUES (1, '-12:30:00', '2026-11-27 10:15:30.987654');`.
  2. Klik dua kali sel `balance` di DataGrid lalu tekan Enter: nilai berubah menjadi `'12:30:00'`! Klik dua kali sel `ts` lalu tekan Enter: nilai berubah menjadi `'2026-11-27 10:15:30'` (`.987654` hilang)!
- **Langkah perbaikan**:
  1. Untuk kolom `TIME` pada MySQL/MariaDB (atau setiap nilai `TIME` yang diawali `-`, memiliki jam `>= 24`, atau memiliki pecahan detik `TIME(n)` dengan `n > 0`): gunakan input `'text'` dengan validasi pola `/^-?\d{1,3}:\d{2}(:\d{2}(\.\d{1,6})?)?$/` alih-alih `<input type="time">`.
  2. Untuk `DATETIME(n)` / `TIMESTAMP(n)` ketika `n > 0` (atau nilai string eksisting mengandung `.\d+` maupun diawali `'0000-00-00'`): gunakan input `'text'` (dengan tombol pemilih kalender opsional bila diinginkan) agar pecahan mikrodetik `.987654` dan zero-date `'0000-00-00'` tidak pernah terpotong oleh kontrol HTML native browser.
- **Test yang harus ditambah**:
  - Unit test Vitest di `gridFormatters.mysql.test.ts`:
    - `preserves negative and >24h MySQL TIME values` (`'-12:30:00'`, `'838:59:59'`, `'01:02:03.456789'`).
    - `preserves microsecond precision on DATETIME(6) and TIMESTAMP(6)`.
    - `preserves MySQL zero dates 0000-00-00 without converting to null`.
- **Kriteria selesai**:
  - [ ] Membuka dan menyimpan sel `DATETIME(6)` / `TIMESTAMP(6)` mempertahankan hingga 6 digit mikrodetik.
  - [ ] Nilai `TIME` negatif (`-12:30:00`) dan `>= 24:00:00` (`120:45:00`) tidak kehilangan tanda minus maupun digit jam pertama.
  - [ ] Sel bernilai `'0000-00-00'` atau `'0000-00-00 00:00:00'` tidak berubah menjadi `NULL` saat dibuka di editor grid.

---

### MY-10 — `UserManager` gagal mencabut (`REVOKE`) privilege, menaikkan scope ke `*.*` tanpa sengaja, dan salah menangani Role MariaDB
- **Kategori / Prio / Effort**: `BUG` / `P1` / `M`
- **Lokasi**:
  - `frontend/src/components/users/UserManager.tsx:46-78` (konstanta privilege)
  - `frontend/src/components/users/UserManager.tsx:217-293` (`fetchUsers` cabang `mysql` & `mariadb`)
  - `frontend/src/components/users/UserManager.tsx:513-564` (`handleCreateUser`)
  - `frontend/src/components/users/UserManager.tsx:715-767` (`handleOpenPermissionModal`)
  - `frontend/src/components/users/UserManager.tsx:836-864` (`handleSavePermissions`)
  - `frontend/src/components/users/UserManager.tsx:972-975` (`handleConfirmChangePassword`)
- **Masalah**:
  1. **Melepas centang privilege tidak pernah menjalankan `REVOKE` (`:836-852`)**:
     ```ts
     // UserManager.tsx:842-851
     // Revoke existing on this scope and re-grant chosen privileges
     if (selectedPrivileges.length === 0) {
       await executeAdmin(`REVOKE ALL PRIVILEGES, GRANT OPTION FROM ${account}`, true);
     } else {
       const privsStr = selectedPrivileges.join(', ');
       const grantClause = withGrantOption ? ' WITH GRANT OPTION' : '';
       await executeAdmin(`GRANT ${privsStr} ON ${scope} TO ${account}${grantClause}`, true);
     }
     ```
     Walaupun komentar di atas menyebut *Revoke existing on this scope*, kodenya **hanya menjalankan `GRANT`**! Karena `GRANT` bersifat aditif di MySQL & MariaDB, menghapus centang `DELETE` atau `DROP` menampilkan toast `"Permissions updated"`, namun user **tetap memiliki hak `DELETE`/`DROP`**! Sebaliknya bila seluruh centang dikosongkan pada scope satu DB (`app_db.*`), kode menjalankan `REVOKE ALL PRIVILEGES, GRANT OPTION FROM user` yang menghapus **seluruh grant di semua database lain** (dan gagal `Error 1227` pada RDS/Cloud SQL).
  2. **Eskalasi hak akses ke `*.*` & pencocokan `.includes()` yang salah (`:716, 748`)**: Saat modal Permissions dibuka, `dbScope` selalu direset ke `'*.*'` (`:716`), lalu `grants.some(g => g.toUpperCase().includes(p))` mencocokkan semua baris `SHOW GRANTS` tanpa memfilter scope! Jika user hanya punya `GRANT SELECT, INSERT ON \`toko\`.*`, modal menampilkan `*.* (All Databases)` dengan `SELECT, INSERT` tercentang — begitu admin menekan **Save**, DHub mengeksekusi `GRANT SELECT, INSERT ON *.* TO user` dan memberi user akses ke **seluruh database di server**! Selain itu `.includes('CREATE')` ikut menyala karena `CREATE VIEW` / `CREATE TEMPORARY TABLES`, dan `.includes('ALTER')` ikut menyala karena `ALTER ROUTINE`.
  3. **Role di MariaDB muncul sebagai User & gagal di-lock/drop (`:225`)**: Di MariaDB, `mysql.global_priv` menyimpan user sekaligus role (`JSON_EXTRACT(Priv, '$.is_role') = 1`) tanpa host (`Host = ''`). Menjalankan `ALTER USER 'app_role'@'' ACCOUNT LOCK` atau `DROP USER` pada role MariaDB gagal error.
  4. **Reset plugin autentikasi & `SUPER` usang**: `ALTER USER ${account} IDENTIFIED BY '...'` (`:974`) tanpa menyebut plugin asal mereset plugin autentikasi user ke default server; daftar `MYSQL_ADMIN_PRIVILEGES` (`:73`) menyertakan `SUPER` yang terdepresiasi di MySQL 8.0+ dan ditolak di managed cloud DB.
- **Dampak**: Kegagalan keamanan serius — admin mengira sudah mencabut akses `DELETE`/`DROP` padahal belum tercabut, atau tanpa sengaja menaikkan hak user satu database menjadi akses global `*.*`.
- **Cara reproduksi**:
  1. Buat user `CREATE USER 'staf'@'%' IDENTIFIED BY 'Pass123!'; GRANT SELECT, DELETE ON \`db_toko\`.* TO 'staf'@'%';`.
  2. Buka **User Manager**, klik **Permissions** pada `'staf'@'%'`: terlihat scope terpilih `*.*` dengan `SELECT` & `DELETE` tercentang!
  3. Ubah scope ke `db_toko.*`, hapus centang `DELETE` (sisakan `SELECT`), klik **Save Permissions**, lalu periksa `SHOW GRANTS FOR 'staf'@'%'`: user **masih memiliki `SELECT, DELETE` pada `db_toko.*`**!
- **Langkah perbaikan**:
  1. Parse setiap baris `SHOW GRANTS FOR 'user'@'host'` secara terstruktur menjadi peta `Map<ScopeKey, { privileges: Set<string>, grantOption: boolean }>` menggunakan regex `/^GRANT\s+(.+?)\s+ON\s+(.+?)\s+TO\s+/i`, dan pecah daftar privilege berdasarkan koma di luar tanda kurung (mis. `SELECT`, `INSERT`, `CREATE VIEW`) dengan pencocokan eksak kata utuh, **bukan** `.includes()`.
  2. Saat modal Permissions dibuka, pilih scope pertama tempat user benar-benar memiliki hak akses (bila tidak ada di `*.*`, pilih `<db>.*` pertama milik user tersebut), dan perbarui centang setiap kali dropdown `dbScope` diganti!
  3. Saat menyimpan perubahan pada `scope`: bandingkan himpunan `prevPrivs` pada `scope` tersebut dengan `selectedPrivileges`:
     - Untuk `toRevoke = prevPrivs - selectedPrivileges`: jalankan `REVOKE ${toRevoke.join(', ')} ON ${scope} FROM ${account}` (serta `REVOKE GRANT OPTION ON ${scope} FROM ${account}` bila `withGrantOption` dimatikan).
     - Untuk `toGrant = selectedPrivileges - prevPrivs` (atau jika `withGrantOption` baru dinyalakan): jalankan `GRANT ${toGrant.join(', ')} ON ${scope} TO ${account}${grantClause}`.
     - Jangan pernah memanggil `REVOKE ALL PRIVILEGES, GRANT OPTION FROM ${account}` global ketika `dbScope !== '*.*'`; gunakan `REVOKE ALL PRIVILEGES ON ${scope} FROM ${account}`.
  4. Pada query `mysql.global_priv` MariaDB (`:225`), tambahkan `WHERE COALESCE(JSON_EXTRACT(Priv, '$.is_role'), 0) = 0` (atau pisahkan ke tab Roles pada `MY-24`), dan sembunyikan `SUPER` secara default pada MySQL 8.0+ / managed cloud (atau tandai *legacy*).
- **Test yang harus ditambah**:
  - Unit test Vitest di `frontend/src/components/users/__tests__/UserManager.mysql.test.ts`:
    - `parses SHOW GRANTS per scope without conflating CREATE VIEW with CREATE or single-db with *.*`.
    - `computes exact REVOKE and GRANT statements when unchecking privileges on a specific database scope`.
    - `excludes MariaDB roles from regular user lock/password actions`.
- **Kriteria selesai**:
  - [ ] Menghapus centang privilege di UserManager benar-benar mengeksekusi `REVOKE ... ON <scope> FROM <account>`.
  - [ ] Membuka Permissions untuk user ber-scope `db_toko.*` tidak lagi memilih `*.*` secara default dan tidak mencampur `CREATE VIEW` dengan `CREATE`.
  - [ ] Mengosongkan privilege pada satu database hanya me-revoke hak pada database tersebut, bukan global.

---

### MY-11 — Visual Explain tidak mengenali JSON `EXPLAIN`/`ANALYZE` MariaDB, node subquery/CTE/UNION MySQL, dan versi MySQL `< 8.0.18`
- **Kategori / Prio / Effort**: `BUG` / `P1` / `M`
- **Lokasi**:
  - `frontend/src/components/explain/ExplainPlanPanel.tsx:102-161` (`convertMysql`)
  - `frontend/src/components/explain/ExplainPlanPanel.tsx:275-315` (`parseTextPlan`)
  - `frontend/src/components/editor/SqlWorksheet.tsx:1850-1866` (`handleExplain`)
- **Masalah**:
  1. **Skema JSON MariaDB berbeda dari MySQL**: Ketika pengguna menekan **Explain** atau **Explain Analyze** pada MariaDB, `SqlWorksheet.tsx:1851` mengirim `EXPLAIN FORMAT=JSON` / `ANALYZE FORMAT=JSON`. Namun `convertMysql` di `ExplainPlanPanel.tsx:103-156` hanya membaca properti milik MySQL (`cost_info.read_cost`, `rows_examined_per_scan`, `ordering_operation`, `grouping_operation`, `duplicates_removal`). Pada MariaDB:
     - Estimasi baris & biaya disimpan di `table.rows` dan `query_block.cost` / `table.cost`.
     - Metrik aktual `ANALYZE FORMAT=JSON` disimpan di `r_rows`, `r_total_time_ms` / `r_table_time_ms`, `r_loops`, dan `r_filtered`.
     - Operator pembungkus memakai key `read_sorted_file`, `filesort`, `temporary_table`, `block-nl-join`, `buffer_result`, `subqueries`, dan `union_result`.
     Akibatnya seluruh metrik aktual & operator tersebut hilang di Visual Explain MariaDB!
  2. **Node MySQL selain `nested_loop` hilang**: Pada MySQL `EXPLAIN FORMAT=JSON`, query dengan `UNION` (`union_result.query_specifications`), CTE / derived table (`table.materialized_from_subquery`), `WHERE IN (SELECT ...)` (`attached_subqueries` / `optimized_away_subqueries`), dan window function MySQL 8 (`windowing`) tidak ditelusuri, sehingga hanya merender kotak kosong `Query Block #1`.
  3. **Parser teks `EXPLAIN ANALYZE` MySQL 8 & kompatibilitas MySQL `< 8.0.18`**:
     - Output `EXPLAIN ANALYZE` MySQL 8.0.18+ berbentuk `-> Index lookup on u using PRIMARY (cost=0.35 rows=1) (actual time=0.012..0.014 rows=5 loops=3)`. Di `parseTextPlan` (`:288`), `clean.match(/rows=(\d+)/)` mengambil `rows=1` (estimasi) dan mengabaikan `rows=5` (aktual) serta `loops=3`, dan tidak menghitung node *hotspot* paling lambat!
     - Pada MySQL 5.7 atau 8.0.0–8.0.17, `EXPLAIN ANALYZE` belum didukung (menyebabkan syntax error 1064), padahal backend sudah menghitung `ServerInfo.SupportsExplainAnalyze` (`server_info.go:142`).
- **Dampak**: Fitur unggulan **Explain** dan **Explain Analyze** kosong atau kehilangan seluruh angka waktu eksekusi aktual pada MariaDB, gagal menampilkan rencana query ber-CTE/`UNION`/subquery di MySQL, dan salah membaca jumlah baris aktual pada `EXPLAIN ANALYZE` MySQL 8.
- **Cara reproduksi**:
  1. Di MariaDB 10.11 / 11.4, tulis `SELECT * FROM information_schema.tables ORDER BY table_name LIMIT 10;` lalu klik **Explain Analyze**.
  2. Tab JSON mentah memuat `"r_total_time_ms"` dan `"read_sorted_file": { "filesort": { "table": ... } }`, tetapi tab **Visual Plan** hanya menampilkan `Query Block #1` kosong tanpa tabel, tanpa waktu ms, dan tanpa jumlah baris!
- **Langkah perbaikan**:
  1. Perluas `convertMysql` di `ExplainPlanPanel.tsx` agar mendukung penuh dialek JSON MySQL **dan** MariaDB:
     - Pada level node `table`: baca `planRows = t.rows_examined_per_scan ?? t.rows`, `cost = t.cost_info ? Number(t.cost_info.read_cost || 0) + Number(t.cost_info.eval_cost || 0) : t.cost`, `actualRows = t.r_rows`, `actualTime = t.r_total_time_ms ?? t.r_table_time_ms`, `loops = t.r_loops`, dan telusuri anak `t.materialized_from_subquery` serta `t.attached_subqueries`.
     - Telusuri seluruh pembungkus rekursif MySQL & MariaDB: `nested_loop`, `ordering_operation`, `grouping_operation`, `duplicates_removal`, `windowing`, `buffer_result`, `temporary_table`, `read_sorted_file`, `filesort`, `block-nl-join`, `subqueries`, dan `union_result` (`query_specifications`).
  2. Perbaiki `parseTextPlan` (`:285-305`) untuk format `TREE` MySQL 8.0: pisahkan blok estimasi `(cost=... rows=...)` dan blok aktual `(actual time=start..end rows=actual loops=loops)` (atau `(never executed)` → `actualRows = 0, loops = 0`), hitung waktu total inklusif `end * loops`, dan tandai node dengan waktu eksklusif tertinggi sebagai *hotspot*.
  3. Di `SqlWorksheet.tsx:1863`, nonaktifkan atau tampilkan tooltip jelas untuk tombol **Explain Analyze** bila koneksi MySQL memiliki versi `< 8.0.18` (`!serverInfo?.supportsExplainAnalyze`).
- **Test yang harus ditambah**:
  - Unit test Vitest di `frontend/src/components/explain/__tests__/ExplainPlanPanel.mysql.test.ts`:
    - `parses MariaDB ANALYZE FORMAT=JSON with read_sorted_file, filesort, block-nl-join, r_rows, and r_total_time_ms`.
    - `parses MySQL 8 EXPLAIN FORMAT=JSON with CTE materialized_from_subquery, windowing, and union_result`.
    - `parses MySQL 8 EXPLAIN ANALYZE TREE output distinguishing estimated rows from actual rows and loops`.
- **Kriteria selesai**:
  - [ ] `ANALYZE FORMAT=JSON` MariaDB menampilkan pohon operator lengkap beserta `actualRows`, `actualTime` (ms), dan `loops`.
  - [ ] Query ber-CTE, subquery, window function, dan `UNION` di MySQL tampil utuh di Visual Explain.
  - [ ] `EXPLAIN ANALYZE` MySQL 8 membedakan estimasi vs aktual dengan benar dan tombol Explain Analyze menyesuaikan versi server.

---

### MY-12 — Schema Diff menghasilkan DDL salah untuk default `BIT`, collation lintas-engine, indeks fungsional/`FULLTEXT`, View, dan Sequence
- **Kategori / Prio / Effort**: `BUG` / `P1` / `M`
- **Lokasi**:
  - `internal/services/schema_diff_service.go:43-50` (`qualifyDiffTable`)
  - `internal/services/schema_diff_service.go:450-523` (diff indeks)
  - `internal/services/schema_diff_service.go:566-601, 883-929` (`buildMySQLColumnDefinition`)
  - `internal/services/schema_diff_service.go:773-851` (diff View & Sequence MariaDB)
  - *(Untuk kerangka umum Schema Diff lintas-driver, lihat `plan_shared.md`.)*
- **Masalah**:
  1. **Default `BIT` & pengutipan string MySQL di `buildMySQLColumnDefinition` (`:913, :926`)**: Untuk kolom `BIT(1) DEFAULT b'1'`, `mysqlmeta.MySQLDefault` mengembalikan `DefaultKind = "literal"`, `DefaultValue = "b'1'"`. Baris `:913` membungkusnya dengan kutip tunggal menjadi `DEFAULT 'b''1'''` (gagal `Error 1067: Invalid default value`)! Selain itu escaping sebaiknya memakai `sqlfmt.MySQLString` agar konsisten untuk `\r`, `\n`, `\0`.
  2. **Collation default tabel ikut dipaksakan lintas MySQL 8 ↔ MariaDB**: `information_schema.columns` selalu mengisi `character_set_name` dan `collation_name` pada setiap kolom teks. Saat membandingkan DB MySQL 8 (`utf8mb4_0900_ai_ci`) ke target MariaDB (`utf8mb4_general_ci` / `utf8mb4_uca1400_ai_ci`), `buildMySQLColumnDefinition` (`:893-898`) menyisipkan `COLLATE utf8mb4_0900_ai_ci` yang tidak dikenal MariaDB (`Error 1273: Unknown collation`).
  3. **Indeks fungsional, `FULLTEXT`/`SPATIAL`, prefix, `DESC`, dan indeks yang berubah (`:450-523`)**:
     - Baris `:452` mengutip setiap elemen `sIdx.Columns` dengan `quoteIdentifier`, sehingga ekspresi fungsional `(lower(email))` (`mysqlschema/schema.go:58`) dikutip menjadi identifier kolom ``(`(lower(email))`)``!
     - Baris `:496` selalu menulis `CREATE [UNIQUE] INDEX` tanpa `FULLTEXT`/`SPATIAL`, tanpa panjang prefix `SubParts`, tanpa `DESC`, dan tanpa `INVISIBLE`/`IGNORED`.
     - Baris `:520-522` hanya menulis komentar `-- Index ... differs` saat indeks pada MySQL/MariaDB berubah, tanpa menghasilkan `ALTER TABLE ... DROP INDEX ..., ADD ...`.
  4. **View yang dimodifikasi gagal `Error 1050` (`:792-808`)**: `SHOW CREATE VIEW` di MySQL/MariaDB menghasilkan `CREATE ALGORITHM=UNDEFINED SQL SECURITY DEFINER VIEW \`v\` AS ...` **tanpa `OR REPLACE`**, sehingga skrip migrasi untuk view yang berubah gagal karena view sudah ada di target!
  5. **Sequence MariaDB kehilangan seluruh parameter (`:830`) & tabel tidak dikualifikasi DB target (`:45`)**: Sequence baru hanya ditulis `CREATE SEQUENCE IF NOT EXISTS \`seq\`;` tanpa mengambil `SHOW CREATE SEQUENCE` (`START WITH`, `INCREMENT BY`, `MINVALUE`, `MAXVALUE`, `CACHE`, `CYCLE`), dan `qualifyDiffTable` mengembalikan `` `tbl` `` tanpa prefix `` `dstDB`. ``.
- **Dampak**: Skrip migrasi hasil **Schema Diff** gagal dieksekusi pada hampir semua skema dunia nyata yang memuat view berubah, kolom `BIT`, indeks `FULLTEXT`/prefix/fungsional, sequence MariaDB, atau perbandingan MySQL 8 ↔ MariaDB.
- **Cara reproduksi**:
  1. Buat dua database `db_src` dan `db_dst` di MySQL 8. Di kedua DB buat `CREATE VIEW v_active AS SELECT 1 AS a;`, lalu di `db_src` ubah menjadi `CREATE OR REPLACE VIEW v_active AS SELECT 1 AS a, 2 AS b;` dan tambahkan tabel dengan `BIT(1) DEFAULT b'1'` + `FULLTEXT INDEX`.
  2. Jalankan **Schema Diff** `db_src` → `db_dst` dan eksekusi skrip migrasi yang dihasilkan.
  3. Eksekusi gagal pada `DEFAULT 'b''1'''`, gagal `Error 1050: Table 'v_active' already exists` pada view, dan indeks `FULLTEXT` berubah menjadi indeks `BTREE` biasa!
- **Langkah perbaikan**:
  1. Di `buildMySQLColumnDefinition`:
     - Gunakan `sqlfmt.MySQLString` untuk default literal string dan komentar; untuk `BIT` dengan nilai `b'...'` / `0b...` tulis tanpa tanda kutip tambahan.
     - Hanya tulis `CHARACTER SET ... COLLATE ...` pada kolom bila berbeda dari collation default tabel sumber (`srcTable.TableInfo.Collation`), dan saat target berbeda engine (`mysql` vs `mariadb`) petakan/abaikan collation standar `utf8mb4_0900_ai_ci` ↔ `utf8mb4_general_ci`/`utf8mb4_uca1400_ai_ci` kecuali kolom memang case-sensitive (`_bin` / `_cs`).
  2. Buat builder DDL indeks khusus MySQL/MariaDB yang menghormati `sIdx.Type` (`FULLTEXT`, `SPATIAL`, `UNIQUE`), `sIdx.SubParts[i]` (`\`col\`(100)`), `sIdx.Descending[i]` (`DESC`), ekspresi fungsional yang diawali `(` (jangan di-backtick), `INVISIBLE` (`mysql`) / `IGNORED` (`mariadb`), dan untuk indeks yang berubah hasilkan `ALTER TABLE <tbl> DROP INDEX \`idx\`, ADD ...;`.
  3. Untuk View MySQL/MariaDB yang berubah (`:792-808`), sisipkan `OR REPLACE` sesudah kata `CREATE` (`CREATE OR REPLACE ALGORITHM=... VIEW ...`).
  4. Untuk Sequence MariaDB, ambil definisi penuh via `GetObjectDDL(..., "sequence", seqName)` (`SHOW CREATE SEQUENCE`) baik untuk sequence baru maupun yang atributnya berubah; dan kualifikasikan nama objek dengan `` `dstDB`. `` di `qualifyDiffTable` bila `dstDB != ""`.
- **Test yang harus ditambah**:
  - Unit test di `internal/services/schema_diff_mysql_test.go`:
    - `TestSchemaDiffMySQL_BitDefaultAndColumnCollation`.
    - `TestSchemaDiffMySQL_FulltextPrefixDescAndFunctionalIndexModify`.
    - `TestSchemaDiffMySQL_ModifiedViewAddsOrReplace`.
    - `TestSchemaDiffMariaDB_SequenceFullDDL`.
- **Kriteria selesai**:
  - [ ] Kolom `BIT DEFAULT b'1'` menghasilkan DDL valid pada MySQL dan MariaDB.
  - [ ] Perubahan indeks (`FULLTEXT`, `SPATIAL`, prefix, `DESC`, fungsional) menghasilkan `ALTER TABLE ... DROP INDEX ..., ADD ...` yang akurat.
  - [ ] Perubahan View menyertakan `CREATE OR REPLACE` dan perubahan Sequence MariaDB menyertakan atribut lengkapnya.

---

### MY-13 — `GetDatabaseDDL` menghilangkan Routines, Triggers, Events, Sequences MariaDB, serta penjaga urutan `FOREIGN_KEY_CHECKS`
- **Kategori / Prio / Effort**: `BUG` / `P1` / `S`
- **Lokasi**:
  - `internal/services/schema_ddl_service.go:97-170, 206-225` (`GetDatabaseDDL`)
  - `internal/services/schema_ddl_service.go:322-358` (`GetObjectDDL` cabang `mysql`/`mariadb`)
  - *(Rujuk `plan_shared.md` untuk struktur umum orkestrasi `GetDatabaseDDL`.)*
- **Masalah**:
  1. Di `GetDatabaseDDL` (`schema_ddl_service.go:97, 160-170`), pengambilan `sequences`, `routines` (stored procedure & function), `triggers`, dan `events`, serta pengurutan ketergantungan FK tabel dikunci di dalam `if driverName == "postgres"`. Untuk `mysql` dan `mariadb`, cabang `else` hanya mengambil `tables` dan `views`:
     ```go
     } else {
         ordered = append(ordered, tables...)
         ordered = append(ordered, views...)
     }
     ```
     Padahal `ListObjects` untuk MySQL & MariaDB sudah mengembalikan `routines`, `triggers`, `events`, dan `sequences` (MariaDB), dan `GetObjectDDL` (`:334-348`) sudah mengimplementasikan `SHOW CREATE PROCEDURE/FUNCTION/TRIGGER/EVENT/SEQUENCE`!
  2. Tabel diekspor secara alfabetis tanpa `SET FOREIGN_KEY_CHECKS = 0;` di awal skrip (dan tanpa topological sort FK), sehingga mengeksekusi DDL hasil ekspor pada database kosong langsung gagal `Error 1824: Failed to open the referenced table` bila tabel anak berada sebelum tabel induk menurut abjad (mis. `a_order_items` mereferensikan `z_orders`).
  3. View yang saling bergantung (View A memilih dari View B) gagal bila View B muncul belakangan, dan body routine/trigger/event yang mengandung `;` membutuhkan pembungkus `DELIMITER ;;` agar skrip valid dijalankan di CLI `mysql`/`mariadb` maupun splitter DHub.
- **Dampak**: Pengguna yang mengekspor skema database MySQL/MariaDB lewat **Export Database DDL** kehilangan 100% stored procedure, function, trigger, event, dan sequence MariaDB, serta gagal menjalankan ulang DDL tabel ber-FK di database baru.
- **Cara reproduksi**:
  1. Buat tabel `z_users (id INT PRIMARY KEY)`, tabel `a_posts (id INT PRIMARY KEY, user_id INT, FOREIGN KEY (user_id) REFERENCES z_users(id))`, dan trigger `trg_posts_bi` di MySQL/MariaDB.
  2. Jalankan aksi **Generate / Copy Database DDL** dari Database Explorer.
  3. Trigger `trg_posts_bi` tidak ada di output, dan menjalankan skrip tersebut di DB kosong gagal karena `CREATE TABLE \`a_posts\`` dieksekusi sebelum `\`z_users\`` tanpa `FOREIGN_KEY_CHECKS = 0`.
- **Langkah perbaikan**:
  1. Untuk `driverName == "mysql" || driverName == "mariadb"`, tambahkan header `SET FOREIGN_KEY_CHECKS = 0;\n` di awal skrip dan `SET FOREIGN_KEY_CHECKS = 1;\n` di akhir skrip, serta terapkan pengurutan topologis FK tabel yang sudah ada sehingga urutan tabel pun bersih secara alami.
  2. Masukkan objek `sequences` (khusus `mariadb`, diletakkan sebelum `tables` karena `DEFAULT NEXT VALUE FOR seq` pada kolom tabel MariaDB membutuhkan sequence-nya sudah ada lebih dulu!), kemudian `tables`, `views`, `routines` (`procedure` & `function`), `triggers`, dan `events` ke slice `ordered`.
  3. Bungkus setiap DDL `procedure`, `function`, `trigger`, dan `event` dengan `DELIMITER ;;\n<DDL>;;\nDELIMITER ;\n`, dan pastikan `stripDefinerClause` diterapkan secara opsional atau konsisten agar portabel antar environment.
- **Test yang harus ditambah**:
  - Unit test di `internal/services/schema_ddl_service_mysql_test.go`:
    - `TestGetDatabaseDDL_MySQLAndMariaDBIncludesAllObjectTypesAndFKChecks`: menggunakan mock `DatabaseDriver` yang mengembalikan sequence (MariaDB), 2 tabel ber-FK terbalik abjad, view, procedure, function, trigger, dan event; memverifikasi urutan (`SET FOREIGN_KEY_CHECKS = 0` → `SEQUENCE` → `TABLE` terurut FK → `VIEW` → `ROUTINE`/`TRIGGER`/`EVENT` ber-`DELIMITER ;;` → `SET FOREIGN_KEY_CHECKS = 1`).
- **Kriteria selesai**:
  - [ ] Output `GetDatabaseDDL` untuk MySQL & MariaDB memuat seluruh sequence (MariaDB), tabel, view, procedure, function, trigger, dan event.
  - [ ] Skrip DDL hasil ekspor dapat dijalankan langsung di database kosong pada DHub SQL Worksheet maupun CLI `mysql`/`mariadb` tanpa error urutan FK atau delimiter `;`.

---

### MY-14 — Ekspor JSON/JSONL menggandakan escape kolom `JSON`, dan Impor CSV/JSON lambat (1 baris per round-trip) tanpa `INSERT IGNORE`
- **Kategori / Prio / Effort**: `BUG` / `P1` / `M`
- **Lokasi**:
  - `internal/services/export_service.go:751-756, 783-786` (`ExportToFile` cabang `json` & `jsonl`)
  - `internal/services/export_service.go:980-1067` (`ImportFileToTable`, `flushImportBatch`)
  - `internal/driver/mysqlapply/apply.go:82-106` (`Apply` cabang `Insert`)
  - *(Untuk kerangka umum `export_service.go`, lihat `plan_shared.md`.)*
- **Masalah**:
  1. **Double-encoded JSON saat Export JSON/JSONL**: Di `export_service.go:751` dan `:783`:
     ```go
     if driverLower == "postgres" && (chunkColTypes[i] == "json" || chunkColTypes[i] == "jsonb") {
         jsonObj[res.Columns[i].Name] = parseJSONIfPossible(val)
     }
     ```
     Karena hanya memeriksa `"postgres"`, kolom `JSON` MySQL (`chunkColTypes[i] == "json"`) diekspor sebagai string ter-escape `"{\"id\":1,\"tags\":[\"a\"]}"` alih-alih objek JSON asli `{"id":1,"tags":["a"]}`! (Catatan: pada MariaDB, tipe kolom `JSON` dikirim lewat protokol kawat sebagai `LONGTEXT`; lihat langkah perbaikan agar aman tanpa mengubah kolom teks biasa).
  2. **Performa impor CSV/JSON sangat lambat (3 round-trip jaringan per 1 baris!)**: `ImportFileToTable` mengirim batch 250 baris ke `drv.ApplyChanges`, tetapi `mysqlapply.Apply` (`apply.go:82-106`) mengeksekusi `tx.ExecContext` **satu per satu per baris**. Karena `InterpolateParams: false`, setiap `tx.ExecContext` dengan argumen melakukan 3 round-trip protokol MySQL (`COM_STMT_PREPARE` → `COM_STMT_EXECUTE` → `COM_STMT_CLOSE`). Mengimpor CSV 50.000 baris melalui koneksi cloud/SSH berlatensi 15 ms membutuhkan `150.000 * 15 ms ≈ 37 menit`!
  3. **Opsi `OnConflict: "do_nothing"` diabaikan**: Baris `:1016` hanya menangani `isPgDrv` (`ON CONFLICT DO NOTHING`); untuk MySQL/MariaDB pilihan "Skip duplicate rows" di UI diabaikan sehingga seluruh batch gagal saat ada 1 baris duplikat PK/UNIQUE.
- **Dampak**: File hasil ekspor JSON/JSONL MySQL tidak dapat langsung dikonsumsi pipeline JSON standar karena bernilai string ter-escape, impor CSV puluhan ribu baris terasa macet puluhan menit, dan opsi abaikan duplikat tidak berfungsi.
- **Cara reproduksi**:
  1. Ekspor tabel MySQL berkolom `payload JSON` berisi `'{"ok":true}'` ke format **JSON**: file menghasilkan `"payload": "{\"ok\":true}"` (string, bukan objek).
  2. Impor file CSV 10.000 baris ke tabel MySQL jarak jauh dengan opsi *On conflict: Do nothing*: proses memakan ribuan statement tunggal dan gagal berhenti pada baris pertama yang duplikat PK.
- **Langkah perbaikan**:
  1. Pada `ExportToFile` (`:751` & `:783`), aktifkan `parseJSONIfPossible(val)` juga ketika `(driverLower == "mysql" || driverLower == "mariadb") && chunkColTypes[i] == "json"`. Khusus MariaDB, apabila ekspor berasal dari tabel yang diketahui (`req.Table != ""`), periksa metadata kolom `GetTableStructure` (`rawType == "json"` atau `CHECK (json_valid(...))`) sehingga kolom `JSON` MariaDB ikut diekspor sebagai JSON bersarang tanpa menyentuh kolom `LONGTEXT` biasa.
  2. Tambahkan eksekusi **multi-row batched `INSERT`** untuk MySQL & MariaDB (baik di `mysqlapply.Apply` saat daftar `Inserts` memiliki daftar kolom seragam maupun jalur khusus bulk import):
     - Gabungkan baris menjadi `INSERT [IGNORE] INTO \`db\`.\`tbl\` (\`c1\`, \`c2\`, ...) VALUES (?, ?, ...), (?, ?, ...), ...`.
     - Batasi ukuran setiap statement agar `jumlah_baris * jumlah_kolom <= 60000` (di bawah batas protokol MySQL `uint16` `65535` placeholder pada `COM_STMT_PREPARE`, `packets.go:986`) dan perkiraan ukuran paket di bawah `4 MiB` (`max_allowed_packet` konservatif). Untuk tabel 10 kolom dan batch 250 baris (`2.500` parameter), 750 round-trip langsung turun menjadi **3 round-trip (percepatan ~250x)**!
  3. Teruskan `OnConflict == "do_nothing"` pada MySQL/MariaDB menggunakan `INSERT IGNORE INTO ...` (atau `ON DUPLICATE KEY UPDATE \`pk\` = \`pk\`` agar tidak mengabaikan warning konversi tipe selain duplicate key — **catatan penting**: di MySQL, `INSERT IGNORE` juga menurunkan error `NOT NULL`/data truncation menjadi warning, sedangkan `ON DUPLICATE KEY UPDATE \`pk\` = \`pk\`` hanya mengabaikan konflik `UNIQUE`/`PRIMARY KEY` tanpa membungkam error tipe data! Gunakan `ON DUPLICATE KEY UPDATE \`col0\` = \`col0\`` bila tabel punya PK/Unique key, atau `INSERT IGNORE` bila tidak).
- **Test yang harus ditambah**:
  - `internal/driver/mysqlapply/apply_test.go`:
    - `TestApply_BatchesUniformMultiRowInsertsAndSplitsAt60kParams`: memastikan 250 baris berkolom sama digabung ke 1 multi-row `INSERT` dan tabel 100 kolom x 700 baris otomatis dipecah `< 65535` placeholder.
  - `internal/services/export_service_mysql_test.go`:
    - `TestExportJSON_MySQLUnwrapsJSONColumn`.
    - `TestImportCSV_MySQLDoNothingOnConflict`.
- **Kriteria selesai**:
  - [ ] Kolom `JSON` pada MySQL (dan tabel berkolom `JSON` pada MariaDB) diekspor sebagai objek/array JSON asli pada format `.json` dan `.jsonl`.
  - [ ] Impor multi-baris menggabungkan `VALUES (...), (...)` dengan penjaga batas `< 65535` parameter.
  - [ ] Opsi `OnConflict: "do_nothing"` bekerja pada MySQL dan MariaDB tanpa menggagalkan batch karena duplikasi kunci.

---

### MY-15 — Move View lintas database memakai `RENAME TABLE` yang selalu gagal, dan fallback Explorer mengarah ke DB sistem `'mysql'`
- **Kategori / Prio / Effort**: `BUG` / `P1` / `S`
- **Lokasi**:
  - `frontend/src/components/layout/DatabaseExplorer.tsx:524, 2087-2089, 2383-2385, 7232, 7239-7240`
  - `frontend/src/components/modals/ExplorerSchemaModals.tsx:361` (`MoveTableModal` preview SQL)
  - `frontend/src/components/modals/RenameTableModal.tsx:62-68` (`buildRenameCommand`)
- **Masalah**:
  1. **Move View antar database selalu ditolak server**: Di `DatabaseExplorer.tsx:2087-2089` dan `ExplorerSchemaModals.tsx:361`, aksi **Move to Database** menjalankan `RENAME TABLE \`db1\`.\`nama\` TO \`db2\`.\`nama\`;` baik untuk tabel maupun view. Di MySQL & MariaDB, `RENAME TABLE` pada view hanya diizinkan di dalam database yang sama; memindahkannya ke database lain selalu gagal dengan `Error 1450 (HY000): Changing schema from 'db1' to 'db2' is not allowed`! (Bahkan untuk tabel biasa yang memiliki trigger pun MySQL menolak `RENAME TABLE` lintas DB dengan `Error 1435: Trigger in wrong schema`).
  2. **Fallback database kosong mengarah ke katalog sistem `'mysql'`**: Di `DatabaseExplorer.tsx:524` (`database: db || getDefaultDatabase(conn.driver) || 'mysql'`) dan `:7239-7240` (`contextMenu.database || conn.databaseName || 'mysql'`), ketika koneksi dibuka tanpa nama database awal dan konteks database tidak ditemukan, target DDL diarahkan ke database sistem `'mysql'` (tempat tabel `mysql.user` / `mysql.global_priv` berada!).
  3. **`DROP` objek tanpa kualifikasi nama database (`:2383-2385`)**: Berbeda dari `TRUNCATE` (`:2471-2472`) yang mengkualifikasi `${qMy(db)}.${qMy(obj.name)}`, fungsi `handleDeleteTable` menjalankan `DROP ${keyword} ${qMy(obj.name)};` tanpa prefix database sehingga bergantung penuh pada `USE` aktif.
- **Dampak**: Fitur Move pada View selalu error, potensi menjalankan operasi DDL di database sistem `'mysql'` saat koneksi dibuat tanpa database default, dan inkonsistensi kualifikasi database saat menghapus objek.
- **Cara reproduksi**:
  1. Klik kanan sebuah View di MySQL/MariaDB pada `db_satu` → **Move to Database...** → pilih `db_dua` → klik **Move**.
  2. Operasi gagal dengan `Error 1450: Changing schema from 'db_satu' to 'db_dua' is not allowed`.
- **Langkah perbaikan**:
  1. Sembunyikan aksi **Move to Database** dari context menu untuk objek bertipe `view` pada MySQL/MariaDB (`DatabaseExplorer.tsx:7232`), atau implementasikan pemindahan view dengan membaca `GetObjectDDL` (`SHOW CREATE VIEW`), membuat ulang view di `targetDb`, lalu menjalankan `DROP VIEW \`srcDb\`.\`view\`` setelah pembuatan berhasil. Untuk tabel yang memiliki trigger, tampilkan peringatan jelas di `MoveTableModal` bila `Error 1435` terjadi.
  2. Hapus fallback `'mysql'` di `DatabaseExplorer.tsx:524` dan `:7239-7240`; jika nama database kosong pada MySQL/MariaDB, wajibkan pengguna memilih database terlebih dahulu (tampilkan pesan error/toast validasi).
  3. Kualifikasikan nama objek dengan `${qMy(db)}.${qMy(obj.name)}` pada `handleDeleteTable` (`:2383-2385`).
- **Test yang harus ditambah**:
  - Unit test Vitest untuk helper pembentuk SQL aksi Explorer (`DROP TABLE \`db\`.\`tbl\``, larangan fallback ke `'mysql'`, dan penonaktifan/penanganan Move View lintas database).
- **Kriteria selesai**:
  - [ ] Tidak ada kode frontend yang memakai `'mysql'` sebagai database fallback default ketika `databaseName` kosong.
  - [ ] `DROP TABLE` / `DROP VIEW` / `DROP SEQUENCE` di MySQL/MariaDB selalu menyertakan kualifikasi `` `db`.`nama` ``.
  - [ ] Aksi Move pada View tidak lagi menjalankan `RENAME TABLE db1.v TO db2.v` yang pasti gagal.

---

### MY-16 — `ClassifyMySQLStatement` melewatkan `SET LOCAL autocommit=1`/replikasi/executable DDL, dan `CancelExecution` gagal di RDS/Aurora
- **Kategori / Prio / Effort**: `BUG` / `P1` / `S`
- **Lokasi**:
  - `internal/driver/mysql_stmt.go:29-90` (`ClassifyMySQLStatement`)
  - `internal/driver/mysqlsession/session.go:478-496` (`CancelExecution`)
  - `internal/services/query_service.go:274-295` (`CancelQuery`)
- **Masalah**:
  1. **Celah deteksi *implicit commit* di `ClassifyMySQLStatement`**:
     - Sinonim `SET LOCAL autocommit = 1`, `SET @@local.autocommit = 1`, operator assignment `SET autocommit := 1`, dan multi-assignment `SET @a = 1, autocommit = 1` belum dikenali di `:77-86` (karena hanya menghapus prefix `@@SESSION.`, `SESSION`, dan `@@`), sehingga ketika dijalankan di tengah transaksi manual, server meng-commit transaksi secara implisit sementara indikator `inTx` di UI DHub tetap menyala!
     - Pernyataan administrasi replikasi (`START REPLICA`, `STOP REPLICA`, `START SLAVE`, `STOP SLAVE`, `CHANGE REPLICATION SOURCE`, `CHANGE MASTER`) yang memicu implicit commit di dokumentasi resmi MySQL/MariaDB belum terdaftar.
     - Statement yang diawali executable comment `/*!80000 ALTER TABLE t ADD c INT */` tidak dikupas oleh `StripLeadingComments` (`:30`), sehingga `w0` terbaca `/*!80000` dan diklasifikasikan sebagai `StmtOther` alih-alih `StmtImplicitCommit`!
  2. **`CancelExecution` gagal pada AWS RDS / Aurora & race `Error 1094`**:
     - Di AWS RDS MySQL/MariaDB dan Amazon Aurora, perintah `KILL QUERY <id>` sering ditolak dengan `Error 1095 (HY000): You are not owner of thread` pada konfigurasi privilege terkelola dan harus menggunakan prosedur bawaan `CALL mysql.rds_kill_query(?)`. Saat `KILL QUERY` mengembalikan error, `query_service.go:283` (`if err == nil && handled`) jatuh ke `op.cancel()`, memutus koneksi TCP `sess.conn` dan **me-rollback seluruh transaksi manual pengguna yang sedang terbuka**!
     - Demikian pula jika query kebetulan baru saja selesai milidetik sebelum `KILL QUERY` tiba, server mengembalikan `Error 1094: Unknown thread id`, yang tidak diabaikan sebagai sukses sehingga tetap memicu `op.cancel()` dan merusak koneksi sesi!
- **Dampak**: Indikator transaksi `inTx` menyesatkan pengguna (tombol Rollback diklik tetapi data ternyata sudah permanen ter-commit oleh `SET LOCAL autocommit=1` atau `/*!80000 ALTER ... */`), atau transaksi manual pengguna hilang ter-rollback saat menekan Cancel pada query lambat di RDS/Aurora.
- **Cara reproduksi**:
  1. Klik **Begin Transaction** di SQL Worksheet MySQL, jalankan `INSERT INTO logs VALUES (1);`, lalu jalankan `SET LOCAL autocommit = 1;`.
  2. Server langsung melakukan implicit commit, namun badge transaksi di UI masih aktif; saat pengguna menekan **Rollback**, baris `(1)` tetap tersimpan di tabel!
- **Langkah perbaikan**:
  1. Di `ClassifyMySQLStatement` (`internal/driver/mysql_stmt.go`):
     - Kupas pembungkus executable comment terdepan (`/*!12345 ... */`, `/*M!12345 ... */`, `/*m!12345 ... */`) sebelum mengekstrak token kata kunci agar DDL di dalamnya tetap terdeteksi.
     - Pada cabang `w0 == "SET"`, pecah ekspresi berdasarkan koma di luar kutip, normalisasi `:=` menjadi `=`, kupas prefix `LOCAL`, `@@LOCAL.`, `SESSION`, `@@SESSION.`, `@@`, dan periksa apakah ada penugasan `AUTOCOMMIT=1`, `AUTOCOMMIT=ON`, atau `AUTOCOMMIT=TRUE`.
     - Tambahkan `START REPLICA|SLAVE`, `STOP REPLICA|SLAVE`, `CHANGE REPLICATION|MASTER`, `RESET PERSIST`, dan `SHUTDOWN` sebagai `StmtImplicitCommit`.
  2. Di `mysqlsession.Manager.CancelExecution` (`session.go:478-496`):
     - Periksa kode error MySQL (`*mysqldriver.MySQLError`):
       - Jika `Number == 1094` (`ER_NO_SUCH_THREAD`): anggap pembatalan selesai (`return true, nil`) agar `query_service` tidak memutus koneksi sesi.
       - Jika `Number == 1095` (`ER_KILL_DENIED_ERROR`) atau `1227` (`ER_SPECIFIC_ACCESS_DENIED_ERROR`): coba jalankan fallback `CALL mysql.rds_kill_query(?)` pada `m.metaPool`; jika berhasil, kembalikan `true, nil`.
- **Test yang harus ditambah**:
  - Tambahkan ke `internal/driver/mysql_stmt_test.go`:
    - `SET LOCAL autocommit = 1`, `SET @@local.autocommit := ON`, `SET @x = 1, autocommit = 1` → `StmtImplicitCommit`.
    - `/*!80000 ALTER TABLE t ADD c INT */` & `/*M!100600 CREATE SEQUENCE s */` → `StmtImplicitCommit`.
    - `START REPLICA`, `STOP SLAVE`, `CHANGE REPLICATION SOURCE TO ...` → `StmtImplicitCommit`.
  - Unit test di `internal/driver/mysqlsession/session_test.go`:
    - `TestCancelExecution_IgnoresErr1094AndFallsBackToRDSKillOn1095`.
- **Kriteria selesai**:
  - [ ] Seluruh variasi `SET [LOCAL|SESSION] autocommit`, perintah replikasi, dan DDL berbungkus executable comment dikenali sebagai `StmtImplicitCommit`.
  - [ ] `CancelExecution` menangani `Error 1094` tanpa menjatuhkan koneksi sesi dan mencoba `CALL mysql.rds_kill_query(?)` saat `KILL QUERY` ditolak `Error 1095`/`1227`.

---

### MY-17 — Default SSL/TLS `disable` pada koneksi baru mengirim kredensial cleartext & menggagalkan cold-login `caching_sha2_password`
- **Kategori / Prio / Effort**: `HAPUS` / `P2` / `S`
- **Lokasi**:
  - `frontend/src/components/modals/ConnectionDialog.tsx:232` (inisialisasi form `sslMode`)
  - `internal/manager/mysql_tls.go:27-36, 48-50` (`configureMySQLTLS`)
  - `internal/manager/mysql_tls_test.go:62, 91`
- **Masalah**:
  1. **Default `sslMode: 'disable'` berbahaya & merusak autentikasi MySQL 8.0+**: Koneksi baru di `ConnectionDialog.tsx:232` menyetel `sslMode: 'disable'` (dan `mysql_tls.go:34` memetakan `SSLMode == ""` tanpa file sertifikat ke `mc.TLSConfig = "false"`). Padahal:
     - Server MySQL 5.7+/8.0+/8.4+ dan MariaDB 10.4+/11.4+ sudah mengaktifkan TLS secara otomatis, dan CLI resmi `mysql` / `mariadb` memakai default **`PREFERRED`** (pakai TLS bila server mendukung, fallback plaintext bila server lokal tidak ber-TLS).
     - Pada MySQL 8.0/8.4, plugin autentikasi default adalah **`caching_sha2_password`**. Ketika user belum ada di cache memori server (mis. baru restart MySQL atau user baru dibuat) dan koneksi memakai `TLSConfig = "false"` tanpa `ServerPubKey`, autentikasi penuh **selalu ditolak server** dengan `auth plugin: caching_sha2_password reported error: Authentication requires secure connection`!
  2. **Sertifikat client timpang diabaikan diam-diam (`mysql_tls.go:28, 75`)**: Jika pengguna mengisi `SSLCertPath` tetapi lupa mengisi `SSLKeyPath` (atau sebaliknya), `hasCertPair` bernilai `false` sehingga sertifikat client diabaikan diam-diam alih-alih gagal cepat (*fail-closed*) dengan pesan jelas (terlihat di `mysql_tls_test.go:62, 70`).
- **Dampak**: Kredensial dan data query dikirim tanpa enkripsi meskipun server mendukung TLS, user MySQL 8.0/8.4 baru gagal login sampai login dulu lewat CLI lain untuk mengisi cache SHA2, dan salah konfigurasi pasangan cert/key mTLS membingungkan pengguna.
- **Cara reproduksi**:
  1. Jalankan container segar `mysql:8.4`, buat user `CREATE USER 'dev'@'%' IDENTIFIED BY 'Rahasia123!'; GRANT ALL ON *.* TO 'dev'@'%';`.
  2. Buat koneksi MySQL baru di DHub tanpa mengubah dropdown SSL Mode (default `Disable`) lalu klik **Test Connection**.
  3. Gagal dengan `Authentication requires secure connection`! Begitu SSL Mode diubah ke `Preferred`, koneksi langsung berhasil.
- **Langkah perbaikan**:
  1. Ubah default `sslMode` untuk koneksi baru `mysql` dan `mariadb` di `ConnectionDialog.tsx` menjadi `'preferred'` (biarkan koneksi lama yang secara eksplisit tersimpan dengan `'disable'` tetap memakai `'disable'` agar tidak memutus setup khusus). Di `mysql_tls.go:34`, petakan `SSLMode == ""` (tidak disetel) ke `"preferred"` untuk koneksi TCP (`mc.Net != "unix"`).
  2. Di `configureMySQLTLS` (`mysql_tls.go:28, 75`), terapkan *fail-closed* bila hanya salah satu dari `SSLCertPath` atau `SSLKeyPath` yang diisi (dan `mode != "disable"`): kembalikan error `"both SSL client certificate and private key must be provided together"`. Perbarui kasus `"cert without key"` di `mysql_tls_test.go:62`.
  3. *(Opsional tambahan kenyamanan)* Dukung juga `options.serverPubKeyPath` (`mysqldriver.RegisterServerPubKey`) untuk skenario langka di mana user sengaja memilih `SSLMode = "disable"` pada jaringan privat ke MySQL 8 `caching_sha2_password`.
- **Test yang harus ditambah**:
  - Perbarui `internal/manager/mysql_tls_test.go`:
    - `empty mode without files` pada TCP memetakan `mc.TLSConfig = "preferred"` (dan `"false"` bila `mc.Net == "unix"`).
    - `cert without key` dan `key without cert` mengembalikan error *fail-closed*.
- **Kriteria selesai**:
  - [ ] Koneksi MySQL & MariaDB TCP baru memakai `preferred` secara default sehingga login dingin `caching_sha2_password` MySQL 8.0/8.4 langsung berhasil dan terenkripsi.
  - [ ] Pengisian `SSLCertPath` tanpa `SSLKeyPath` (atau sebaliknya) ditolak dengan pesan error eksplisit.

---

### MY-18 — Collation ID `> 255` (`utf8mb4_0900_as_cs`, `utf8mb4_uca1400_ai_ci`) diabaikan diam-diam & bug target SSH tunnel / `unixSocket`
- **Kategori / Prio / Effort**: `BUG` / `P2` / `S`
- **Lokasi**:
  - `internal/manager/mysql_config.go:68-74` (`newMySQLConfig`)
  - `internal/driver/mysqlconn/mysqlconn.go:57-75` (`initConnector.Connect`)
  - `internal/manager/session_manager.go:404-414, 708-746` (`createDriver`, `resolveSSHRemoteTarget`)
  - `frontend/src/components/modals/CreateTableModal.tsx:3634, 3723, 3741` (pilihan charset/collation)
- **Masalah**:
  1. **Collation modern MySQL 8 & MariaDB 11 diabaikan diam-diam oleh `go-sql-driver/mysql`**:
     - Di `go-sql-driver/mysql@v1.10.1/collations.go:19-249`, peta `collations` hanya berisi ID `1..255` karena paket handshake MySQL hanya menyediakan 1 byte untuk `collation_id`. Satu-satunya collation `0900` di dalam peta tersebut hanyalah `utf8mb4_0900_ai_ci` (ID 255).
     - Seluruh collation MySQL 8.0 lainnya (`utf8mb4_0900_as_cs` ID 278, `utf8mb4_0900_as_ci` ID 305, `utf8mb4_0900_bin` ID 309) serta **default baru MariaDB 10.10+/11.4** (`utf8mb4_uca1400_ai_ci`, `utf8mb4_uca1400_as_cs`) memiliki ID `> 255`!
     - Di `packets.go:341-350`, ketika `mc.cfg.Collation` tidak ditemukan di peta `collations` dan `mc.cfg.charsets` kosong (`mysql_config.go:73` hanya mengisi `mc.Collation`), driver **diam-diam membuang pilihan pengguna dan mengirim ID `45` (`utf8mb4_general_ci`)** tanpa menjalankan `SET NAMES`! (Dan bila `charset` diisi bersamaan dengan collation ID `> 255`, `packets.go:348` justru gagal error `unknown collation`!).
  2. **Target SSH tunnel & konflik `unixSocket`**:
     - Di `session_manager.go:734-744` (`resolveSSHRemoteTarget`), rantai fallback port default ketika `Port <= 0` mencantumkan `postgres`, `clickhouse`, `mongodb`, `redis`, `mssql`, `oracle`, tetapi **melupakan `mysql` dan `mariadb` (`3306`)**, serta belum mem-parse URI `mysql://` / `mariadb://` bila pengguna menempelkan URI di field Host.
     - Di `mysql_config.go:68-70`, jika `opts.UnixSocket != ""` tersisa di `OptionsJSON` sementara `cfg.SSHEnabled == true`, kode tetap menimpa `mc.Net = "unix"` sehingga mencari file soket di komputer lokal pengguna alih-alih melewati tunnel TCP SSH!
  3. **Pilihan `utf8_general_ci` (`utf8mb3`) usang di `CreateTableModal.tsx:3634, 3723, 3741`**: Menawarkan `utf8` 3-byte yang terdepresiasi di MySQL 8.0+ (dan gagal menyimpan karakter 4-byte/emoji), serta belum menyertakan `utf8mb4_uca1400_ai_ci` untuk MariaDB.
- **Dampak**: Pengaturan collation sesi pengguna diabaikan tanpa peringatan (menyebabkan error `Illegal mix of collations` saat membandingkan variabel sesi/literal dengan kolom `utf8mb4_0900_as_cs` atau `utf8mb4_uca1400_ai_ci`), gagal konek SSH bila port dibiarkan kosong, dan pembuatan tabel baru dengan charset `utf8` 3-byte usang.
- **Cara reproduksi**:
  1. Pada koneksi MySQL 8.0, isi opsi `collation` dengan `"utf8mb4_0900_as_cs"`, sambungkan, lalu jalankan `SELECT @@collation_connection;`.
  2. Hasilnya **`utf8mb4_general_ci`** (bukan `utf8mb4_0900_as_cs`)!
- **Langkah perbaikan**:
  1. Validasi `opts.Collation` dengan pola ketat identifier `^[a-zA-Z0-9_]+$`. Di `mysqlconn.OpenPool` / `initConnector.Connect` (`internal/driver/mysqlconn/mysqlconn.go`), untuk setiap collation yang tidak dapat diwakili handshake 1-byte (atau selalu bila `opts.Collation != ""`), jalankan `SET NAMES '<charset_prefix>' COLLATE '<collation>'` (di mana `charset_prefix` adalah bagian sebelum `_` pertama, mis. `utf8mb4`) sebelum `initSQL` pengguna, dan kosongkan `mc.Collation` bila ID-nya `> 255` agar `go-sql-driver/mysql` tidak gagal `unknown collation`.
  2. Di `mysql_config.go:68`, abaikan `opts.UnixSocket` ketika `cfg.SSHEnabled` bernilai `true` (kecuali kelak mendukung forwarding soket Unix jarak jauh).
  3. Di `session_manager.go:734-744`, tambahkan `else if cfg.Driver == "mysql" || cfg.Driver == "mariadb" { remotePort = 3306 }` serta parsing URI `mysql://user:pass@host:port/db` konsisten dengan driver lain.
  4. Di `CreateTableModal.tsx`, ganti opsi `utf8_*` dengan `utf8mb4_0900_ai_ci` / `utf8mb4_0900_as_cs` / `utf8mb4_bin` untuk MySQL dan `utf8mb4_uca1400_ai_ci` / `utf8mb4_general_ci` / `utf8mb4_unicode_ci` / `utf8mb4_bin` untuk MariaDB.
- **Test yang harus ditambah**:
  - `internal/manager/mysql_config_test.go`:
    - `TestNewMySQLConfig_SSHIgnoresLocalUnixSocket`.
    - `TestResolveSSHRemoteTarget_MySQLDefaultPort3306`.
  - `internal/driver/mysqlconn/mysqlconn_test.go`:
    - `TestInitConnector_AppliesExtendedCollationViaSetNames` (`utf8mb4_0900_as_cs` & `utf8mb4_uca1400_ai_ci`, serta menolak injeksi karakter non-identifier pada nama collation).
- **Kriteria selesai**:
  - [ ] `SELECT @@collation_connection` mengembalikan collation tepat yang diminta pengguna termasuk `utf8mb4_0900_as_cs`, `utf8mb4_0900_bin`, dan `utf8mb4_uca1400_ai_ci`.
  - [ ] SSH tunnel MySQL/MariaDB menggunakan port default `3306` saat port kosong dan tidak tertimpa `unixSocket` lokal.
  - [ ] Dropdown charset/collation di Designer memprioritaskan `utf8mb4` sesuai engine (MySQL vs MariaDB).

---

### MY-19 — Activity Monitor gagal pada MySQL `< 8.0.22` / `5.7`, memotong `SHOW GLOBAL VARIABLES` di 500 baris, dan memotong InnoDB Status
- **Kategori / Prio / Effort**: `BUG` / `P2` / `S`
- **Lokasi**:
  - `frontend/src/components/monitor/ActivityMonitor.tsx:72-86` (`LOCK_QUERIES`, `REPLICATION_QUERIES`)
  - `frontend/src/components/monitor/ActivityMonitor.tsx:119` (`limit: 500` pada `ExecuteQuery`)
  - `frontend/src/components/monitor/ActivityMonitor.tsx:165-176, 547` (`fetchInnodbStatus` dan rendering sel `truncate`)
- **Masalah**:
  1. **Inkompatibilitas SQL antar-versi**:
     - `REPLICATION_QUERIES.mysql = 'SHOW REPLICA STATUS'` (`:83`): gagal syntax error pada MySQL 5.7 dan MySQL 8.0.0–8.0.21 (di mana perintahnya masih `SHOW SLAVE STATUS`, sedangkan MySQL 8.4 telah menghapus `SHOW SLAVE STATUS`!). Pada MariaDB (`:84`), `SHOW ALL SLAVES STATUS` terdepresiasi di MariaDB 10.5+/11.x (digantikan `SHOW ALL REPLICAS STATUS`).
     - `LOCK_QUERIES.mysql` (`:75`) memakai `performance_schema.data_lock_waits` yang baru ada di MySQL 8.0 (MySQL 5.7 memakai `sys.innodb_lock_waits` / `information_schema.innodb_lock_waits`), sedangkan `LOCK_QUERIES.mariadb` (`:74`) gagal error jika plugin `METADATA_LOCK_INFO` / tabel `innodb_lock_waits` tidak dimuat.
  2. **Pemotongan `SHOW GLOBAL VARIABLES` & `SHOW GLOBAL STATUS` pada baris ke-500 (`:119`)**: `runMonitorQuery` meneruskan `limit: 500`. MySQL 8.0/8.4 memiliki **> 650 variabel sistem global**! Karena `SHOW GLOBAL VARIABLES` diurutkan alfabetis, seluruh variabel penting berawalan huruf `s`–`z` (**`sql_mode`, `system_time_zone`, `time_zone`, `tls_version`, `transaction_isolation`, `version`, `wait_timeout`**) terpotong dan hilang dari tab Variables!
  3. **Laporan `SHOW ENGINE INNODB STATUS` tidak terbaca (`:165-176, 547`)**: Kolom `Status` berisi laporan diagnostik teks panjang (5.000–20.000 karakter multi-baris berisi `LATEST DETECTED DEADLOCK`, `TRANSACTIONS`, `BUFFER POOL`), tetapi ditampilkan di tabel umum dengan class `max-w-md truncate` (hanya 1 baris ~50 karakter pertama `===================================== 2026-...` yang terlihat!).
- **Dampak**: Tab Variables kehilangan variabel krusial seperti `sql_mode` dan `version`, tab InnoDB tidak bisa dipakai mendiagnosis deadlock, dan tab Locks/Replication error pada MySQL 5.7 / 8.0 lama / MariaDB tanpa plugin lock.
- **Cara reproduksi**:
  1. Buka **Activity Monitor** pada MySQL 8.0 → klik tab **Variables** → ketik `sql_mode` atau `wait_timeout` di kotak filter: **0 hasil** karena sudah terpotong di baris ke-500!
  2. Klik tab **InnoDB**: teks `SHOW ENGINE INNODB STATUS` terpotong menjadi `=====================================...` dalam satu baris sempit.
- **Langkah perbaikan**:
  1. Naikkan `limit` pada `runMonitorQuery` untuk tab `variables` dan `status` menjadi `5000` (atau `0` tanpa batas untuk `SHOW GLOBAL VARIABLES` / `SHOW GLOBAL STATUS`).
  2. Render tab **InnoDB** (`activeTab === 'innodb'`) menggunakan panel teks monospasi penuh (`<pre className="whitespace-pre-wrap font-mono text-xs overflow-auto select-text">`) lengkap dengan tombol **Copy Full Report** dan lompatan cepat ke bagian `LATEST DETECTED DEADLOCK` / `TRANSACTIONS`.
  3. Untuk tab **Replication** & **Locks**: coba query modern terlebih dahulu (`SHOW REPLICA STATUS` / `SHOW ALL REPLICAS STATUS`, `performance_schema.data_lock_waits`), dan bila gagal syntax/missing table, otomatis fallback ke query versi sebelumnya (`SHOW SLAVE STATUS` / `SHOW ALL SLAVES STATUS`, `sys.innodb_lock_waits`), atau tampilkan panduan mengaktifkan plugin `innodb_lock_waits` pada MariaDB.
- **Test yang harus ditambah**:
  - Unit test Vitest `ActivityMonitor.mysql.test.tsx`:
    - Memastikan tab `variables` meminta `limit >= 5000` sehingga variabel `wait_timeout` di indeks ke-620 tetap tampil.
    - Memastikan tab `innodb` merender blok `<pre>` utuh (bukan sel `truncate`) dan fallback `SHOW REPLICA STATUS` → `SHOW SLAVE STATUS` bekerja saat error 1064.
- **Kriteria selesai**:
  - [ ] Seluruh variabel sistem MySQL 8.0/8.4 (`sql_mode`, `time_zone`, `version`, `wait_timeout`) muncul lengkap di tab Variables.
  - [ ] Output `SHOW ENGINE INNODB STATUS` tampil utuh multi-baris dan dapat disalin.
  - [ ] Tab Replication dan Locks memiliki fallback anggun untuk MySQL 5.7, MySQL 8.0/8.4, dan MariaDB 10.x/11.x.

---

### MY-20 — Pesan `SHOW WARNINGS` hilang pada `EXPLAIN`, `OPTIMIZE`/`CHECK`/`REPAIR TABLE`, dan `SELECT`
- **Kategori / Prio / Effort**: `BUG` / `P2` / `S`
- **Lokasi**:
  - `internal/driver/executor.go:386-412, 430-433` (`ExecuteStatementsWithDialect`, `fetchMySQLWarnings`)
  - *(Rujuk `plan_shared.md` untuk pipeline umum di `executor.go`.)*
- **Masalah**:
  - Di `executor.go:430-433`, fungsi `fetchMySQLWarnings(ctx, db, res)` hanya dipanggil pada cabang `else` (`ExecContext`, yaitu DML/DDL non-resultset). Pada cabang `isSelect` (`QueryContext` di `:348-412`), `fetchMySQLWarnings` **tidak pernah dipanggil**!
  - Padahal di MySQL & MariaDB:
    1. `EXPLAIN SELECT ...` / `EXPLAIN FORMAT=JSON SELECT ...` selalu menaruh query hasil optimasi/rewrite di `SHOW WARNINGS` (`Level: Note, Code: 1003`).
    2. `OPTIMIZE TABLE`, `ANALYZE TABLE`, `CHECK TABLE`, dan `REPAIR TABLE` diklasifikasikan sebagai `isSelect == true` (`splitter.go:872-884`) karena mengembalikan tabel status.
    3. `SELECT` yang mengalami konversi tipe tak sempurna (`CAST('abc' AS UNSIGNED)`), pembagian nol (`1/0`), pemotongan tanggal, atau fungsi usang menghasilkan warning penting yang hilang dari tab Messages/Notices worksheet.
- **Dampak**: Pengguna tidak melihat query hasil rewrite optimizer setelah `EXPLAIN`, serta kehilangan peringatan pemotongan data/pembagian nol pada `SELECT`.
- **Cara reproduksi**:
  1. Di SQL Worksheet MySQL/MariaDB, jalankan `EXPLAIN SELECT 1 + 1;` atau `SELECT CAST('bukan_angka' AS UNSIGNED);`.
  2. Tab hasil menampilkan baris, tetapi tab **Messages / Notices** tidak menampilkan `Note [1003]` maupun `Warning [1292] Truncated incorrect INTEGER value`.
- **Langkah perbaikan**:
  1. Perhatikan batasan `go-sql-driver/mysql@v1.10.1`: paket OK/EOF pada protokol teks membaca jumlah warning server namun tidak mengeksposnya ke `database/sql`. Memanggil `SHOW WARNINGS` pada *setiap* query internal (seperti autocomplete/metadata/grid browse) akan menambah 1 round-trip yang tidak perlu, **tetapi** `fetchMySQLWarnings` hanya relevan bila dieksekusi pada koneksi **yang sama**!
  2. Perhatikan bug halus yang juga ada di `:432` saat ini: jika `db` adalah `*sql.DB` (pool metadata, bukan `*sql.Conn` sesi tab!), memanggil `db.QueryContext(ctx, "SHOW WARNINGS LIMIT 50")` dapat mengambil koneksi **berbeda** dari pool yang tidak memiliki warning statement sebelumnya!
  3. Oleh karena itu:
     - Hanya jalankan `fetchMySQLWarnings` apabila `db` merupakan koneksi terikat tunggal (`*sql.Conn` atau `*sql.Tx`, seperti seluruh eksekusi SQL Worksheet di `mysqlsession`!), **bukan** pada `*sql.DB` pool umum.
     - Pada koneksi terikat tersebut, panggil `fetchMySQLWarnings` baik sesudah `ExecContext` maupun sesudah `rows.Close()` pada `QueryContext` (khusus statement interaktif worksheet atau minimal untuk `EXPLAIN` dan `SELECT`/`SHOW`/`OPTIMIZE`/`CHECK`).
- **Test yang harus ditambah**:
  - Tambahkan ke `internal/driver/executor_mysql_test.go`:
    - `TestExecuteStatements_FetchesWarningsAfterExplainAndSelectOnPinnedConn`: memverifikasi `Notices` terisi setelah `rows.Close()` pada `*sql.Conn` dan tidak bocor ke koneksi pool lain.
- **Kriteria selesai**:
  - [ ] Menjalankan `EXPLAIN SELECT ...` atau `SELECT CAST('abc' AS UNSIGNED)` di SQL Worksheet menampilkan daftar `Warning`/`Note` dari `SHOW WARNINGS` di panel pesan.
  - [ ] `SHOW WARNINGS` hanya dijalankan pada koneksi tunggal yang sama (`*sql.Conn` / `*sql.Tx`), tidak pernah diacak lintas koneksi `*sql.DB`.

---

### MY-21 — Integrasi `GetServerInfo` ke frontend untuk kapabilitas dinamis per versi MySQL/MariaDB & modal Create/Alter Sequence MariaDB
- **Kategori / Prio / Effort**: `FITUR` / `P2` / `M`
- **Lokasi**:
  - `internal/services/schema_service.go:95-104` (`GetServerInfo`)
  - `internal/driver/mysqlmeta/server_info.go:55-149` (`DetectServerInfo`)
  - `frontend/src/utils/driverCapabilities.ts:177-205` (`mysql` & `mariadb` capabilities)
  - `frontend/src/components/layout/DatabaseExplorer.tsx:6860-6904` (node `sequences` MariaDB)
  - `frontend/src/components/modals/ExplorerSchemaModals.tsx`
- **Masalah**:
  1. Backend sudah mengimplementasikan `SchemaService.GetServerInfo(connectionID)` yang mendeteksi `Flavor` (`mysql`, `mariadb`, `percona`, `tidb`, `aurora`), versi mayor/minor/patch, dan 8 flag kapabilitas (`SupportsCheckConstraints`, `SupportsInvisibleColumns`, `SupportsInvisibleIndexes`, `SupportsIgnoredIndexes`, `SupportsDescendingIndexes`, `SupportsRoles`, `SupportsExplainAnalyze`, `SupportsExplainTree`, `SupportsFunctionalIndexes`). Namun hasil pencarian di `frontend/src` menunjukkan **`GetServerInfo` belum pernah dipanggil sama sekali oleh frontend**! Akibatnya:
     - Koneksi ke server MariaDB yang dikonfigurasi pengguna memakai driver `"mysql"` kehilangan fitur MariaDB (dan sebaliknya).
     - MySQL 5.7 masih ditawari `CHECK` constraint yang diabaikan diam-diam oleh server MySQL 5.7, kolom `INVISIBLE`, dan `EXPLAIN ANALYZE`.
  2. Untuk MariaDB (`>= 10.3`), Database Explorer sudah menampilkan folder **Sequences**, mendukung Open DDL & Drop Sequence, tetapi **belum memiliki modal Create / Alter Sequence** (`START WITH`, `INCREMENT BY`, `MINVALUE`, `MAXVALUE`, `CACHE`, `CYCLE`) serta belum menyediakan autocomplete/pilihan `NEXT VALUE FOR <seq>` sebagai default kolom di Table Designer.
- **Dampak**: UI menampilkan opsi yang gagal pada versi server lama atau menyembunyikan fitur saat MariaDB diakses via driver `mysql`, serta pengguna MariaDB harus menulis DDL `CREATE SEQUENCE` secara manual.
- **Cara reproduksi**:
  1. Klik kanan folder **Sequences** pada database MariaDB 10.11 di Database Explorer: tidak ada menu **Create Sequence...**.
  2. Hubungkan MySQL 5.7: UI tetap menampilkan fitur khusus MySQL 8.0 (`EXPLAIN ANALYZE`, `INVISIBLE`).
- **Langkah perbaikan**:
  1. Panggil `GetServerInfo(connId)` sekali saat sesi koneksi berhasil dibuka di frontend, simpan di store sesi koneksi (`serverInfoByConnId[connId]`), dan gunakan untuk menyesuaikan `getDriverCapabilities(driver, serverInfo)` (termasuk bila `driver === 'mysql'` tetapi `serverInfo.flavor === 'mariadb'`).
  2. Tambahkan `CreateSequenceModal` (atau perluas `ExplorerSchemaModals.tsx` yang sudah memiliki modal sejenis bila ada untuk Postgres) bagi MariaDB (`serverInfo.flavor === 'mariadb'` versi `>= 10.3`):
     - Field: Nama sequence, `START WITH`, `INCREMENT BY`, `MINVALUE` / `NOMINVALUE`, `MAXVALUE` / `NOMAXVALUE`, `CACHE` / `NOCACHE`, toggle `CYCLE`, dan engine (`InnoDB` / `MyISAM`).
     - Tambahkan item menu klik kanan **Create Sequence...** dan **Restart / Alter Sequence...** pada folder/item `sequences` di `DatabaseExplorer.tsx`.
- **Test yang harus ditambah**:
  - Unit test Go di `internal/driver/mysqlmeta/server_info_test.go` untuk tambahan flag `SupportsSequences` (`MariaDB >= 10.3`) dan `SupportsVector` (`MySQL >= 9.0` atau `MariaDB >= 11.7`).
  - Unit test Vitest untuk builder SQL `CREATE SEQUENCE` / `ALTER SEQUENCE` MariaDB dan pemetaan `getDriverCapabilities` berbasis `ServerInfo`.
- **Kriteria selesai**:
  - [ ] Frontend mengambil dan menyimpan `ServerInfo` saat koneksi aktif serta menyesuaikan kapabilitas UI berdasarkan versi/flavor nyata server.
  - [ ] Pengguna MariaDB 10.3+ dapat membuat dan mengubah Sequence melalui UI modal di Database Explorer.

---

### MY-22 — Manajemen Event Scheduler lengkap (status, jadwal, toggle `ENABLE`/`DISABLE`, indikator `@@event_scheduler`, Create Event)
- **Kategori / Prio / Effort**: `FITUR` / `P2` / `M`
- **Lokasi**:
  - `internal/driver/mysql/mysql.go:236-247` (`ListObjects` cabang `event`)
  - `internal/driver/mariadb/mariadb.go:239-250` (`ListObjects` cabang `event`)
  - `frontend/src/components/layout/DatabaseExplorer.tsx:2595-2664, 6905-6949`
- **Masalah**:
  - MySQL dan MariaDB memiliki penjadwal tugas bawaan (**Event Scheduler**). Saat ini `ListObjects` hanya membaca `EVENT_NAME` dan `EVENT_COMMENT` dari `information_schema.events` tanpa membaca `STATUS` (`ENABLED`, `DISABLED`, `SLAVESIDE_DISABLED`), `EVENT_TYPE` (`ONE TIME` vs `RECURRING`), maupun jadwal (`INTERVAL_VALUE`, `INTERVAL_FIELD`, `EXECUTE_AT`).
  - Di Database Explorer, item event hanya bisa dibuka DDL-nya atau dihapus (`DROP EVENT`); belum ada aksi cepat **Enable Event** / **Disable Event** (`ALTER EVENT \`db\`.\`ev\` ENABLE|DISABLE`), belum ada template/wizard **Create Event...**, dan pengguna tidak diberi tahu bila variabel global `@@event_scheduler` di server sedang bernilai `OFF` (sehingga event `ENABLED` tidak pernah berjalan!).
- **Dampak**: DBA/developer tidak dapat memantau event mana yang aktif vs mati dari Explorer, tidak sadar ketika daemon `event_scheduler = OFF`, dan harus mengetik sintaks `CREATE/ALTER EVENT` secara manual.
- **Cara reproduksi**:
  1. Buat `CREATE EVENT ev_cleanup ON SCHEDULE EVERY 1 DAY DISABLE DO DELETE FROM logs WHERE created_at < NOW() - INTERVAL 30 DAY;`.
  2. Lihat folder **Scheduled Events** di Database Explorer: `ev_cleanup` tampil tanpa badge `DISABLED` dan klik kanan tidak memiliki tombol Enable/Disable.
- **Langkah perbaikan**:
  1. Perkaya query `information_schema.events` di `mysql.go` & `mariadb.go` agar menyertakan ringkasan jadwal dan status pada metadata objek (mis. `Status: "DISABLED"`, jadwal `"EVERY 1 DAY"` di `Comment`/subtitle objek).
  2. Di `DatabaseExplorer.tsx`, tampilkan badge status (`ENABLED` hijau / `DISABLED` abu-abu), tambahkan menu klik kanan **Enable Event** (`ALTER EVENT \`db\`.\`name\` ENABLE;`), **Disable Event** (`ALTER EVENT \`db\`.\`name\` DISABLE;`), dan **Create Scheduled Event...** (membuka template worksheet/modal berisi kerangka `CREATE EVENT ... ON SCHEDULE EVERY ... DO BEGIN ... END`).
  3. Saat folder **Scheduled Events** dibuka, periksa `SELECT @@GLOBAL.event_scheduler;` dan tampilkan indikator kecil bila bernilai `OFF` (dengan tombol opsional `SET GLOBAL event_scheduler = ON` bagi admin).
- **Test yang harus ditambah**:
  - Test integrasi di `mysqlsuite/suite.go` untuk introspeksi status & jadwal `EVENT` serta toggle `ALTER EVENT ... DISABLE/ENABLE`.
  - Unit test Vitest untuk pembentukan SQL `ALTER EVENT \`db\`.\`ev\` ENABLE | DISABLE`.
- **Kriteria selesai**:
  - [ ] Setiap item Scheduled Event di Explorer menampilkan status aktif/nonaktif dan ringkasan jadwalnya.
  - [ ] Menu klik kanan mendukung Enable, Disable, dan Create Scheduled Event dengan pengutipan identifier aman.
  - [ ] Status global `@@event_scheduler` ditampilkan jelas kepada pengguna.

---

### MY-23 — Tampilan dan manajemen Partisi Tabel (`RANGE`, `LIST`, `HASH`, `KEY`) di Table Designer dan Database Explorer
- **Kategori / Prio / Effort**: `FITUR` / `P2` / `M`
- **Lokasi**:
  - `internal/driver/mysqlschema/table_details.go:73-88` (`FetchTablePartitions`)
  - `internal/driver/mysql/mysql.go:290-298`, `internal/driver/mariadb/mariadb.go:293-301` (`GetTableStructure`)
  - `frontend/src/utils/driverCapabilities.ts:182, 203` (`supportsPartitions: false`)
  - `frontend/src/components/modals/CreateTableModal.tsx`, `frontend/src/components/layout/DatabaseExplorer.tsx`
- **Masalah**:
  - Backend sebenarnya **sudah** mengambil daftar partisi tabel dari `information_schema.partitions` (`PARTITION_NAME`, `PARTITION_METHOD`, `PARTITION_EXPRESSION`, `PARTITION_DESCRIPTION`, `TABLE_ROWS`, ukuran data/indeks) ke `TableStructure.Partitions`!
  - Namun `driverCapabilities.ts` masih menyetel `supportsPartitions: false` untuk `mysql` (`:182`) dan `mariadb` (`:203`), sehingga seluruh data partisi yang sudah di-query setiap kali `GetTableStructure` dipanggil terbuang percuma dan pengguna tidak bisa melihat daftar partisi, ukuran per partisi, maupun menjalankan operasi umum seperti `ALTER TABLE ... TRUNCATE PARTITION`, `DROP PARTITION`, atau `ADD PARTITION`.
- **Dampak**: Tabel transaksi/log besar MySQL & MariaDB yang dipartisi bulanan (`RANGE COLUMNS(created_at)`) terlihat seperti tabel biasa tanpa visibilitas partisi maupun manajemen retensi partisi.
- **Cara reproduksi**:
  1. Buat tabel berpartisi `CREATE TABLE logs (id INT, dt DATE, PRIMARY KEY (id, dt)) PARTITION BY RANGE (YEAR(dt)) (PARTITION p2025 VALUES LESS THAN (2026), PARTITION pmax VALUES LESS THAN MAXVALUE);`.
  2. Buka Table Designer / Properties pada `logs`: tidak ada informasi partisi sama sekali.
- **Langkah perbaikan**:
  1. Ubah `supportsPartitions: true` untuk `mysql` dan `mariadb` di `driverCapabilities.ts`.
  2. Tambahkan tab **Partitions** pada Table Designer / Table Inspector untuk menampilkan tabel partisi (`Name`, `Method`, `Expression`, `Values / Description`, `Estimated Rows`, `Data Size`, `Index Size`) dari `structure.partitions`.
  3. Sediakan aksi aman dengan pratinjau DDL sebelum eksekusi: **Add Partition** (`ALTER TABLE \`db\`.\`t\` ADD PARTITION (PARTITION \`p\` VALUES LESS THAN (...))`), **Truncate Partition** (`ALTER TABLE \`db\`.\`t\` TRUNCATE PARTITION \`p\`` — mengosongkan data partisi tanpa menghapus definisinya), dan **Drop Partition** (dengan konfirmasi penghapusan data permanen).
- **Test yang harus ditambah**:
  - Test integrasi di `mysqlsuite/suite.go`: membuat tabel `PARTITION BY RANGE`, memanggil `GetTableStructure`, dan memverifikasi `structure.Partitions` berisi `p2025` & `pmax` lengkap dengan metode dan deskripsinya.
  - Unit test Vitest untuk generator DDL `ADD PARTITION`, `TRUNCATE PARTITION`, dan `DROP PARTITION`.
- **Kriteria selesai**:
  - [ ] `supportsPartitions` bernilai `true` untuk MySQL & MariaDB dan daftar partisi beserta ukurannya tampil di UI.
  - [ ] Pengguna dapat menambah, mengosongkan (`TRUNCATE PARTITION`), dan menghapus partisi dengan pratinjau SQL yang tervalidasi.

---

### MY-24 — Manajemen Role MySQL 8.0+ & MariaDB (`CREATE/DROP ROLE`, `GRANT role TO user`, `SET DEFAULT ROLE`) di `UserManager`
- **Kategori / Prio / Effort**: `FITUR` / `P2` / `M`
- **Lokasi**:
  - `frontend/src/components/users/UserManager.tsx:217-293, 513-564`
  - `internal/driver/mysqlmeta/server_info.go:136, 146` (`SupportsRoles`)
- **Masalah**:
  - Baik MySQL 8.0+ maupun MariaDB 10.0.5+ mengandalkan **Role** untuk manajemen hak akses modern, namun sintaks keduanya **berbeda secara fundamental**:
    - **MySQL 8.0+**: Role memiliki format akun `'role_name'@'%'` (tersimpan di `mysql.default_roles` & `mysql.role_edges`); pemberian default role memakai `SET DEFAULT ROLE ALL TO 'u'@'h'` atau `SET DEFAULT ROLE 'r'@'%' TO 'u'@'h'`.
    - **MariaDB**: Role tidak memiliki bagian `@host` (`CREATE ROLE 'role_name'`, tersimpan dengan `is_role: true` di `mysql.global_priv` & `mysql.roles_mapping`); pemberian default role memakai `SET DEFAULT ROLE 'role_name' FOR 'u'@'h'` (kata `FOR`, bukan `TO`!).
  - Saat ini `UserManager.tsx` belum mendukung pembuatan/penghapusan Role maupun penugasan Role ke user pada MySQL & MariaDB.
- **Dampak**: Organisasi yang mengelola hak akses berbasis Role di MySQL 8 atau MariaDB tidak dapat mengelola Role atau keanggotaan Role dari UserManager DHub.
- **Cara reproduksi**:
  1. Buka **User Manager** pada koneksi MySQL 8.0 atau MariaDB 10.11: hanya terdapat daftar Users tanpa tab/manajemen Roles untuk MySQL/MariaDB.
- **Langkah perbaikan**:
  1. Ketika `serverInfo.supportsRoles` aktif:
     - Untuk **MySQL 8.0+**: query daftar role dan pemetaan dari `mysql.role_edges` & `mysql.default_roles` (dengan fallback `SHOW GRANTS` bila akses tabel sistem terbatas). Gunakan `CREATE ROLE 'r'`, `DROP ROLE 'r'`, `GRANT 'r' TO 'u'@'h'`, `REVOKE 'r' FROM 'u'@'h'`, dan `SET DEFAULT ROLE ALL TO 'u'@'h'`.
     - Untuk **MariaDB**: query role dari `information_schema.applicable_roles` / `mysql.global_priv` (`JSON_EXTRACT(Priv, '$.is_role') = 1`) dan `mysql.roles_mapping`. Gunakan `CREATE ROLE \`r\``, `DROP ROLE \`r\``, `GRANT \`r\` TO 'u'@'h'`, `REVOKE \`r\` FROM 'u'@'h'`, dan `SET DEFAULT ROLE \`r\` FOR 'u'@'h'` (atau `NONE FOR 'u'@'h'`).
  2. Pisahkan tampilan **Users** dan **Roles** di `UserManager.tsx` agar tombol Lock Account / Change Password tidak muncul pada Role.
- **Test yang harus ditambah**:
  - Unit test Vitest `UserManager.mysql.test.ts` yang memverifikasi perbedaan sintaks `SET DEFAULT ROLE ... TO` (MySQL 8) vs `SET DEFAULT ROLE ... FOR` (MariaDB) serta pengutipan identifier role/user.
- **Kriteria selesai**:
  - [ ] Admin dapat membuat Role, menghapus Role, memberi hak ke Role, menugaskan Role ke User, dan menyetel Default Role baik pada MySQL 8.0+ maupun MariaDB 10.3+.

---

### MY-25 — Penampilan & penyuntingan ramah pengguna untuk tipe Spatial/GIS (`WKT`/`SRID`) dan `VECTOR` (MySQL 9.0 / MariaDB 11.7)
- **Kategori / Prio / Effort**: `FITUR` / `P3` / `M`
- **Lokasi**:
  - `internal/driver/mysqlmeta/mysqlmeta.go:151-229` (`FormatRead`, `ConvertForWrite`)
  - `internal/driver/mysqlapply/apply.go:82-151` (`Apply`)
  - `frontend/src/components/grid/DataGrid.tsx`
- **Masalah**:
  - Kolom spasial MySQL/MariaDB (`GEOMETRY`, `POINT`, `LINESTRING`, `POLYGON`, dll.) dikirim dalam format biner internal **4-byte little-endian SRID + WKB (Well-Known Binary)** dan saat ini ditampilkan sebagai string hex panjang tak terbaca seperti `0x000000000101000000000000000000f03f0000000000000040` (padahal nilainya hanyalah `POINT(1 2)` dengan `SRID 0`!). Selain itu pengguna tidak dapat mengedit sel spasial dengan mengetik WKT `POINT(106.827 -6.175)` karena `ConvertForWrite` menolak semua teks selain `0x...`.
  - Demikian pula di MariaDB 11.7+, tipe `VECTOR(N)` dikirim lewat protokol kawat sebagai `VARBINARY` berisi deretan float32 IEEE-754 little-endian sehingga tampil sebagai hex mentah.
- **Dampak**: Developer GIS/peta dan aplikasi AI/embedding vektor di MySQL 9.0 / MariaDB 11.7 hanya melihat deretan hex yang tidak bisa dibaca maupun disunting secara manusiawi.
- **Cara reproduksi**:
  1. Jalankan `CREATE TABLE places (id INT PRIMARY KEY, loc POINT NOT NULL); INSERT INTO places VALUES (1, ST_GeomFromText('POINT(106.8 -6.2)')); SELECT * FROM places;`.
  2. Kolom `loc` di DataGrid menampilkan `0x000000000101000000cdcccccc...` alih-alih `POINT(106.8 -6.2)`.
- **Langkah perbaikan**:
  1. Tambahkan dekoder WKB ringan di `internal/driver/mysqlmeta/wkb.go` (tanpa dependensi berat eksternal: cukup membaca 4-byte SRID + byte endianness + tipe dasar WKB 1..7 `Point`, `LineString`, `Polygon`, `MultiPoint`, `MultiLineString`, `MultiPolygon`, `GeometryCollection`) sehingga `FormatRead("geometry", b)` mengembalikan `POINT(106.8 -6.2)` (atau `SRID=4326;POINT(...)` bila `SRID != 0`), dengan fallback ke `"0x..."` bila format tidak dikenal.
  2. Pada `mysqlapply.Apply`, apabila kolom bertipe spasial (`geometry`, `point`, `linestring`, `polygon`, dll.) dan nilai input bukan hex `"0x..."`, hasilkan ekspresi parameter `ST_GeomFromText(?, ?)` (dengan ekstraksi `SRID=...;` bila ada, default `0`) sehingga baik MySQL 5.7/8.0/8.4 maupun MariaDB menerima input WKT secara portabel!
  3. Untuk kolom `VECTOR(N)` di MariaDB 11.7 (terdeteksi dari `information_schema.columns.data_type == 'vector'` / `column_type LIKE 'vector(%)'`), sediakan pemformatan tampilan `[f1, f2, ...]` di Value Inspector DataGrid dan tulis balik memakai `VEC_FromText(?)` pada MariaDB (`STRING_TO_VECTOR(?)` pada MySQL 9.0).
- **Test yang harus ditambah**:
  - Unit test di `internal/driver/mysqlmeta/wkb_test.go`:
    - Round-trip `SRID=0` dan `SRID=4326` untuk `POINT`, `LINESTRING`, dan `POLYGON` (little-endian & big-endian WKB) serta fallback aman `"0x..."` pada byte korup.
- **Kriteria selesai**:
  - [ ] Kolom `POINT`/`LINESTRING`/`POLYGON`/`GEOMETRY` ditampilkan sebagai teks WKT (+ `SRID=` bila non-nol) di DataGrid dan dapat disunting memakai WKT maupun hex `0x...`.
  - [ ] Kolom `VECTOR` pada MySQL 9.0 dan MariaDB 11.7 dapat dibaca sebagai array float `[...]` tanpa merusak byte asli.

---

### MY-26 — Hapus kode mati `BeginTx`, wrapper `formatSQLVal`, cabang `DROP SEQUENCE` di MySQL, dan perbaiki flag `compress` DSN
- **Kategori / Prio / Effort**: `HAPUS` / `P3` / `S`
- **Lokasi**:
  - `internal/driver/mysql/mysql.go:566-579, 589-591` (`BeginTx`, `formatSQLVal`)
  - `internal/driver/mariadb/mariadb.go:559-572, 582-584` (`BeginTx`, `formatSQLVal`)
  - `frontend/src/components/layout/DatabaseExplorer.tsx:2729` (cabang `DROP SEQUENCE` untuk `mysql`)
  - `internal/manager/mysql_config.go:96-101` (`opts.Compress`)
- **Masalah**:
  1. **Kode mati berbahaya `MySQLDriver.BeginTx` & `MariaDBDriver.BeginTx`**: Kedua driver sudah mengimplementasikan `driver.TabSessionDriver` (`BeginSessionTx`), dan `query_service.go:329-333` **selalu** memprioritaskan `TabSessionDriver` di atas `TxDriver`. Metode `BeginTx` di `mysql.go:566` dan `mariadb.go:559` tidak pernah dipanggil di seluruh codebase — dan bila sampai dipanggil oleh kode baru kelak, ia mengambil koneksi dari `metaPool`, menjalankan `USE db`, lalu **tidak pernah mengembalikan database asal saat `Commit`/`Rollback`**, mengotori `metaPool`!
  2. **Wrapper duplikat `formatSQLVal`**: Fungsi 1 baris `formatSQLVal` di `mysql.go:589` dan `mariadb.go:582` hanya membungkus `mysqlapply.FormatSQLVal` (yang sendiri membungkus `sqlfmt.MySQLValue`) semata-mata karena dipanggil oleh test lama di `mysql_test.go` dan `mariadb_test.go`.
  3. **Cabang mustahil `conn.driver === 'mysql'` pada `DROP SEQUENCE` (`DatabaseExplorer.tsx:2729`)**: MySQL tidak memiliki objek `SEQUENCE` (`DROP SEQUENCE` adalah syntax error di MySQL).
  4. **Penyalahgunaan `mc.Params["compress"] = "true"` (`mysql_config.go:96-101`)**: Di `go-sql-driver/mysql`, `mc.Params` diperuntukkan bagi variabel sistem `SET <key> = <val>`! Saat ini kode kebetulan lolos hanya karena `mc.FormatDSN()` menulis `?compress=true` lalu `ParseDSN` menangkapnya kembali. Jika kelak kode langsung memakai `mysqldriver.NewConnector(mc)` tanpa round-trip string DSN, koneksi akan gagal dengan `Unknown system variable 'compress'`! Cara resmi di `go-sql-driver/mysql@v1.10.1` (`dsn.go:108`) adalah `mc.Apply(mysqldriver.EnableCompression(true))` (atau menyetel via DSN config resmi).
- **Dampak**: Kebingungan pemeliharaan antarmuka transaksi, risiko jebakan kotornya `metaPool` bila `TxDriver` dipakai tanpa sengaja, dan kerapuhan konfigurasi kompresi.
- **Cara reproduksi**:
  1. Cari referensi `\.BeginTx\(` pada `MySQLDriver`/`MariaDBDriver`: hanya terpakai lewat type assertion fallback `TxDriver` yang tidak pernah tercapai karena `TabSessionDriver` selalu menang.
- **Langkah perbaikan**:
  1. Hapus metode `BeginTx` dari `internal/driver/mysql/mysql.go` dan `internal/driver/mariadb/mariadb.go` (pastikan compile-time assertion hanya menuntut `driver.DatabaseDriver` dan `driver.TabSessionDriver`).
  2. Pindahkan unit test `TestFormatSQLVal` ke `internal/driver/sqlfmt/mysql_test.go` yang menguji `sqlfmt.MySQLValue` secara langsung, lalu hapus `formatSQLVal` dari `mysql.go`, `mariadb.go`, dan `mysqlapply.FormatSQLVal` bila tidak lagi diperlukan.
  3. Ubah `DatabaseExplorer.tsx:2729` menjadi hanya `if (conn.driver === 'mariadb')`.
  4. Di `mysql_config.go:98`, gunakan `mysqldriver.EnableCompression(true)` melalui `mc.Apply(mysqldriver.EnableCompression(true))` alih-alih mengisi `mc.Params["compress"]`.
- **Test yang harus ditambah**:
  - `internal/manager/mysql_config_test.go`: `TestNewMySQLConfig_CompressOptionDoesNotPolluteSystemVarParams` (`mc.Params["compress"]` kosong namun `mc.FormatDSN()` memuat `compress=true`).
- **Kriteria selesai**:
  - [ ] `BeginTx` dan `formatSQLVal` terhapus dari `mysql.go` & `mariadb.go`.
  - [ ] `DatabaseExplorer.tsx` tidak lagi memiliki cabang `DROP SEQUENCE` untuk `mysql`.
  - [ ] Opsi `compress` memakai API resmi `mysqldriver.EnableCompression(true)`.

---

### MY-27 — Konsolidasi ~98% duplikasi kode antara `internal/driver/mysql/mysql.go` dan `internal/driver/mariadb/mariadb.go`
- **Kategori / Prio / Effort**: `TEKNIS` / `P3` / `M`
- **Lokasi**:
  - `internal/driver/mysql/mysql.go:1-591`
  - `internal/driver/mariadb/mariadb.go:1-584`
- **Masalah**:
  - Kedua file berukuran hampir 600 baris tersebut adalah salin-tempel baris demi baris (~98% identik: `Connect`, `Disconnect`, `Ping`, `Execute`, `StreamQuery`, `BeginSessionTx`, `CloseTabSession`, `ResetTabSession`, `CancelExecution`, `ServerInfo`, `ListDatabases`, `ListSchemas`, `ListObjects`, `GetTableStructure`, `fetchColumns`, `fetchTriggers`, `ApplyChanges`, `PreviewChanges`).
  - Seluruh perbedaan nyata di antara keduanya hanyalah **4 titik kecil**:
    1. Nama dialek `"mysql"` vs `"mariadb"`.
    2. Dukungan objek `SEQUENCE` di `ListObjects` (`mariadb.go:157-160`).
    3. Pemanggilan `mysqlmeta.MySQLDefault(dflt, nullable, ex)` vs `mysqlmeta.MariaDBDefault(dflt, nullable)` (`mysql.go:344` vs `mariadb.go:347`).
    4. Query `CHECK` constraints (`information_schema.table_constraints` + `check_constraints`, dengan filter `!strings.HasPrefix(strings.ToLower(clause), "json_valid(")` pada MariaDB di `mariadb.go:472`).
  - Lebih buruk lagi, karena perilaku dibedakan secara statis berdasarkan pilihan driver saat membuat koneksi (bukan dari `ServerInfo.Flavor` saat `Connect`!), pengguna yang menghubungkan server **MariaDB memakai driver `"mysql"`** mendapatkan parser `MySQLDefault` yang salah mengartikan literal ber-quote MariaDB (`'abc'` terbaca lengkap dengan tanda petiknya!) dan menampilkan `json_valid(...)` internal MariaDB sebagai constraint!
- **Dampak**: Setiap perbaikan bug harus selalu disalin ke dua tempat (rawan lupa salah satu), dan koneksi silang (driver `mysql` ke server MariaDB atau sebaliknya) mengalami bug parsing `DEFAULT` dan `CHECK` constraint.
- **Cara reproduksi**:
  1. Bandingkan `diff -u internal/driver/mysql/mysql.go internal/driver/mariadb/mariadb.go`: >540 baris identik.
  2. Hubungkan ke server MariaDB 10.11 menggunakan pilihan driver **MySQL**, buat tabel `CREATE TABLE t (s VARCHAR(10) DEFAULT 'halo', j JSON);`, lalu inspeksi struktur tabel: `DefaultValue` berisi `"'halo'"` (kutip ganda) dan muncul check constraint internal `json_valid(\`j\`)`!
- **Langkah perbaikan**:
  1. Buat paket internal bersama `internal/driver/mysqlbase` (atau letakkan engine bersama di `internal/driver/mysqlschema` / `mysqlcore`) yang mengimplementasikan seluruh metode `BaseDriver`.
  2. Saat `Connect(ctx, dsn)` berhasil, deteksi `ServerInfo` ringan (atau lazy-cache saat `ServerInfo` / introspeksi pertama dipanggil) sehingga pemilihan `MariaDBDefault` vs `MySQLDefault`, filter `json_valid(`, dan visibilitas `SEQUENCE` ditentukan secara otomatis oleh `info.Flavor == "mariadb"` (dengan default awal mengikuti nama driver `"mysql"` vs `"mariadb"` bila versi belum terambil).
  3. Rampingkan `internal/driver/mysql/mysql.go` dan `internal/driver/mariadb/mariadb.go` menjadi masing-masing ~30 baris wrapper tipis registrasi `driver.Register("mysql", ...)` dan `driver.Register("mariadb", ...)`.
- **Test yang harus ditambah**:
  - Unit test di `internal/driver/mysqlbase/base_test.go` yang menguji switching otomatis perilaku `MySQLDefault` vs `MariaDBDefault` dan filter `json_valid(` berdasarkan `ServerInfo.Flavor`.
  - Seluruh test unit & suite integrasi `mysql` dan `mariadb` tetap lulus 100% tanpa perubahan antarmuka publik.
- **Kriteria selesai**:
  - [ ] `internal/driver/mysql/mysql.go` dan `internal/driver/mariadb/mariadb.go` masing-masing `< 50` baris tanpa duplikasi logika SQL/introspeksi.
  - [ ] Menghubungkan server MariaDB melalui driver `"mysql"` tetap mem-parsing `DEFAULT` dan `JSON` MariaDB dengan benar berkat deteksi `ServerInfo.Flavor`.

---

### MY-28 — Tambah cakupan unit test untuk `mysqlconn`, `sqlfmt`, `mysqlsession`, dan generator `ALTER TABLE` MySQL/MariaDB
- **Kategori / Prio / Effort**: `TEKNIS` / `P3` / `M`
- **Lokasi**:
  - `internal/driver/mysqlconn/mysqlconn.go` (**0 file test** saat ini)
  - `internal/driver/sqlfmt/mysql.go` (**0 file test** saat ini)
  - `internal/driver/mysqlsession/session.go` (hanya 1 fungsi test `TestExtractUseDatabase` di `session_test.go` untuk 527 baris kode konkuren!)
  - `frontend/src/components/modals/CreateTableModal.tsx` (belum ada unit test DDL generator MySQL/MariaDB)
- **Masalah**:
  - Subpaket kritis pemegang keamanan koneksi (`mysqlconn`: eksekusi `SET SESSION TRANSACTION READ ONLY`, pemisahan `initSQL` dengan escape backslash/backtick/quote, penutupan koneksi bila `initSQL` gagal), subpaket pemformatan SQL (`sqlfmt`: karakter berbahaya `\0`, `\x1a`/`\Z`, `\r`, `\n`, `\\`, `\'`), dan manajer konkurensi sesi per tab (`mysqlsession`: LRU eviction, pelacakan `inTx`, `CancelExecution`, pergantian `USE`, pemulihan koneksi putus `IsConnectionLost`) belum memiliki unit test memadai tanpa server hidup.
- **Dampak**: Regresi pada konkurensi sesi, kebocoran koneksi saat `initSQL` gagal, atau cacat escaping string mudah lolos di CI biasa yang tidak menyalakan container Docker (`-tags=integration`).
- **Cara reproduksi**:
  1. Jalankan `go test -cover ./internal/driver/mysqlconn/... ./internal/driver/sqlfmt/... ./internal/driver/mysqlsession/...`:
     - `mysqlconn`: `0.0%` (`[no test files]`)
     - `sqlfmt`: `0.0%` (`[no test files]`)
     - `mysqlsession`: hanya menguji `extractUseDatabase` (~5% baris).
- **Langkah perbaikan**:
  1. Buat `internal/driver/mysqlconn/mysqlconn_test.go` memakai fake `sql/driver.Connector` (pola yang sudah terbukti bersih di `internal/driver/mysqlapply/apply_test.go`):
     - Uji `splitInitSQL` (semicolon di dalam `'...'`, `"..."`, `` `...` ``, escape `\'` dan `''`, string kosong).
     - Uji `initConnector.Connect`: urutan `SET SESSION TRANSACTION READ ONLY` → `SET NAMES ... COLLATE ...` → statement `initSQL`, serta pastikan `raw.Close()` terpanggil bila salah satu statement gagal!
  2. Buat `internal/driver/sqlfmt/mysql_test.go`:
     - Uji `QuoteBacktick` (identifier berisi backtick ganda, kosong), `MySQLString` (seluruh 6 byte spesial `\0`, `\n`, `\r`, `\x1a`, `\`, `'`), dan `MySQLValue` (`nil`, `bool`, `[]byte{}`, `[]byte{0xde, 0xad}`, `time.Time` dengan & tanpa nanodetik, `int64`, `float64`).
  3. Perluas `internal/driver/mysqlsession/session_test.go` dengan fake `sql/driver`:
     - Uji siklus hidup penuh: pembuatan sesi per `SessionID`, batas `maxSessions` & eviksi LRU tertua yang `!inTx`, penolakan eviksi sesi `inTx`, pemulihan otomatis saat `IsConnectionLost`, `BeginSessionTx` → `Commit`/`Rollback`, `ImplicitCommit` mereset `inTx = false`, dan `Close()` menutup kedua pool.
  4. Ekstrak generator DDL MySQL/MariaDB dari `CreateTableModal.tsx` ke modul murni `frontend/src/utils/mysqlTableDdl.ts` dan tambahkan suite Vitest komprehensif (mencakup `CREATE TABLE` dan `ALTER TABLE` diff untuk MySQL 8.0 vs MariaDB 10.11/11.4).
- **Test yang harus ditambah**:
  - Empat file test di atas dengan target cakupan baris `>= 85%` pada `mysqlconn`, `sqlfmt`, `mysqlsession`, dan `mysqlTableDdl.ts`.
- **Kriteria selesai**:
  - [ ] `mysqlconn` dan `sqlfmt` masing-masing memiliki cakupan unit test `>= 90%`.
  - [ ] `mysqlsession` memiliki cakupan unit test `>= 80%` termasuk pengujian `go test -race ./internal/driver/mysqlsession/...`.
  - [ ] Generator DDL `CREATE/ALTER TABLE` MySQL & MariaDB teruji otomatis di Vitest tanpa perlu me-mount seluruh komponen modal.

---

## 3. Fitur yang belum ada

Tabel berikut merangkum seluruh temuan berkategori `FITUR` yang wajar diharapkan oleh pengguna harian MySQL dan MariaDB:

| ID | Fitur | Prio | Effort | Alasan kebutuhan pengguna MySQL / MariaDB |
|---|---|---|---|---|
| `MY-21` | Integrasi `GetServerInfo` ke UI + Modal Create/Alter Sequence MariaDB | P2 | M | Backend sudah mendeteksi versi & flavor (`mysql`, `mariadb`, `percona`, `tidb`, `aurora`), tetapi belum dipakai UI; pengguna MariaDB 10.3+ membutuhkan UI penuh untuk objek `SEQUENCE`. |
| `MY-22` | Manajemen Event Scheduler lengkap (`ENABLE`/`DISABLE`, jadwal, `@@event_scheduler`) | P2 | M | MySQL/MariaDB memiliki job scheduler bawaan di dalam engine; melihat status aktif/mati, jadwal, dan menyalakan/mematikan event adalah alur rutin DBA. |
| `MY-23` | Tab & manajemen Partisi Tabel (`RANGE`/`LIST`/`HASH`/`KEY`) | P2 | M | Backend sudah mengambil `information_schema.partitions` pada setiap `GetTableStructure`; menampilkannya dan mendukung `ADD/TRUNCATE/DROP PARTITION` sangat dibutuhkan untuk tabel besar. |
| `MY-24` | Manajemen Role MySQL 8.0+ & MariaDB di `UserManager` | P2 | M | Standar keamanan MySQL 8+ dan MariaDB modern berbasis Role, namun sintaks `SET DEFAULT ROLE` keduanya berbeda (`TO` vs `FOR`) sehingga rawan salah bila diketik manual. |
| `MY-25` | Tampilan & edit WKT Spatial/GIS + tipe `VECTOR` (MySQL 9.0 / MariaDB 11.7) | P3 | M | Data koordinat `POINT`/`POLYGON` dan embedding `VECTOR` saat ini tampil sebagai deretan hex biner mentah yang tidak terbaca manusia. |

### Kandidat Fitur Tambahan (Perlu Diskusi Desain Produk Dulu — Belum Dijadikan Item Kerja)
1. **Streaming `LOAD DATA LOCAL INFILE` via `mysqldriver.RegisterReaderHandler`**: Dapat mempercepat impor CSV ratusan MB hingga beberapa kali lipat dibanding multi-row `INSERT`, tetapi memerlukan server menyalakan `@@GLOBAL.local_infile = 1` (sering dimatikan di cloud DB karena alasan keamanan). **Peringatan keamanan wajib**: JANGAN PERNAH mengaktifkan `mc.AllowAllFiles = true` (celah klasik *rogue MySQL server arbitrary client file read*); wajib hanya memakai `mysqldriver.RegisterReaderHandler(id, func() io.Reader)` per satu operasi impor eksplisit!
2. **Debugger / Runner interaktif Stored Procedure berparameter `IN` / `INOUT` / `OUT`**: Saat ini `Execute Routine` hanya memanggil template SQL; form input parameter yang otomatis menyusun `SET @p_out = NULL; CALL proc(?, @p_out); SELECT @p_out;` akan membantu pengguna enterprise.

---

## 4. Fitur yang sebaiknya tidak ada (HAPUS)

| ID | Fitur / Opsi / Kode | Prio | Effort | Risiko bila dibiarkan | Langkah aman menghapus / mengganti |
|---|---|---|---|---|---|
| `MY-17` | Default `sslMode = 'disable'` pada koneksi TCP baru + pengabaian diam-diam cert tanpa key | P2 | S | Mengirim password & data tanpa enkripsi di jaringan serta menggagalkan login dingin `caching_sha2_password` pada MySQL 8.0/8.4. | Ganti default koneksi TCP baru menjadi `'preferred'` (pertahankan nilai `'disable'` yang memang dipilih eksplisit pada koneksi lama), dan tolak secara *fail-closed* bila hanya salah satu dari cert/key client yang diisi. |
| `MY-26` | Metode mati `BeginTx`, wrapper `formatSQLVal`, cabang `DROP SEQUENCE` pada `mysql`, dan `mc.Params["compress"]` | P3 | S | `BeginTx` membocorkan state `USE` ke `metaPool` bila terpanggil; `DROP SEQUENCE` tidak valid di MySQL; `mc.Params["compress"]` disalahartikan sebagai system variable bila tidak melewati string DSN. | Hapus `BeginTx` & `formatSQLVal` dari `mysql.go`/`mariadb.go`, batasi `DROP SEQUENCE` hanya untuk `mariadb`, dan gunakan `mysqldriver.EnableCompression(true)`. *(Juga perbaiki checkbox dummy "Hidden" tak terkontrol di `CreateTableModal.tsx:3588` lewat `MY-01`.)* |

---

## 5. Urutan pengerjaan

Urutan fase dirancang agar penutupan celah keamanan & korupsi data selesai paling awal, disusul perbaikan fondasi backend sebelum menyentuh UI dan refaktor konsolidasi di akhir untuk meminimalkan konflik merge.

### Fase 1 — Keamanan & Pencegahan Korupsi Data (P0)
1. **`MY-05`** *(Effort: S)* — Perketat validator Read-Only di `internal/driver/splitter.go` (`/*m!...*/`, `/*M!...*/` lintas MySQL/MariaDB, `EXPLAIN ANALYZE` DML, `REPLACE`, `GET_LOCK`, `HANDLER`, `DO`). Tidak memiliki prasyarat.
2. **`MY-03`** *(Effort: M)* — Pasang `mysqlBackupSSLArgs` + `--defaults-extra-file` (`0600`) pada Restore CLI, hapus `MYSQL_PWD`, dan dukung `unixSocket` di `internal/services/schema_backup_service.go`.
3. **`MY-04`** *(Effort: M)* — Perbaiki korupsi literal hex biner `'0x...'`, filter kolom `GENERATED` pada portable SQL backup, dan perbaiki parser komentar `#` / `\"` / `/*M!...*/` di `internal/services/backup_tools.go` & `export_service.go`.
4. **`MY-01`** + **`MY-02`** *(Effort: M + M, kerjakan berurutan pada file yang sama)* — Perbaiki `CreateTableModal.tsx` (ekstrak ke `mysqlTableDdl.ts` bila perlu): pertahankan `UNSIGNED`, `ZEROFILL`, `COLLATE` kolom, `INVISIBLE`, `defaultKind` ekspresi vs literal, escape `quoteMySqlString`, dan hentikan rebuild palsu indeks `FULLTEXT`/`SPATIAL`/prefix/`DESC`.

### Fase 2 — Fondasi Backend: Sesi, Tipe Data, Schema Diff, DDL, & Import/Export (P1 Backend)
5. **`MY-06`** + **`MY-16`** *(Effort: M + S, saling terkait di `mysqlsession` & `mysql_stmt.go`)* — Setel `sessionPool.SetMaxIdleConns(0)`, cegah kebocoran `USE`/variabel sesi, sinkronkan DB pada transaksi manual, lengkapi `ClassifyMySQLStatement` (`SET LOCAL autocommit=1`, replikasi, executable comment DDL), dan tambahkan fallback `mysql.rds_kill_query` + pengabaian `Error 1094` di `CancelExecution`.
6. **`MY-07`** *(Effort: S)* — Ubah lookup kolom di `mysqlmeta` menjadi case-insensitive, dukung marshal `map`/`slice` JSON untuk impor JSON/JSONL, dukung literal `BIT` `b'...'`, dan tambahkan dekode `VECTOR` MySQL 9.0.
7. **`MY-14`** *(Effort: M, bergantung pada `MY-07` & `MY-04`)* — Buka bungkus kolom `JSON` pada ekspor `.json`/`.jsonl`, terapkan multi-row batched `INSERT` (`< 60.000` parameter), dan dukung `OnConflict: "do_nothing"`.
8. **`MY-13`** *(Effort: S)* — Lengkapi `GetDatabaseDDL` di `schema_ddl_service.go` dengan `FOREIGN_KEY_CHECKS = 0`, urutan FK, Sequences MariaDB, Routines, Triggers, dan Events ber-`DELIMITER ;;`.
9. **`MY-12`** *(Effort: M, manfaatkan helper DDL dari `MY-13`)* — Perbaiki `schema_diff_service.go` untuk default `BIT`, collation lintas-engine, diff indeks fungsional/`FULLTEXT`/prefix/`DESC`, `CREATE OR REPLACE VIEW`, dan Sequence MariaDB.

### Fase 3 — Keakuratan UI Inti: DataGrid, UserManager, Visual Explain, & Explorer (P1 Frontend)
10. **`MY-08`** + **`MY-09`** *(Effort: S + S, keduanya di `gridFormatters.ts`)* — Perbaiki `formatSqlLiteral` (escape `\`, hex biner tanpa kutip, upsert MySQL 8 vs MariaDB) dan jaga presisi mikrodetik `DATETIME(6)`, rentang `TIME` `-838:59:59..838:59:59`, serta `'0000-00-00'` di editor grid.
11. **`MY-10`** *(Effort: M)* — Perbaiki parser `SHOW GRANTS` per scope dan eksekusi `REVOKE` yang akurat di `UserManager.tsx`, serta pisahkan Role MariaDB dari daftar user biasa.
12. **`MY-11`** *(Effort: M)* — Lengkapi `ExplainPlanPanel.tsx` & `SqlWorksheet.tsx` untuk JSON `EXPLAIN`/`ANALYZE` MariaDB, subquery/CTE/`UNION`/window MySQL, dan parser `TREE` `EXPLAIN ANALYZE` MySQL 8.
13. **`MY-15`** *(Effort: S)* — Hentikan penggunaan `RENAME TABLE` lintas DB pada View dan hapus fallback berbahaya ke DB sistem `'mysql'` di `DatabaseExplorer.tsx`.

### Fase 4 — Standar Keamanan Koneksi, Kompatibilitas Versi, & Fitur Utama (P2)
14. **`MY-17`** + **`MY-18`** *(Effort: S + S, keduanya menyentuh `mysql_config.go` / `mysql_tls.go` / `mysqlconn.go`)* — Ubah default TLS koneksi TCP baru ke `preferred`, perbaiki dukungan collation ID `> 255` via `SET NAMES ... COLLATE ...`, dan rapikan resolusi port/socket SSH tunnel.
15. **`MY-20`** *(Effort: S)* — Ambil `SHOW WARNINGS` pada koneksi sesi tunggal (`*sql.Conn`/`*sql.Tx`) seusai `EXPLAIN` dan `SELECT`.
16. **`MY-19`** *(Effort: S)* — Perbaiki kompatibilitas versi, batas `limit: 5000` variabel sistem, dan tampilan penuh `<pre>` InnoDB Status di `ActivityMonitor.tsx`.
17. **`MY-21`** *(Effort: M)* — Hubungkan `GetServerInfo` ke store frontend dan tambahkan modal Create/Alter Sequence MariaDB.
18. **`MY-22`** *(Effort: M, sesudah `MY-21`)* — Lengkapi UI Event Scheduler di Explorer.
19. **`MY-23`** *(Effort: M, sesudah `MY-01`/`MY-02` agar tidak bentrok di `CreateTableModal.tsx`)* — Aktifkan tampilan & manajemen Partisi Tabel.
20. **`MY-24`** *(Effort: M, sesudah `MY-10` & `MY-21` agar tidak bentrok di `UserManager.tsx`)* — Tambahkan manajemen Role MySQL 8.0+ & MariaDB.

### Fase 5 — Fitur Lanjutan, Pembersihan Kode Mati, Konsolidasi, & Test (P3)
21. **`MY-25`** *(Effort: M, sesudah `MY-07`)* — Dekoder WKT Spatial/GIS dan tampilan ramah `VECTOR`.
22. **`MY-26`** *(Effort: S)* — Hapus kode mati `BeginTx`, `formatSQLVal`, cabang `DROP SEQUENCE` MySQL, dan rapikan `EnableCompression`.
23. **`MY-27`** *(Effort: M, **wajib dikerjakan paling akhir setelah perubahan di `mysql.go` & `mariadb.go` pada `MY-22`/`MY-26` selesai**)* — Satukan duplikasi `mysql.go` dan `mariadb.go` ke paket bersama berbasis `ServerInfo.Flavor`.
24. **`MY-28`** *(Effort: M, dapat dicicil seiring tiap fase dan dirampungkan di akhir)* — Penuhi target cakupan unit test `mysqlconn`, `sqlfmt`, `mysqlsession` (`-race`), dan `mysqlTableDdl.ts`.

### File Rawan Konflik Merge (Jangan Dikerjakan Paralel Tanpa Koordinasi)
- `frontend/src/components/modals/CreateTableModal.tsx`: disentuh oleh `MY-01`, `MY-02`, `MY-18`, `MY-23`, `MY-28`.
- `frontend/src/components/grid/gridFormatters.ts`: disentuh oleh `MY-08` dan `MY-09`.
- `frontend/src/components/users/UserManager.tsx`: disentuh oleh `MY-10` dan `MY-24`.
- `frontend/src/components/layout/DatabaseExplorer.tsx`: disentuh oleh `MY-15`, `MY-21`, `MY-22`, `MY-23`, `MY-26`.
- `internal/driver/mysql/mysql.go` & `internal/driver/mariadb/mariadb.go`: disentuh oleh `MY-22`, `MY-26`, lalu dikonsolidasi pada `MY-27`.

---

## 6. Catatan untuk pelaksana

### Cara Menjalankan Unit Test, Race Detector, & Analisis Statis
Gunakan binary Go di mesin pengembangan (`/home/tss/sdk/go1.25.0/bin/go`):

```bash
# 1. Unit test cepat seluruh paket driver MySQL/MariaDB & manager (tanpa Docker)
/home/tss/sdk/go1.25.0/bin/go test -race \
  ./internal/driver/mysql/... \
  ./internal/driver/mariadb/... \
  ./internal/driver/mysqlconn/... \
  ./internal/driver/mysqlmeta/... \
  ./internal/driver/mysqlschema/... \
  ./internal/driver/mysqlsession/... \
  ./internal/driver/mysqlapply/... \
  ./internal/driver/sqlfmt/... \
  ./internal/driver \
  ./internal/manager/...

# 2. Analisis statis wajib bersih
/home/tss/sdk/go1.25.0/bin/go vet ./internal/driver/... ./internal/manager/... ./internal/services/...

# 3. Unit test frontend (Vitest)
cd frontend && npm test -- --run
```

### Cara Menjalankan Integration Test (`mysqlsuite`) terhadap Container Nyata
Suite integrasi di `internal/driver/mysql/integration_test.go` dan `internal/driver/mariadb/integration_test.go` memakai build tag `integration` dan membaca DSN dari environment variable `DHUB_MYSQL_DSN` serta `DHUB_MARIADB_DSN`. Uji minimal terhadap **MySQL 8.0 / 8.4** dan **MariaDB 10.11 / 11.4**:

```bash
# Menyalakan container uji lokal di Docker
docker run -d --name dhub-mysql84 -e MYSQL_ROOT_PASSWORD=secret -e MYSQL_DATABASE=dhub_test -p 13306:3306 mysql:8.4
docker run -d --name dhub-mariadb114 -e MARIADB_ROOT_PASSWORD=secret -e MARIADB_DATABASE=dhub_test -p 13307:3306 mariadb:11.4

# Menjalankan integration suite (wajib sertakan clientFoundRows=true & parseTime=false agar sesuai produksi!)
DHUB_MYSQL_DSN="root:secret@tcp(127.0.0.1:13306)/dhub_test?clientFoundRows=true&parseTime=false" \
DHUB_MARIADB_DSN="root:secret@tcp(127.0.0.1:13307)/dhub_test?clientFoundRows=true&parseTime=false" \
  /home/tss/sdk/go1.25.0/bin/go test -v -tags=integration ./internal/driver/mysql/... ./internal/driver/mariadb/...
```

### Jebakan Khusus MySQL, MariaDB, & `go-sql-driver/mysql@v1.10.1`
1. **Perbedaan nyata MySQL vs MariaDB yang wajib diingat**:
   - **`JSON` di MariaDB adalah alias untuk `LONGTEXT` + `CHECK (json_valid(col))`**: Pada protokol kawat MariaDB, `ColumnType.DatabaseTypeName()` mengembalikan `"LONGTEXT"` (bukan `"JSON"`!). Untuk membedakan kolom JSON MariaDB pada introspeksi tabel, periksa `information_schema.columns.CHECK_CLAUSE` atau output `SHOW CREATE TABLE`.
   - **Format `COLUMN_DEFAULT` di `information_schema.columns`**: Pada MariaDB 10.2.7+, default string dikutip `'abc'` dan `NULL` ditulis `'NULL'` (sebagai string 4 huruf!), sedangkan di MySQL 8.0 literal tidak dikutip dan ekspresi ditandai `EXTRA LIKE '%DEFAULT_GENERATED%'`. Selalu gunakan `mysqlmeta.MySQLDefault` vs `mysqlmeta.MariaDBDefault`.
   - **Sintaks drop `CHECK` & visibilitas indeks**: MySQL 8.0.16+ memakai `ALTER TABLE t DROP CHECK chk_name` dan `ALTER INDEX idx INVISIBLE`; MariaDB memakai `ALTER TABLE t DROP CONSTRAINT chk_name` dan `ALTER TABLE t ALTER INDEX idx IGNORED`.
   - **Implicit commit pada DDL**: Berbeda dari PostgreSQL/SQLite/MSSQL, hampir semua pernyataan DDL (`ALTER TABLE`, `CREATE INDEX`, `DROP TABLE`, `TRUNCATE TABLE`, `RENAME TABLE`, `CREATE/DROP USER`) di MySQL **dan** MariaDB langsung meng-commit transaksi aktif secara implisit dan **tidak dapat di-rollback**!
2. **Batas `65.535` placeholder pada `COM_STMT_PREPARE`**: Header statement biner MySQL menyimpan jumlah parameter sebagai `uint16` (`packets.go:986`). Batch multi-row `INSERT` tidak boleh melebihi `65.535` tanda `?` per eksekusi.
3. **Aturan escaping string MySQL**: Menggandakan `'` menjadi `''` saja **tidak cukup** di MySQL/MariaDB selama `NO_BACKSLASH_ESCAPES` tidak aktif! Backslash `\` **wajib** digandakan menjadi `\\` terlebih dahulu (gunakan selalu `sqlfmt.MySQLString` di Go dan `quoteMySqlString` di TypeScript).

### Hal yang Sudah Benar dan TIDAK BOLEH Dirusak
- **Jangan aktifkan `ParseTime: true`** di `mysql_config.go`: membiarkan `ParseTime: false` menjaga zero-date `'0000-00-00'`, mikrodetik presisi penuh, dan zona waktu string server tanpa distorsi `time.Time` lokal client.
- **Jangan matikan `ClientFoundRows: true`** di `mysql_config.go`: `mysqlapply.Apply` bergantung pada `RowsAffected() == 1` (*matched rows*) untuk mendeteksi konflik konkurensi (`ErrRowChanged`) tanpa error palsu saat user menyimpan nilai yang kebetulan sama.
- **Jangan aktifkan `MultiStatements: true` atau `AllowAllFiles: true`** di `mysql_config.go`: pemisahan multi-statement sudah ditangani dengan aman oleh `splitter.go` di sisi DHub (mendukung `DELIMITER` yang memang tidak dikenali protokol server MySQL!), dan mematikan `MultiStatements` + `AllowAllFiles` membendung injeksi statement bertumpuk serta serangan pembacaan file lokal oleh server asing.
- **Jangan ubah konversi `int64`/`uint64` di luar `±(2^53 - 1)` menjadi `number` JS** di `executor.go:118-134`: menjaga nilai `BIGINT` dan `BIGINT UNSIGNED` besar sebagai `string` mencegah pembulatan diam-diam ID 64-bit (mis. Snowflake ID) di frontend JavaScript.
- **Pertahankan pemisahan `metaPool` dan `sessionPool`** di `mysqlsession`: introspeksi skema/autocomplete dan pembatalan `KILL QUERY <connID>` di `metaPool` tidak pernah terblokir oleh query lambat atau `LOCK TABLES` di tab pengguna (`sessionPool`).
- **Pertahankan logika `pickRowKey` di `frontend/src/utils/rowKey.ts:33-50`**: ia sudah dengan cermat menolak unique index yang memiliki kolom nullable, tipe `FLOAT`/`DOUBLE`/`JSON`/`BLOB`/`TEXT`/`GEOMETRY`, ekspresi fungsional, indeks ber-prefix (`subParts > 0`), atau indeks `INVISIBLE`/`IGNORED` sebagai identitas baris edit grid.
