# Plan Perbaikan & Pengembangan Infrastruktur Bersama (Shared Drivers & Services)

> **Dokumen ini mengikuti konvensi [FORMAT.md](./FORMAT.md).**
> Prefiks ID item: **`SH-`**.
> Dokumen ini menjadi pusat koordinasi untuk seluruh kode lintas-driver yang dirujuk oleh `plan_postgres.md`, `plan_mysql_mariadb.md`, `plan_sqlite.md`, `plan_mssql.md`, `plan_oracle.md`, `plan_clickhouse.md`, `plan_mongodb.md`, `plan_redis.md`, `plan_elasticsearch.md`, dan `plan_qdrant.md`.

---

## 0. Cakupan

Audit ini mencakup seluruh komponen infrastruktur bersama yang digunakan oleh lebih dari satu driver:

- Kontrak driver & manajemen sesi tab: `internal/driver/driver.go`, `internal/driver/tab_session.go`.
- Eksekutor SQL generik & normalisasi tipe hasil: `internal/driver/executor.go`.
- Parser, splitter, & validator read-only multi-dialek: `internal/driver/splitter.go`.
- Factory koneksi, TLS, & SSH tunnel: `internal/manager/session_manager.go`, `internal/tunnel/ssh.go`, `internal/store/redact.go`.
- Layanan backend lintas-driver: `internal/services/query_service.go`, `backup_tools.go`, `schema_backup_service.go`, `schema_ddl_service.go`, `schema_diff_service.go`, `data_diff_service.go`, `export_service.go`.
- Utilitas & komponen frontend bersama: `frontend/src/App.tsx`, `frontend/src/utils/driverCapabilities.ts`, `frontend/src/utils/gridFormatters.ts`, `frontend/src/components/layout/DatabaseExplorer.tsx`, `frontend/src/components/modals/ConnectionDialog.tsx`.

---

## 1. Ringkasan Eksekutif

Arsitektur DHub memusatkan banyak logika kritis—mulai dari pemecahan statement, guard read-only, paging SQL, normalisasi nilai hasil scan, manajemen sesi tab, SSH tunnel, hingga export/import dan diff skema—di lapisan bersama. Desain ini mempercepat penambahan driver baru, tetapi menimbulkan risiko sistemik ketika asumsi satu dialek (terutama PostgreSQL/MySQL) bocor ke dialek lain atau ketika dua parser melakukan tugas yang sama dengan aturan berbeda.

Temuan utama lintas-driver:

1. **Keamanan guard `isReadOnly` & *parser differential* (P0)**: `splitter.go` (`IsReadOnlySafeQueryForDialect`, `isReadOnlyHTTPCommand`, `IsReadOnlySafeMongoQuery`, `IsReadOnlySafeRedisQuery`, `ValidateReadOnlyScript`) memiliki celah bypass di berbagai dialek (CTE berisi DML, `CALL`/`EXEC`, `PRAGMA` mutasi SQLite, table function jaringan ClickHouse, `$out`/`$merge` MongoDB, `HELLO`/multi-statement Redis, serta REST JSON multiline). Selain itu, perbedaan tokenizer antara `splitter.go` dan eksekutor/backup (`isOraclePLSQLBlock` di `backup_tools.go`, `shell_parser.go` di MongoDB, `parseRedisArgsForCheck` di Redis) menciptakan celah *parser differential*.
2. **Integritas data di `executor.go` & `export_service.go` (P0–P1)**: `normalizeScannedValue` kehilangan zona waktu dan biner Oracle (`TimeStampTZ_DTY`, `LongRaw`), memecah `big.Int`/pointer `LowCardinality`/sub-detik `DateTime64` di ClickHouse, serta tidak mengonversi `[]byte` SQLite menjadi hex. `wrapSelectForPaging` mengirim SQL mentah tanpa batas pada `offset <= 0` untuk Oracle dan gagal membungkus CTE ClickHouse/MSSQL. Di `export_service.go`, `parseJSONIfPossible` memakai `json.Unmarshal` tanpa `UseNumber()` sehingga merusak ID 64-bit `> 2^53`.
3. **Sesi tab, SSH tunnel, TLS, & kredensial (P0–P1)**: `TabSessionManager` belum membatasi sesi idle dan tidak mereset state koneksi saat tab ditutup (`SET ROLE`, `CURRENT_SCHEMA`, `NLS_*`). `resolveSSHRemoteTarget` dan `withSSHTunnel` gagal ketika `Port == 0` atau host berupa URI/Elastic Cloud ID. `store/redact.go` belum menyensor secret di JSON/URI driver NoSQL & HTTP.
4. **Layanan skema, backup, & frontend bias PostgreSQL (P1–P2)**: `schema_ddl_service.go`, `schema_diff_service.go`, `backup_tools.go` (`writePortableToolExecutable` palsu), `App.tsx` (membungkus MQL dengan `WHERE (...)`, hardcode 16 DB Redis), `gridFormatters.ts` (tanpa parameter `driver`), dan modal Copy As (`pg_copy` tampil di driver non-PG) membutuhkan generalisasi berbasis kapabilitas driver.

---

## 2. Bug & Gap Teknis

### `SH-01` — Guard read-only di `splitter.go` memiliki celah bypass di banyak dialek dan riwayat query tetap mencatat query terblokir
- **Kategori**: `BUG` | **Prioritas**: `P0` | **Usaha**: `L`
- **Lokasi**: `internal/driver/splitter.go:891-1097, 1591-1821`, `internal/services/query_service.go:77-86`
- **Driver Terdampak**: Semua driver (`PG-`, `MY-`, `SL-`, `MS-`, `OR-`, `CH-`, `MG-`, `RD-`, `ES-`, `QD-`).
- **Masalah**:
  1. `IsReadOnlySafeQueryForDialect` (`splitter.go:1021-1097`): belum konsisten memblokir CTE `WITH ... INSERT/UPDATE/DELETE/MERGE`, `SELECT ... INTO` (MSSQL/PG), `CALL`/`EXEC` bermutasi, `PRAGMA` berargumen mutasi (SQLite), dan table function eksternal/jaringan/file di ClickHouse (`URL(`, `S3(`, `FILE(`, `REMOTE(`, dll.).
  2. `isReadOnlyHTTPCommand` (`splitter.go:941-967`): memerlukan validasi path ketat terhadap traversal/query override dan pembedaan endpoint `POST` baca (`_search`, `/points`, `/points/scroll`) vs mutasi (`_delete_by_query`, `/points/delete`), serta dukungan validator ES|QL khusus Elasticsearch.
  3. `IsReadOnlySafeMongoQuery` & `hasMongoMethod`: dapat dilewati dengan komentar/whitespace setelah `.` atau notasi bracket `['...']`, serta stage agregasi `$out`/`$merge` atau `explain` atas operasi mutasi.
  4. `IsReadOnlySafeRedisQuery` (`:1690-1781`) & `ValidateReadOnlyScript` (`:1794-1802`): celah pemisahan `;`, `HELLO` (subcommand `AUTH`/`SETNAME`), belum lengkapnya whitelist `*_RO` (`SORT_RO`, `EVAL_RO`, `EVALSHA_RO`, `FCALL_RO`) serta subcommand baca `FUNCTION`/`SCRIPT`.
  5. `query_service.go:77-86`: jalur "execution blocked" menyimpan query yang ditolak ke riwayat lokal tanpa menghormati `SkipHistory`.
- **Perbaikan**: Perketat validator per kelompok dialek dengan tokenizer yang konsisten (tanpa regex rapuh), tambahkan test regresi bypass untuk setiap dialek di `splitter_test.go`, dan hormati `SkipHistory` di `query_service.go`.

### `SH-02` — `SplitStatementsForDialect` dan `SplitHTTPOrSQLStatements` memecah blok prosedural dan statement multi-baris secara keliru
- **Kategori**: `BUG` | **Prioritas**: `P0` | **Usaha**: `L`
- **Lokasi**: `internal/driver/splitter.go:1-860, 1132-1220`, `internal/services/backup_tools.go:1487-1509`
- **Driver Terdampak**: `oracle`, `mssql`, `mysql`/`mariadb`, `postgres`, `mongodb`, `elasticsearch`, `qdrant`.
- **Masalah**:
  1. Oracle PL/SQL (`BEGIN..END`, `CREATE PACKAGE/TRIGGER/PROCEDURE`, `/` di baris baru) terpotong pada `;` di dalam badan blok; selain itu `backup_tools.go:1487-1509` menduplikasi deteksi ini lewat `isOraclePLSQLBlock`.
  2. MSSQL membutuhkan pemisahan batch berdasarkan keyword `GO` di baris tersendiri (di luar string/komentar), bukan semata `;`.
  3. MySQL/MariaDB membutuhkan dukungan `DELIMITER`, komentar `#`, escape `\"`, serta komentar kondisional `/*M!...*/` dan `/*!...*/`.
  4. MongoDB membelah statement di `splitter.go` secara berbeda dengan `shell_parser.go`, menimbulkan risiko *parser differential*.
  5. `SplitHTTPOrSQLStatements` (`splitter.go:1132-1220`) perlu menjaga batas blok HTTP + JSON body multi-baris agar baris di dalam body JSON tidak salah dideteksi sebagai awal statement HTTP/SQL baru.
- **Perbaikan**: Jadikan `splitter.go` sebagai satu-satunya sumber kebenaran (*single source of truth*) per dialek dengan state-machine yang menghormati string, komentar, dan block delimiter masing-masing engine, lalu pakai ulang di `backup_tools.go` dan eksekutor.

### `SH-03` — `normalizeScannedValue` di `executor.go` merusak data zona waktu, biner, dan tipe numerik besar lintas-dialek
- **Kategori**: `BUG` | **Prioritas**: `P0` | **Usaha**: `M`
- **Lokasi**: `internal/driver/executor.go:132-258`
- **Driver Terdampak**: `oracle`, `clickhouse`, `sqlite`, `postgres`.
- **Masalah**:
  1. **Oracle**: pengecekan `strings.Contains(lowerType, "time zone")` (`executor.go:207`) meleset dari nama tipe `go-ora` (`"TimeStampTZ_DTY"`, `"TimeStampLTZ_DTY"`) sehingga offset timezone & nanodetik hilang. Pengecekan tipe biner (`executor.go:163`) juga meleset dari `"LongRaw"`, `"LongVarRaw"`, `"VarRaw"`, `"OCIBlobLocator"`, `"OCIFileLocator"`, sehingga data biner jatuh ke `string(v)` (`\uFFFD`).
  2. **ClickHouse**: `normalizeScannedValue` belum menangani `*big.Int` (`Int128`/`Int256`/`UInt128`/`UInt256`), pointer bertingkat dari `LowCardinality(Nullable(T))`, elemen di dalam `Array`/`Map`/`Tuple`, padding `FixedString`, serta presisi sub-detik `DateTime64(p)` (`executor.go:213-215`).
  3. **SQLite**: `[]byte` dari `modernc.org/sqlite` selalu berasal dari kelas penyimpanan BLOB sehingga perlu diformat `"0x..."` (`executor.go:151-153`), bukan `string(v)`.
- **Perbaikan**: Perbaiki pencocokan tipe dialek di `normalizeScannedValue` (dan tambahkan unit test per dialek di `executor_test.go`) tanpa mengubah perilaku normalisasi dialek lain yang sudah benar.

### `SH-04` — `wrapSelectForPaging` dan `ExecuteStatementsWithDialect` di `executor.go` bermasalah pada halaman pertama, CTE, dan multi-resultset
- **Kategori**: `BUG` | **Prioritas**: `P0` | **Usaha**: `M`
- **Lokasi**: `internal/driver/executor.go:24-130, 267-445`, `internal/driver/splitter.go:864-889`
- **Driver Terdampak**: `oracle`, `clickhouse`, `mssql`, `postgres`, `mysql`/`mariadb`.
- **Masalah**:
  1. `wrapSelectForPaging` (`executor.go:53`): untuk Oracle saat `offset <= 0`, langsung mengembalikan `sqlText` mentah tanpa `FETCH FIRST N ROWS ONLY` atau `ROWNUM`, sehingga membuka tabel besar di worksheet menarik seluruh baris hingga OOM/timeout.
  2. `appendLimitClickHouse` tidak membungkus query `WITH ... SELECT` atau query yang diawali komentar.
  3. Cabang `mssql` (`executor.go:56-61, 347-357`) gagal membungkus `SELECT` tanpa `ORDER BY` dan mekanisme retry-nya hanya mengenali sebagian pesan error duplikasi/ambiguitas kolom.
  4. Loop `NextResultSet()` (`executor.go:367-376`) dibatasi hanya untuk `isMySQLFamily`, padahal MSSQL (`EXEC`) dan Oracle (`DBMS_SQL.RETURN_RESULT`) mengembalikan multiple resultsets. Cabang non-SELECT (`:410-441`) memakai `ExecContext` sehingga hasil baris dari `EXEC`/`CALL`/`RETURNING` dibuang, dan `IsQueryReturningRows` (`splitter.go:864-889`) belum mengenali semua pola tersebut.
- **Perbaikan**: Terapkan batas `FETCH FIRST` / `LIMIT` di `offset <= 0` untuk Oracle & CTE ClickHouse, perbaiki fallback `ORDER BY (SELECT NULL)` MSSQL, dan perluas `IsQueryReturningRows` + loop `NextResultSet()` ke dialek yang mendukungnya.

### `SH-05` — `resolveSSHRemoteTarget`, `withSSHTunnel`, dan helper HTTP gagal pada `Port == 0`, URI cloud, dan TLS default
- **Kategori**: `BUG` | **Prioritas**: `P0` | **Usaha**: `M`
- **Lokasi**: `internal/manager/session_manager.go:708-746, 931-975`, `internal/services/schema_backup_service.go:52-74`
- **Driver Terdampak**: `redis`, `oracle`, `mongodb`, `elasticsearch`, `qdrant`.
- **Masalah**:
  1. `resolveSSHRemoteTarget` (`session_manager.go:708-746`) gagal jika `Port == 0` (mis. Redis tanpa port eksplisit, Oracle EZConnect/TNS, atau Elastic Cloud ID yang belum di-decode sebelum parsing host).
  2. `withSSHTunnel` (`schema_backup_service.go:52-74`) memakai `conn.Port` mentah tanpa memanggil `resolveSSHRemoteTarget`, sehingga backup/restore via SSH tunnel gagal untuk koneksi berbasis URI/DSN atau port default.
  3. `resolveHTTPBaseURL` (`session_manager.go:947-950`) menempelkan `:port` meskipun `rawHost` sudah berupa URL `https://host` tanpa port eksplisit (`u.Port() == ""`), dan `buildHTTPDriverTLSConfig` (`:971`) membiarkan koneksi plain `http://` ketika `sslMode == 'disable'` pada host non-lokal.
- **Perbaikan**: Gunakan resolver host/port default per-driver di `resolveSSHRemoteTarget`, panggil resolver yang sama dari `withSSHTunnel`, perbaiki `resolveHTTPBaseURL` agar menghormati port default skema `http`/`https`, dan amankan default TLS untuk endpoint cloud.

### `SH-06` — `store/redact.go` belum menyensor kredensial pada URI dan JSON konfigurasi NoSQL/HTTP
- **Kategori**: `BUG` | **Prioritas**: `P0` | **Usaha**: `S`
- **Lokasi**: `internal/store/redact.go:36-50`
- **Driver Terdampak**: `elasticsearch`, `qdrant`, `mongodb`, `redis`.
- **Masalah**: `Redact` belum membersihkan token/API key/password yang tertanam di string URI (`https://user:pass@host`, `mongodb+srv://user:pass@...`, `redis://:pass@...`) maupun field JSON sensitif pada konfigurasi driver HTTP/NoSQL saat diserialisasi untuk log, diagnostik, atau ekspor konfigurasi workspace.
- **Perbaikan**: Tambahkan parser redaksi URI userinfo dan key JSON sensitif (`apiKey`, `api_key`, `token`, `secret`, `password`, `tlsKey`) di `internal/store/redact.go` beserta unit test di `internal/store/`.

### `SH-07` — `TabSessionManager` (`tab_session.go`) bocor koneksi idle dan mengembalikan sesi tercemar ke pool bersama
- **Kategori**: `BUG` | **Prioritas**: `P1` | **Usaha**: `M`
- **Lokasi**: `internal/driver/tab_session.go:1-150`
- **Driver Terdampak**: `postgres`, `oracle`, `mssql`, `clickhouse`, `mysql`/`mariadb`.
- **Masalah**:
  1. Tidak ada batas maksimum jumlah sesi tab aktif maupun *idle timeout eviction* untuk tab yang tidak memiliki transaksi terbuka, sehingga pembukaan banyak tab dapat menghabiskan pool koneksi (`SetMaxOpenConns`).
  2. Saat `CloseSession` (`tab_session.go:124`) dipanggil, `*sql.Conn` dikembalikan ke pool `database/sql` tanpa membersihkan state sesi (seperti `SET ROLE`, `search_path`, `session_replication_role` di PG; `CURRENT_SCHEMA`, `NLS_DATE_FORMAT`, variabel package di Oracle).
  3. Driver seperti PostgreSQL dan Oracle juga memerlukan `WithRawConn(tabID, fn)` untuk akses driver koneksi fisik secara aman.
- **Perbaikan**: Tambahkan mekanisme batas sesi + idle eviction (hanya untuk sesi tanpa transaksi aktif), panggil hook cleanup/reset (atau kembalikan `driver.ErrBadConn` agar koneksi dibuang dari pool bila sesi telah dimodifikasi), dan sediakan `WithRawConn`.

### `SH-08` — Orkestrasi transaksi manual, savepoint, dan `EXPLAIN` di `query_service.go` tidak konsisten antar-dialek
- **Kategori**: `BUG` | **Prioritas**: `P1` | **Usaha**: `M`
- **Lokasi**: `internal/services/query_service.go:93-103, 149, 189, 329-468`
- **Driver Terdampak**: `oracle`, `sqlite`, `elasticsearch`, `postgres`, `mysql`/`mariadb`.
- **Masalah**:
  1. Deteksi implicit commit DDL (`query_service.go:149, 189`) hanya memeriksa `isMySQLFamily`, belum menyertakan `oracle` (`CREATE`/`DROP`/`ALTER`/`TRUNCATE` di Oracle otomatis melakukan commit transaksi aktif).
  2. `Savepoint` & `RollbackToSavepoint` (`query_service.go:430-468`) belum memiliki `case "oracle":` (tanpa tanda kutip dan validasi identifier Oracle).
  3. Untuk `sqlite` yang memakai koneksi tunggal saat transaksi terbuka, `Execute` di tab lain tidak langsung ditolak lewat pengecekan `activeTx` di `QueryService`, melainkan menunggu hingga `busy_timeout`.
  4. `query_service.go:93-103` memblokir `EXPLAIN` secara keras untuk `elasticsearch`/`es` padahal Elasticsearch mendukung `_explain` dan `profile`.
- **Perbaikan**: Perluas `hasDDLImplicitCommit := isMySQLFamily || driverName == "oracle"`, tambahkan `case "oracle":` di savepoint, tambahkan guard `activeTx` cepat untuk SQLite, dan buka dukungan `EXPLAIN` untuk Elasticsearch.

### `SH-09` — `backup_tools.go` dan `schema_backup_service.go` membuat binary palsu, salah ekstensi file, dan `restoreDatabaseNativeSQL` tidak sadar dialek
- **Kategori**: `BUG` | **Prioritas**: `P1` | **Usaha**: `M`
- **Lokasi**: `internal/services/backup_tools.go:255, 1487-1509`, `internal/services/schema_backup_service.go:503-512`
- **Driver Terdampak**: `mongodb`, `oracle`, `mssql`, `sqlite`, `mysql`/`mariadb`.
- **Masalah**:
  1. `writePortableToolExecutable` (`backup_tools.go:255`) menulis skrip `echo` palsu untuk tool tertentu (seperti `mongodump`/`mongorestore`) ketika binary tidak tersedia, membuat UI menampilkan status "Installed" dan proses backup menghasilkan sukses palsu tanpa data.
  2. `schema_backup_service.go:503-512` menamai file backup dengan ekstensi `.sql` termasuk untuk `mongodb` (seharusnya `.archive` / `.archive.gz`).
  3. `backupDatabaseNativeSQL` melakukan paging tanpa `ORDER BY` stabil (berisiko duplikasi/kehilangan baris di MSSQL/Oracle) dan tidak mengurutkan tabel berdasarkan FK; sementara `restoreDatabaseNativeSQL` / `streamSQLStatements` gagal pada batch `GO` (MSSQL), transaksi tunggal `BEGIN/COMMIT` (SQLite), dan komentar/escape MySQL.
- **Perbaikan**: Hapus pembuatan binary palsu di `backup_tools.go` dan tampilkan panduan instalasi resmi saat download gagal; sesuaikan ekstensi file backup berdasarkan `conn.Driver`; dan delegasikan pemecahan statement restore ke splitter dialek di `splitter.go`.

### `SH-10` — `export_service.go` merusak presisi int64 JSON, salah menghitung progres, dan salah mengutip identifier
- **Kategori**: `BUG` | **Prioritas**: `P1` | **Usaha**: `M`
- **Lokasi**: `internal/services/export_service.go:294, 792, 1058-1062, 1314-1328`
- **Driver Terdampak**: `elasticsearch`, `qdrant`, `mongodb`, `redis`, semua driver SQL.
- **Masalah**:
  1. `parseJSONIfPossible` (`export_service.go:1314-1328`) memakai `json.Unmarshal` tanpa `UseNumber()`, sehingga angka 64-bit `> 2^53` pada objek/array JSON bersarang terkorupsi menjadi `float64` saat export `.json`/`.jsonl`/`es_bulk`.
  2. Saat import batch gagal sebagian (`export_service.go:1058-1062`), `totalImported += affected` tidak ditambahkan sebelum `if err != nil`, membuat pelaporan jumlah baris berhasil tidak akurat.
  3. `quoteIdentifier` (`:294`) belum menangani quoting yang aman untuk driver non-SQL seperti `redis`, dan jalur export `ejson` MongoDB (`:792`) meratakan BSON sehingga tipe khusus (`ObjectId`, `Decimal128`, `Date`) hilang.
- **Perbaikan**: Ganti `json.Unmarshal` di `parseJSONIfPossible` dengan `json.NewDecoder` + `UseNumber()`, perbarui `totalImported` sebelum cek error, perbaiki `quoteIdentifier`, dan gunakan jalur streaming native untuk EJSON/Qdrant JSONL.

### `SH-11` — `schema_ddl_service.go`, `schema_diff_service.go`, dan `data_diff_service.go` bias PostgreSQL dan bermasalah di Oracle/NoSQL
- **Kategori**: `BUG` | **Prioritas**: `P1` | **Usaha**: `M`
- **Lokasi**: `internal/services/schema_ddl_service.go:97, 160-170`, `internal/services/schema_diff_service.go:869-881`, `internal/services/data_diff_service.go:80-98, 175-185, 255-262`
- **Driver Terdampak**: `oracle`, `mongodb`, `redis`, `mysql`/`mariadb`, `mssql`.
- **Masalah**:
  1. `GetDatabaseDDL` (`schema_ddl_service.go:97, 160-170`) membatasi `sortTablesByFKDependencies` serta ekspor Sequences, Views, Materialized Views, Routines, dan Triggers hanya untuk `driverName == "postgres"`.
  2. `formatColumnDef` (`schema_diff_service.go:869-881`) menghasilkan `<col> <type> NOT NULL DEFAULT <expr>`, yang ditolak oleh Oracle (Oracle mewajibkan `DEFAULT` sebelum `NOT NULL`); `schema_diff_service.go` juga belum menangani MongoDB views dan opsi index (TTL/partial filter).
  3. `CompareTableData` (`data_diff_service.go`): tidak menormalisasi `""` vs `nil` untuk kolom `VARCHAR2`/`CLOB` nullable di Oracle, mencocokkan kolom secara case-insensitive (`:256`) padahal identifier bisa case-sensitive, serta belum memberi guard/label yang tepat untuk driver non-tabular seperti Redis (`RD-27`) dan Elasticsearch.
- **Perbaikan**: Perluas `GetDatabaseDDL` ke Oracle dan driver SQL lain, ubah urutan `formatColumnDef` menjadi `DEFAULT ... NOT NULL` (sah di semua RDBMS SQL), perbaiki pencocokan case kolom & opsi normalisasi string kosong di `data_diff_service.go`, serta blokir/sesuaikan UI diff untuk driver non-relasional.

### `SH-12` — Frontend bersama (`App.tsx`, `gridFormatters.ts`, `CopyAsModal`, `DatabaseExplorer`) membungkus query NoSQL dengan SQL & salah tipe edit
- **Kategori**: `BUG` | **Prioritas**: `P1` | **Usaha**: `M`
- **Lokasi**: `frontend/src/App.tsx:1638-1665`, `frontend/src/utils/gridFormatters.ts`, `frontend/src/components/layout/DatabaseExplorer.tsx`
- **Driver Terdampak**: `mongodb`, `mssql`, `oracle`, `redis`, `qdrant`, `elasticsearch`.
- **Masalah**:
  1. `App.tsx:1638-1665` membungkus filter JSON MongoDB dengan `WHERE (...)` SQL yang tidak valid, dan membuat query grid MSSQL `SELECT * FROM ...` tanpa `ORDER BY` default.
  2. `getColumnInputType` dan `formatSqlLiteral` di `gridFormatters.ts` belum menerima parameter `driver`, sehingga `Date`/`Timestamp` MongoDB terpotong oleh input tanggal HTML dan literal tanggal/timestamp Oracle salah format.
  3. `CopyFormatSelector.tsx` dan `CopyAsModal.tsx` tetap menampilkan format `PG COPY FROM STDIN` (`pg_copy`) untuk koneksi non-PostgreSQL (`qdrant`, `elasticsearch`, `mongodb`).
  4. `DatabaseExplorer.tsx` dan `App.tsx` meng-hardcode daftar 16 database (`0..15`) untuk Redis tanpa memperhatikan Cluster/Cloud atau `CONFIG GET databases`.
- **Perbaikan**: Gunakan builder query sesuai `driver` di `App.tsx`, teruskan parameter `driver` ke `gridFormatters.ts`, sembunyikan `pg_copy` untuk driver non-PostgreSQL, dan baca daftar DB Redis secara dinamis dari `ListDatabases`.

---

## 3. Fitur yang Belum Ada

### `SH-13` — Kontrak opsional `QueryCanceller` lintas-driver pada `driver.go` & `query_service.go`
- **Kategori**: `FITUR` | **Prioritas**: `P1` | **Usaha**: `M`
- **Lokasi**: `internal/driver/driver.go`, `internal/services/query_service.go`
- **Masalah**: Beberapa driver (MongoDB, ClickHouse, Oracle, Qdrant) tidak selalu menghentikan eksekusi berat di server hanya dengan membatalkan `context.Context` pada soket lokal.
- **Perbaikan**: Definisikan interface opsional `QueryCanceller` (`CancelExecution(ctx context.Context, opToken string) error`) di `internal/driver/driver.go` dan hubungkan ke `QueryService.CancelQuery` agar tiap driver dapat mengirim perintah pembatalan sisi-server (`killOp`, `KILL QUERY`, `OCIBreak`/kontrol pool) dengan timeout singkat.

### `SH-14` — Perluasan struct kontrak bersama (`driver.TriggerMeta` & `driver.QueryRequest`)
- **Kategori**: `FITUR` | **Prioritas**: `P1` | **Usaha**: `S`
- **Lokasi**: `internal/driver/driver.go:105`
- **Masalah**: `TriggerMeta` belum memiliki field `Definition` dan `Condition` untuk menampilkan DDL trigger lengkap (SQLite, Oracle, Postgres), dan `QueryRequest` belum memiliki field `TimeoutSeconds int` agar worksheet dapat menentukan timeout per eksekusi atau tanpa batas (`< 0`).
- **Perbaikan**: Tambahkan field opsional `Definition` dan `Condition` (`json:"...,omitempty"`) pada `TriggerMeta`, serta `TimeoutSeconds int` pada `QueryRequest` yang dibaca oleh `QueryService.ExecuteQuery`.

### `SH-15` — Pipeline Export/Import streaming native untuk format non-tabular & presisi tinggi
- **Kategori**: `FITUR` | **Prioritas**: `P2` | **Usaha**: `M`
- **Lokasi**: `internal/services/export_service.go`
- **Masalah**: Export/Import pada MongoDB (`ejson`), Qdrant (JSONL `{id, vector, payload}`), dan Elasticsearch (`es_bulk`) saat ini melewati perataan tabel `[]any` yang menghilangkan tipe BSON/vector/int64.
- **Perbaikan**: Tambahkan jalur streaming berbasis `RowStreamer` / native document writer per format khusus di `export_service.go`.

---

## 4. Fitur yang Sebaiknya Tidak Ada (`HAPUS`)

### `SH-16` — Hapus kode mati, binary tool palsu, dan duplikasi parser di lapisan bersama
- **Kategori**: `HAPUS` | **Prioritas**: `P2` | **Usaha**: `S`
- **Lokasi**: `internal/driver/executor.go:175-190`, `internal/services/backup_tools.go:255, 1487-1509`, `internal/driver/splitter.go` (`parseRedisArgsForCheck`)
- **Masalah**:
  1. Cabang khusus `time`/`timetz` PostgreSQL di `executor.go:175-190` tidak pernah tercapai karena `pgx` selalu mengembalikan `string`.
  2. `writePortableToolExecutable` (`backup_tools.go:255`) membuat binary palsu yang menyesatkan user dan menghasilkan backup kosong.
  3. `isOraclePLSQLBlock` (`backup_tools.go:1487-1509`) dan `parseRedisArgsForCheck` (`splitter.go`) menduplikasi logika parsing yang seharusnya terpusat di satu tokenizer per dialek.
- **Perbaikan**: Hapus keempat blok tersebut bersamaan dengan selesainya konsolidasi parser di `SH-02` dan perbaikan backup di `SH-09`.

---

## 5. Urutan Pengerjaan (Roadmap)

| Fase | Item | Fokus Utama | Perkiraan Usaha |
| :--- | :--- | :--- | :--- |
| **Fase 1 — Keamanan & Kontrak Inti** | `SH-01`, `SH-02`, `SH-06`, `SH-13`, `SH-14` | Guard read-only lintas-dialek, konsolidasi splitter/tokenizer, redaksi secret JSON/URI, kontrak `QueryCanceller` & `QueryRequest.TimeoutSeconds` | L |
| **Fase 2 — Integritas Data & Koneksi** | `SH-03`, `SH-04`, `SH-05`, `SH-07`, `SH-08` | Normalisasi scan Oracle/CH/SQLite, paging Oracle/CH/MSSQL & multi-resultset, SSH tunnel & TLS HTTP/URI, lifecycle `TabSessionManager`, transaksi & savepoint | L |
| **Fase 3 — Layanan Skema, Backup, Export, & UI** | `SH-09`, `SH-10`, `SH-11`, `SH-12`, `SH-15` | Hapus binary palsu & restore sadar-dialek, presisi int64 `export_service`, DDL/Diff multi-dialek, perbaikan query builder & formatter frontend | L |
| **Fase 4 — Pembersihan Kode Bersama** | `SH-16` | Hapus cabang mati PG di `executor.go` dan parser duplikat | S |

---

## 6. Catatan untuk Pelaksana

- **Koordinasi perubahan dengan test lintas-driver**: Setiap modifikasi di `internal/driver/splitter.go`, `internal/driver/executor.go`, `internal/driver/tab_session.go`, dan `internal/manager/session_manager.go` wajib diikuti eksekusi seluruh test suite Go (`go test ./internal/...`) agar perbaikan untuk satu dialek tidak merusak dialek lain.
- **Urutan eksekusi bersama plan driver**: Item `SH-01`, `SH-02`, `SH-03`, `SH-04`, dan `SH-14` menjadi prasyarat langsung bagi banyak item P0 di `plan_oracle.md`, `plan_clickhouse.md`, `plan_mssql.md`, `plan_mongodb.md`, `plan_redis.md`, dan `plan_elasticsearch.md` — selesaikan kontrak & helper di sini terlebih dahulu sebelum tim driver mengimplementasikan cabang spesifiknya.
- **Frontend type-safety**: Saat memperbarui `gridFormatters.ts` dan `App.tsx`, pastikan semua pemanggil `getColumnInputType` dan `formatSqlLiteral` menerima `driver` secara konsisten agar TypeScript build (`npm run build`) tetap bersih.
