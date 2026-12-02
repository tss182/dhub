# Rencana Perbaikan Driver Oracle — DHub

Tanggal review: 2026-11-27. Commit basis: f61b076.

## 0. Cakupan

| Area | File | Catatan |
| :--- | :--- | :--- |
| Backend driver | `internal/driver/oracle/oracle.go` (965 baris) | koneksi `go-ora`, pin koneksi tab, metadata `ALL_*`, DDL generator, `Execute`, `CancelExecution`, `ApplyChanges` |
| Test | `internal/driver/oracle/oracle_test.go` (131 baris) | hanya 4 unit test string murni (tanpa DB live) |
| Session manager | `internal/manager/session_manager.go:665-703, 708-746` (`createDriver` `case "oracle"`, `resolveSSHRemoteTarget`) | penyusunan URL `go_ora.BuildUrl`, opsi `SSL`/`WALLET`, SSH tunnel |
| Kode bersama yang disentuh | `internal/driver/executor.go` (580 baris), `internal/driver/splitter.go` (1821 baris), `internal/driver/tab_session.go` (150 baris) | detail akar masalah di plan_shared.md, di sini dampak khusus Oracle |
| Service | `internal/services/query_service.go`, `backup_tools.go`, `schema_backup_service.go`, `schema_ddl_service.go`, `schema_diff_service.go`, `export_service.go`, `data_diff_service.go`, `internal/store/redact.go` | cabang `oracle` dan tempat yang lupa menangani `oracle` |
| Frontend | `frontend/src/utils/driverCapabilities.ts`, `utils/sqlIdentifier.ts`, `components/modals/ConnectionDialog.tsx`, `CreateTableModal.tsx`, `RenameTableModal.tsx`, `components/users/UserManager.tsx`, `components/layout/DatabaseExplorer.tsx`, `components/grid/DataGrid.tsx`, `components/grid/gridFormatters.ts`, `components/editor/SqlWorksheet.tsx`, `components/monitor/ActivityMonitor.tsx`, `App.tsx` | kapabilitas, quoting identifier `"`, DDL designer, edit sel, explain, activity monitor |
| Library | `github.com/sijms/go-ora/v2 v2.9.0` (`go.mod` baris 13), Go 1.26.0 | perilaku diverifikasi langsung dari source di module cache |

Hasil test (dijalankan saat review, tanpa docker):

- `go test ./internal/driver/oracle/...` → **lulus** (4 test: `TestQuoteIdentAndQualifiedName`, `TestFormatOracleType`, `TestGenerateDMLPreview`, `TestGenerateOracleDDL`; tidak ada integration test DB live).
- `go vet ./internal/driver/oracle/...` → **bersih** (exit 0).
- Probe unit `go test -overlay` dijalankan sementara pada `internal/driver` untuk memverifikasi perilaku nyata `SplitStatementsForDialect`, `ValidateReadOnlyScript`, dan `wrapSelectForPaging` terhadap PL/SQL dan kuotasi `q'[...]'`.

Perilaku `go-ora/v2` v2.9.0 yang diverifikasi dari source library dan dipakai sebagai dasar temuan:

- `value_setter.go:354-360` (`setFieldValue`) & `parameter.go:553-587, 687-690`: saat di-scan ke `*any` (`executor.go:472-476`), `NUMBER` dikembalikan sebagai `string` desimal eksak (`num.String()` di `number.go:275-305`), sehingga presisi `NUMBER(38)` aman saat baca. `BINARY_FLOAT`/`BINARY_DOUBLE` dikembalikan sebagai `float32`/`float64`. `DATE`, `TIMESTAMP`, `TIMESTAMPTZ`, dan `TimeStampLTZ` dikembalikan sebagai `time.Time`.
- `command.go:247-261` & `parameter.go:304, 712-782`: default `LobFetch` adalah `INLINE` (`configurations/connect_config.go:88`). Untuk `CLOB`/`NCLOB` biasa, `DataType` ditulis ulang menjadi `LongVarChar` dan dikembalikan sebagai `string`. Namun bila `col.IsJson == true` (mis. kolom `CLOB CHECK (c IS JSON)` di Oracle 12c–19c) atau `LOB FETCH=STREAM`, `par.oPrimValue` dikembalikan sebagai struct `go_ora.Lob` (`lob.go:31-46`, semua field privat!) yang ter-marshal ke JSON menjadi `{}`. Kolom `BFILE` dikembalikan sebagai `go_ora.BFile` (`{"Valid":true}`).
- `result_set.go:123-125` & `oracletype_string.go:57-110`: `ColumnTypeDatabaseTypeName()` mengembalikan `TNSType.String()`, **bukan** nama tipe SQL DDL! `BLOB` (mode `INLINE` non-JSON) diubah ke `LongRaw` (`command.go:256`) sehingga mengembalikan `"LongRaw"` (tanpa spasi); `BLOB IS JSON` mengembalikan `"OCIBlobLocator"`; `BFILE` mengembalikan `"OCIFileLocator"`; `TIMESTAMP WITH TIME ZONE` mengembalikan `"TimeStampTZ_DTY"` atau `"TimeStampTZ"`; `TIMESTAMP WITH LOCAL TIME ZONE` mengembalikan `"TimeStampLTZ_DTY"` atau `"TimeStampeLTZ"`; `VARCHAR2` dan `NVARCHAR2` sama-sama mengembalikan `"NCHAR"`.
- `parameter_encode.go:14-52` & `value_getter.go:99-206`: argumen Go bertipe `string` selalu di-bind sebagai `NCHAR` (`VARCHAR2`). Default NLS klien di `configurations/connect_config.go:103` adalah `AMERICAN_AMERICA` (format tanggal default Oracle `'DD-MON-RR'`). Mengirim string ISO `"2026-11-27 14:35:22"` sebagai `string` ke kolom `DATE`/`TIMESTAMP` memicu konversi implisit server dan gagal `ORA-01861`. Mengirim `"0xdeadbeef"` sebagai `string` ke kolom `RAW`/`BLOB` gagal `ORA-01465`. Selain itu `getLob` (`value_getter.go:187-205`) mengubah slice/string kosong `len == 0` menjadi `nil` (`NULL`).
- `connection_string.go:98-117` & `configurations/connect_config.go:67-71, 122-124, 143-175, 239-240, 332-333, 418-472`: `BuildUrl(host, port, service, user, pass, opts)` menaruh `service` sebagai `ServiceName`. Koneksi via **SID** wajib mengosongkan `service` dan mengisi `opts["SID"] = sid`; koneksi via **TNS descriptor** memakai `opts["connStr"] = "(DESCRIPTION=...)"`; role `SYSDBA`/`SYSOPER` memakai `opts["DBA PRIVILEGE"]`. Opsi `WALLET` (`configurations/wallet.go:42-157`) wajib berupa **path direktori** berisi `cwallet.sso` (atau `ewallet.p12` + `WALLET PASSWORD`), **bukan** file `.pem`. Parameter URL yang tidak dikenal langsung ditolak dengan error `unknown URL option`. Bila `user` atau `password` kosong, `go-ora` diam-diam beralih ke `AuthType = OS`.
- `network/session.go:195-230` (`StartContext`): saat `ctx.Done()` terpicu sesudah sesi tersambung, `go-ora` memanggil `session.BreakConnection()` (mengirim paket TNS break/marker yang memicu `ORA-01013` tanpa memutus soket TCP).
- `connection.go:1353-1358` (`ResetSession`) & `command.go:568-570` (`getExeOption`): `ResetSession` hanya mengecek `conn.bad` dan **tidak mereset state sesi** (`CURRENT_SCHEMA`, `NLS_*`, variabel global package). Saat di luar `sql.Tx`, `conn.autoCommit` bernilai `true` (bit `0x100` dikirim pada `DML` dan `PLSQL`). Saat di dalam `sql.Tx`, `conn.autoCommit` bernilai `false` sampai `tx.Commit()`/`tx.Rollback()` dipanggil.

## 1. Ringkasan temuan

| ID | Judul | Kategori | Prio | Effort |
| :--- | :--- | :--- | :--- | :--- |
| OR-01 | Splitter PL/SQL memotong blok `DECLARE`, `PACKAGE`, `TRIGGER`, `WITH FUNCTION`, dan literal `q'[...]'`, lalu langsung mengeksekusi sisanya | BUG | P0 | L |
| OR-02 | Bypass mode Read-Only lewat literal `q'[...]'`, `WITH FUNCTION` + `PRAGMA AUTONOMOUS_TRANSACTION`, dan ketiadaan `SET TRANSACTION READ ONLY` | BUG | P0 | M |
| OR-03 | Edit sel `DATE` dan `TIMESTAMP` memotong jam-menit-detik ke `00:00:00`, membuang zona waktu, lalu gagal `ORA-01861` saat `ApplyChanges` | BUG | P0 | M |
| OR-04 | Kolom biner (`BLOB`, `LONG RAW`, `RAW`, `BFILE`) dan `CLOB`/`BLOB IS JSON` rusak saat dibaca (`string(b)` / `{}`) dan gagal `ORA-01465` saat `ApplyChanges` | BUG | P0 | M |
| OR-05 | SQL Injection identifier `"` di frontend (`CreateTableModal` & `DatabaseExplorer`) | BUG | P0 | M |
| OR-06 | Transaksi manual rusak oleh implicit commit DDL Oracle, `COMMIT`/`ROLLBACK` manual di editor, dan hilangnya `CURRENT_SCHEMA` | BUG | P0 | M |
| OR-07 | Backup & Restore native SQL korup/gagal: tanpa snapshot & `ORDER BY`, gagal `ORA-32795` (`IDENTITY`), `ORA-01861`/`ORA-01465`, dan mewajibkan `sqlplus` palsu | BUG | P0 | M |
| OR-08 | SSH Tunnel gagal saat port kosong atau memakai URL `oracle://`; opsi SSL diabaikan untuk input URL | BUG | P1 | S |
| OR-09 | Pool maksimal 4 koneksi + koneksi tab ter-pin menyebabkan aplikasi macet; `CancelExecution` gagal untuk non-DBA, `SYSDBA`, dan Oracle < 18c | BUG | P1 | M |
| OR-10 | State sesi (`CURRENT_SCHEMA`, `NLS_*`, package state) bocor di pool karena `go-ora` `ResetSession` kosong | BUG | P1 | S |
| OR-11 | Paging Oracle: halaman pertama tanpa `FETCH FIRST`/`ROWNUM`, gagal `ORA-00933` di Oracle 11g, dan melewati CTE `WITH` | BUG | P1 | M |
| OR-12 | Tombol Explain mengirim `EXPLAIN PLAN FOR` yang justru dilewati oleh `OracleDriver.Execute` sehingga hasil selalu kosong | BUG | P1 | S |
| OR-13 | `CreateTableModal` merusak tipe `TIMESTAMP WITH [LOCAL] TIME ZONE`/`INTERVAL`/`LONG RAW`, mengutip `SYSDATE`, dan mengabaikan constraint/trigger saat Edit | BUG | P1 | L |
| OR-14 | Schema Diff ke Oracle menghasilkan DDL tidak valid: `NOT NULL DEFAULT` terbalik, `ADD NOT NULL` gagal `ORA-01758`, dan `ON UPDATE` pada FK | BUG | P1 | M |
| OR-15 | `GetTableStructure` & `generateOracleDDL` salah: kolom virtual jadi `DEFAULT`, indeks PK ganda (`ORA-01408`), ekspresi `SYS_NC...$`, dan `UNIQUE`/trigger hilang | BUG | P1 | M |
| OR-16 | `GetObjectDDL` & `GetDatabaseDDL` gagal `ORA-31603` pada `FUNCTION`/`PACKAGE` lalu memunculkan error SQLite; ekspor DDL skema tidak lengkap | BUG | P1 | S |
| OR-17 | `driverCapabilities` & aksi klik kanan salah dialek: Sequence & Savepoint tersembunyi, `DROP TRIGGER IF EXISTS`, `SAVEPOINT "x"`, dan dialog SQLite | BUG | P1 | M |
| OR-18 | String kosong `''` menjadi `NULL` di Oracle: memicu diff palsu `""` vs `NULL` di `DataDiffService` dan membingungkan saat edit sel | BUG | P1 | S |
| OR-19 | User Manager Oracle: `CREATE USER` tanpa `QUOTA` gagal `ORA-01950`, user sistem `SYS`/`SYSTEM` bisa dihapus, dan password dikirim lewat SQL mentah | BUG | P1 | M |
| OR-20 | Dukungan koneksi via SID, TNS Descriptor (`(DESCRIPTION=...)`), dan role `SYSDBA`/`SYSOPER` | FITUR | P2 | M |
| OR-21 | Konfigurasi SSL/Wallet salah konsep: pemilih file `.pem` untuk `WALLET` folder, `preferred` memaksa TCPS tanpa fallback, dan cert/key klien diabaikan | BUG | P2 | S |
| OR-22 | Pemisahan `PACKAGE` vs `PACKAGE BODY`, `SYNONYM`, `DATABASE LINK`, serta panel error kompilasi `ALL_ERRORS` setelah `CREATE OR REPLACE` | FITUR | P2 | M |
| OR-23 | Pengambilan output `DBMS_OUTPUT` (`DBMS_OUTPUT.ENABLE` & `GET_LINES`) di `SqlWorksheet` | FITUR | P2 | M |
| OR-24 | Copy as SQL (`INSERT`/`UPDATE`) menghasilkan multi-row `VALUES (...), (...)` dan literal `TRUE`/`FALSE` yang gagal di Oracle 11g–21c | BUG | P2 | S |
| OR-25 | `ListObjects` & `GetTableStructure` menelan semua error query, mengabaikan `rows.Err()`, dan menampilkan tabel Recycle Bin (`BIN$...`) | BUG | P2 | S |
| OR-26 | Activity Monitor hanya menampilkan `SQL_ID` tanpa teks SQL (`V$SQL`), tanpa info blocking/wait, dan gagal bagi user tanpa `V$SESSION` | FITUR | P2 | S |
| OR-27 | Aksi `DBMS_MVIEW.REFRESH` untuk Materialized View dan `PURGE` / Recycle Bin untuk tabel | FITUR | P2 | S |
| OR-28 | Hapus menu Create/Drop/Edit Database, Create/Drop Schema SQL, Move Table (`SET SCHEMA`), dan opsi `ON UPDATE` Foreign Key untuk Oracle | HAPUS | P2 | S |
| OR-29 | Hapus downloader palsu `sqlplus` di Backup/Restore Modal dan perbaiki opsi enkripsi jaringan default | HAPUS | P2 | S |
| OR-30 | Dukungan implicit result sets (`DBMS_SQL.RETURN_RESULT` / `NextResultSet`) untuk prosedur Oracle 12c+ | FITUR | P2 | M |
| OR-31 | Kode mati `OracleDriver.BeginTx` | HAPUS | P3 | S |
| OR-32 | `ApplyChanges` mengeksekusi `INSERT` satu per satu dalam loop jaringan, belum memakai array binding `go-ora` | BUG | P3 | S |
| OR-33 | Kesadaran PDB/CDB (`CON_NAME` vs `DB_NAME`) di `ListDatabases` dan ringkasan Tablespace | FITUR | P3 | S |
| OR-34 | Pencocokan nama kolom case-insensitive di `CreateTableModal` dan `DataDiffService` merusak identifier ber-quote `"id"` vs `"ID"` | BUG | P3 | S |
| OR-35 | Dukungan tipe `VECTOR` (Oracle 23ai) dan `JSON` native (Oracle 21c+) | FITUR | P3 | S |
| OR-36 | Tidak ada integration test untuk driver Oracle (Docker `gvenzl/oracle-free`) | TEKNIS | P3 | M |

Jumlah: P0 = 7, P1 = 12, P2 = 11, P3 = 6.

## 2. Detail temuan

### OR-01 — Splitter PL/SQL memotong blok `DECLARE`, `PACKAGE`, `TRIGGER`, `WITH FUNCTION`, dan literal `q'[...]'`, lalu langsung mengeksekusi sisanya

- **Kategori / Prio / Effort**: BUG / P0 / L
- **Lokasi**:
  - `internal/driver/splitter.go:497-507, 531-609` (`SplitStatementsForDialect`, pelacakan `pendingCompoundBody` & `beginDepth`)
  - `internal/driver/oracle/oracle.go:705` (`Execute`, memanggil `ExecuteStatementsWithDialect(..., "oracle", ...)`)
  - `internal/services/backup_tools.go:1457-1509` (`streamSQLStatements`, `isOraclePLSQLBlock`)
- **Masalah**: Akar masalah ada di splitter kode bersama (lihat plan_shared.md), tetapi dampaknya paling fatal di Oracle karena PL/SQL memakai `;` di dalam badan blok dan `/` pada baris tersendiri sebagai terminator skrip:
  1. `SplitStatementsForDialect` hanya mengaktifkan `pendingCompoundBody` pada `CREATE [OR REPLACE] FUNCTION|PROCEDURE|TRIGGER`. Blok anonim `DECLARE v NUMBER; BEGIN ... END;` terpotong tepat pada `;` pertama sesudah `NUMBER`.
  2. `CREATE OR REPLACE PACKAGE pkg AS PROCEDURE p; END pkg;` tidak pernah memiliki kata kunci `BEGIN`, sehingga terpotong pada setiap `;`.
  3. `CREATE OR REPLACE PACKAGE BODY pkg AS PROCEDURE p1 IS BEGIN NULL; END p1; BEGIN DELETE FROM emp; END pkg;` menurunkan `beginDepth` ke `0` pada `END p1;`, memutus statement pertama (gagal kompilasi), lalu **mengeksekusi sisa bagian inisialisasi package `BEGIN DELETE FROM emp; END;` sebagai anonymous block aktif di database!**
  4. `CREATE TRIGGER ... DECLARE v NUMBER; BEGIN DELETE FROM audit_log; END;` terpotong di bagian `DECLARE`, lalu bagian `BEGIN DELETE ... END;` langsung dieksekusi live!
  5. Query Oracle 12c+ `WITH FUNCTION f(x NUMBER) RETURN NUMBER IS BEGIN RETURN x+1; END; SELECT f(1) FROM dual;` terbelah menjadi dua statement tidak valid.
  6. Literal alternatif Oracle `q'[halo; dunia's]'`, `q'{...}'`, `q'<...>'`, `q'(...)'`, `nq'[...]'` tidak dikenali sehingga `'` tunggal atau `;` di dalamnya merusak parser.
  7. Terminator baris tunggal `/` khas SQL*Plus/SQLcl tidak dikenali sebagai pemisah blok PL/SQL; sebaliknya di `backup_tools.go:1487` (`isOraclePLSQLBlock`), bila file `.sql` tidak diakhiri `/`, seluruh sisa file ditelan ke dalam satu statement raksasa.
- **Dampak**: Eksekusi package body atau trigger yang gagal kompilasi justru **menjalankan DML di dalam blok `BEGIN ... END` secara langsung terhadap tabel produksi** (kehilangan/korupsi data). Hampir semua skrip PL/SQL nyata gagal dijalankan dari `SqlWorksheet`.
- **Cara reproduksi**:
  1. Jalankan di `SqlWorksheet` koneksi Oracle:
     ```sql
     CREATE OR REPLACE PACKAGE BODY demo_pkg AS
       PROCEDURE p1 IS BEGIN NULL; END p1;
     BEGIN
       DELETE FROM my_table;
     END demo_pkg;
     /
     ```
  2. Statement pertama gagal `ORA-00900`/`PLS-00103`, tetapi statement pecahan berikutnya (`BEGIN DELETE FROM my_table; END;`) dieksekusi sebagai blok PL/SQL anonim dan menghapus isi `my_table`!
- **Langkah perbaikan**:
  1. Koordinasikan perbaikan state-machine dialek `"oracle"` di `internal/driver/splitter.go` (lihat plan_shared.md):
     - Dukung literal kuotasi alternatif `[nN]?[qQ]'<pembuka>...<penutup>'` (pasangan `[]`, `{}`, `<>`, `()`, atau karakter tunggal identik).
     - Untuk dialek `"oracle"`, masuk ke mode PL/SQL unit ketika statement diawali `DECLARE`, `BEGIN`, atau `CREATE [OR REPLACE] [EDITIONABLE|NONEDITIONABLE] (PROCEDURE|FUNCTION|PACKAGE|PACKAGE BODY|TRIGGER|TYPE|TYPE BODY)` serta klausa `WITH FUNCTION` / `WITH PROCEDURE` (12c+).
     - Di dalam mode PL/SQL unit, lacak kedalaman blok secara akurat (`DECLARE`/`IS`/`AS` level unit, nested `PROCEDURE`/`FUNCTION` di dalam package body, `BEGIN`, `CASE` ekspresi vs `CASE` statement, `IF ... END IF`, `LOOP ... END LOOP`) dan dukung baris tunggal `/` sebagai terminator eksplisit unit PL/SQL (serta buang trailing `/` agar `go-ora` tidak gagal `ORA-00900` atau `PLS-00103` karena `/` tidak boleh dikirim ke engine OCI/TNS).
  2. Hapus duplikasi parser `isOraclePLSQLBlock` di `internal/services/backup_tools.go:1487-1509` dan gunakan tokenizer streaming yang konsisten dengan `splitter.go` (lihat plan_shared.md).
- **Test yang harus ditambah**:
  - `TestSplitStatementsOraclePLSQL` di `internal/driver/splitter_test.go`: menguji `DECLARE ... BEGIN ... END;`, `CREATE PACKAGE` (tanpa `BEGIN`), `CREATE PACKAGE BODY` dengan banyak subprogram + blok inisialisasi, `CREATE TRIGGER` dengan `DECLARE`, `WITH FUNCTION ... SELECT`, terminator `/`, serta string `q'[a;b'c]'`.
- **Kriteria selesai**:
  - [ ] Semua varian PL/SQL di atas menghasilkan jumlah dan isi statement yang tepat tanpa memotong sub-blok menjadi anonymous block liar.
  - [ ] Trailing `/` pada baris sendiri dibersihkan sebelum dikirim ke `go-ora`.

### OR-02 — Bypass mode Read-Only lewat literal `q'[...]'`, `WITH FUNCTION` + `PRAGMA AUTONOMOUS_TRANSACTION`, dan ketiadaan `SET TRANSACTION READ ONLY`

- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - `internal/driver/splitter.go:689-839` (`sanitizeSQLFlags`), `1021-1097` (`IsReadOnlySafeQueryForDialect`)
  - `internal/manager/session_manager.go:665-703` (`createDriver` `case "oracle"`, mengabaikan `cfg.IsReadOnly`)
  - `internal/driver/oracle/oracle.go:647-710, 771-785` (`OracleDriver.Execute`, `StreamQuery`)
- **Masalah**: Penjaga koneksi read-only hanya mengandalkan regex/token statis di `splitter.go` (lihat plan_shared.md) dan tidak menerapkan penguncian level sesi/transaksi di Oracle:
  1. Karena `sanitizeSQLFlags` tidak memahami literal kuotasi `q'[...]'`, penyerang/user dapat menyembunyikan seluruh blok PL/SQL di balik komentar palsu dan tanda kutip tunggal di dalam `q'[']'`:
     ```sql
     WITH FUNCTION f RETURN NUMBER IS
       x VARCHAR2(10) := q'[']'; PRAGMA AUTONOMOUS_TRANSACTION;
     BEGIN
       DELETE FROM emp; COMMIT; RETURN 1;
     END; -- '
     SELECT f() FROM dual
     ```
     Diverifikasi dengan probe Go: `ValidateReadOnlyScript(..., "oracle")` mengembalikan **`SAFE = true`** untuk payload di atas!
  2. Bahkan tanpa `q'[...]'`, memanggil fungsi tersimpan `SELECT hapus_data() FROM dual` atau paket sistem berbahaya seperti `SELECT DBMS_SCHEDULER...` / `UTL_HTTP.REQUEST('http://internal/...') FROM dual` lolos penuh karena Oracle tidak menjalankan `SET TRANSACTION READ ONLY`.
  3. Di `session_manager.go:665-703`, field `cfg.IsReadOnly` sama sekali tidak diteruskan ke `OracleDriver`.
- **Dampak**: Koneksi yang ditandai **Read-Only** oleh user dapat menghapus/mengubah data produksi (lewat `PRAGMA AUTONOMOUS_TRANSACTION` atau fungsi PL/SQL) dan melakukan SSRF lewat `UTL_HTTP`/`UTL_TCP`.
- **Cara reproduksi**:
  1. Buat koneksi Oracle dengan centang **Read-Only Mode** aktif.
  2. Buka `SqlWorksheet` dan jalankan query `WITH FUNCTION f ... PRAGMA AUTONOMOUS_TRANSACTION ... DELETE ... SELECT f() FROM dual` di atas.
  3. Query tidak diblokir validator dan baris pada tabel target benar-benar terhapus serta ter-commit!
- **Langkah perbaikan**:
  1. Di `internal/driver/splitter.go` (lihat plan_shared.md):
     - Tambahkan dukungan literal `[nN]?[qQ]'...'` pada `sanitizeSQLFlags`.
     - Pada `IsReadOnlySafeQueryForDialect` cabang `"oracle"`, tolak deklarasi `WITH FUNCTION` / `WITH PROCEDURE`, kata kunci `PRAGMA` / `AUTONOMOUS_TRANSACTION`, `FOR UPDATE`, dan paket berisiko (`DBMS_SQL`, `DBMS_SCHEDULER`, `DBMS_JOB`, `DBMS_PIPE`, `DBMS_LDAP`, `UTL_HTTP`, `UTL_TCP`, `UTL_SMTP`, `UTL_FILE`, `UTL_INADDR`), tetapi izinkan `EXPLAIN PLAN FOR <query>` bila sub-statement hanya dianalisis rencana eksekusinya.
  2. Tambahkan field `readOnly bool` pada struct `OracleDriver` (`internal/driver/oracle/oracle.go:24-31`) dan isi dari `cfg.IsReadOnly` di `session_manager.go:665-703`.
  3. Bila `o.readOnly == true`, di `OracleDriver.Execute` dan `StreamQuery` jalankan setiap eksekusi di atas `*sql.Conn` yang diawali `SET TRANSACTION READ ONLY` dan selalu diakhiri `ROLLBACK` pada `defer` (untuk menutup transaksi read-only tanpa membocorkan snapshot ke pool), serta tolak `BeginTabTx` / `ApplyChanges` di level driver dengan error eksplisit `connection is in read-only mode`. (Catatan: `PRAGMA AUTONOMOUS_TRANSACTION` di dalam fungsi *existing* milik DB tetap perlu dicegah dengan memblokir DML/PLSQL di validator karena transaksi otonom membuat sub-transaksi baru di Oracle; gabungan pertahanan validator + `SET TRANSACTION READ ONLY` menutup kedua celah).
- **Test yang harus ditambah**:
  - `TestOracleReadOnlyBypassQQuoteAndWithFunction` di `internal/driver/splitter_test.go`: memastikan payload `q'[']'`, `WITH FUNCTION`, `PRAGMA AUTONOMOUS_TRANSACTION`, `SELECT ... FOR UPDATE`, dan `UTL_HTTP` ditolak (`false`), sedangkan `SELECT 'DELETE' FROM dual` dan `q'[DELETE FROM t]'` biasa di dalam `SELECT` diizinkan (`true`).
  - Unit test di `oracle_test.go` memastikan `ApplyChanges` dan `BeginTabTx` langsung menolak saat `readOnly: true`.
- **Kriteria selesai**:
  - [ ] Semua vektor bypass `q'[...]'`, `WITH FUNCTION`, `FOR UPDATE`, dan `UTL_*`/`DBMS_*` berbahaya tertolak oleh `ValidateReadOnlyScript(..., "oracle")`.
  - [ ] `OracleDriver` mengaktifkan `SET TRANSACTION READ ONLY` + `defer ROLLBACK` saat `cfg.IsReadOnly == true`.

### OR-03 — Edit sel `DATE` dan `TIMESTAMP` memotong jam-menit-detik ke `00:00:00`, membuang zona waktu, lalu gagal `ORA-01861` saat `ApplyChanges`

- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - `frontend/src/components/grid/gridFormatters.ts:50-164` (`getColumnInputType`, `formatToDateInputValue`, `normalizeDateCommitValue`)
  - `internal/driver/executor.go:207-221` (`normalizeScannedValue`)
  - `internal/driver/oracle/oracle.go:800-815, 864-965` (`formatSQLVal`, `ApplyChanges`)
- **Masalah**: Ada tiga bug berantai dari pembacaan hingga penyimpanan kembali tipe waktu Oracle:
  1. **Kehilangan komponen jam pada `DATE`**: Berbeda dari standar ANSI SQL, tipe `DATE` di Oracle **selalu menyimpan tanggal dan waktu** (`YYYY-MM-DD HH24:MI:SS`). Di `executor.go:216`, nilai `DATE` yang jamnya `00:00:00` dipotong menjadi `"2006-01-02"`, dan di `gridFormatters.ts:54` kolom bertipe `"DATE"` dipetakan ke `<input type="date">` (`YYYY-MM-DD`). Begitu user mengklik dua kali sel `DATE` yang berisi `"2026-11-27 14:35:22"`, `formatToDateInputValue` memotongnya menjadi `"2026-11-27"`, membuang `14:35:22` secara permanen!
  2. **Kehilangan zona waktu pada `TIMESTAMP WITH [LOCAL] TIME ZONE`**: Di `executor.go:207` (lihat plan_shared.md), pengecekan zona waktu memakai `strings.Contains(lowerType, "time zone")`. Padahal `go-ora` mengembalikan `ColumnTypeDatabaseTypeName()` berupa `"TimeStampTZ_DTY"`, `"TimeStampTZ"`, `"TimeStampLTZ_DTY"`, atau `"TimeStampeLTZ"` (`oracletype_string.go:57-110`) — tidak ada yang memuat kata `"time zone"`! Akibatnya semua kolom tersebut diformat dengan `"2006-01-02 15:04:05"` sehingga **offset zona waktu dan nanodetik hilang setiap kali di-SELECT**.
  3. **Gagal `ORA-01861` saat `ApplyChanges`**: `DataGrid` mengirim perubahan sel sebagai `string` ISO (`"2026-11-27 14:35:22"` atau `"2026-11-27"`). `OracleDriver.ApplyChanges` langsung meneruskan `any` (`string`) ke `tx.ExecContext(..., args...)`. `go-ora` meng-encode `string` sebagai `NCHAR` (`VARCHAR2`) dengan default NLS klien `AMERICAN_AMERICA` (`NLS_DATE_FORMAT = 'DD-MON-RR'`). Oracle Server menolak konversi implisit string ISO tersebut dengan **`ORA-01861: literal does not match format string`** (atau `WHERE pk_date = :2` gagal mencocokkan baris `0 rows affected`).
- **Dampak**: User tidak bisa menyimpan perubahan baris yang menyentuh atau memiliki PK kolom `DATE`/`TIMESTAMP`, atau bila kebetulan cocok format, jam-menit-detik dan offset zona waktu diam-diam hilang/tertimpa `00:00:00`.
- **Cara reproduksi**:
  1. `CREATE TABLE t_dt (id NUMBER PRIMARY KEY, created_at DATE, ts_tz TIMESTAMP WITH TIME ZONE);`
  2. `INSERT INTO t_dt VALUES (1, TO_DATE('2026-11-27 14:35:22', 'YYYY-MM-DD HH24:MI:SS'), TIMESTAMP '2026-11-27 14:35:22.123456 +07:00'); COMMIT;`
  3. Buka tabel di DataGrid: `ts_tz` kehilangan `+07:00` dan `.123456`. Edit `created_at` → jam `14:35:22` hilang di editor → klik **Save Changes** → gagal `ORA-01861: literal does not match format string`.
- **Langkah perbaikan**:
  1. Di `internal/driver/executor.go:207-221` (`normalizeScannedValue`, lihat plan_shared.md):
     - Kenali `"timestamptz"`, `"timestampltz"`, `"timestampelz"`, dan `"with local time zone"` sebagai bertipe zona waktu; format dengan `"2006-01-02 15:04:05.999999999 -07:00"` (atau tanpa nanodetik bila `.Nanosecond() == 0`).
     - Untuk `TIMESTAMP` tanpa zona waktu (`"timestamp"`, `"timestamp_dty"`), pertahankan fraksi detik `".999999999"` bila tidak nol.
     - Untuk dialek `"oracle"` pada tipe `"date"`, selalu format penuh `"2006-01-02 15:04:05"` supaya jelas bahwa kolom menyimpan komponen waktu.
  2. Di `frontend/src/components/grid/gridFormatters.ts:50` (`getColumnInputType`), tambahkan parameter opsional `driver?: string`:
     - Bila `driver === 'oracle'` dan `upper === 'DATE'`, kembalikan `'datetime-local'` (bukan `'date'`), dan pastikan `normalizeDateCommitValue` mempertahankan detik `HH:mm:ss`.
     - Untuk tipe yang memuat `TIMESTAMPTZ`, `TIMESTAMPLTZ`, `TIMESTAMPELZ`, atau `TIME ZONE`, kembalikan `'text'` agar fraksi detik dan offset `+07:00` tidak dirusak `<input type="datetime-local">`.
  3. Di `internal/driver/oracle/oracle.go` (`ApplyChanges` & `formatSQLVal`):
     - Ambil peta tipe kolom tabel target sekali per panggilan `ApplyChanges` dari `ALL_TAB_COLUMNS` (`DATA_TYPE`) menggunakan `tx`.
     - Buat fungsi `coerceOracleBindValue(val any, oracleDataType string) (any, error)`:
       - Untuk `DATE`: parse string ISO (`"2006-01-02 15:04:05"`, `"2006-01-02T15:04:05"`, `"2006-01-02"`, `time.RFC3339`) menjadi `time.Time` sebelum di-bind ke `go-ora`.
       - Untuk `TIMESTAMP(...)` tanpa TZ: parse menjadi `go_ora.TimeStamp(t)`.
       - Untuk `TIMESTAMP(...) WITH [LOCAL] TIME ZONE`: parse menjadi `go_ora.TimeStampTZ(t)`.
     - Di `formatSQLVal` (untuk preview SQL), gunakan literal ANSI `TIMESTAMP '2026-11-27 14:35:22'` / `TO_DATE(..., 'YYYY-MM-DD HH24:MI:SS')` bila tipe kolom diketahui waktu.
- **Test yang harus ditambah**:
  - `TestCoerceOracleBindValueTemporal` di `internal/driver/oracle/oracle_test.go`: menguji konversi string `"2026-11-27"`, `"2026-11-27 14:35:22"`, dan `"2026-11-27 14:35:22.123456 +07:00"` untuk `DATE`, `TIMESTAMP(6)`, dan `TIMESTAMP(6) WITH TIME ZONE`.
  - Unit test di `internal/driver/executor_test.go` untuk `normalizeScannedValue` dengan `colType = "TimeStampTZ_DTY"` dan `"TimeStampLTZ_DTY"`.
- **Kriteria selesai**:
  - [ ] Kolom `DATE` menampilkan dan mengedit jam-menit-detik utuh tanpa terpotong ke `00:00:00`.
  - [ ] Kolom `TIMESTAMP WITH [LOCAL] TIME ZONE` mempertahankan fraksi detik dan offset zona waktu.
  - [ ] `ApplyChanges` (`INSERT`, `UPDATE`, `DELETE` dengan PK waktu) sukses tanpa `ORA-01861`.

### OR-04 — Kolom biner (`BLOB`, `LONG RAW`, `RAW`, `BFILE`) dan `CLOB`/`BLOB IS JSON` rusak saat dibaca (`string(b)` / `{}`) dan gagal `ORA-01465` saat `ApplyChanges`

- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - `internal/driver/executor.go:163-166` (`normalizeScannedValue`)
  - `internal/driver/oracle/oracle.go:800-815, 864-965` (`formatSQLVal`, `ApplyChanges`)
- **Masalah**:
  1. Di `executor.go:163` (lihat plan_shared.md), konversi `[]byte` ke hex `"0x..."` hanya memeriksa `"blob"`, `"long raw"`, `"raw"`, `"bfile"`, dll. Padahal `go-ora` mengembalikan `ColumnTypeDatabaseTypeName()` berupa `"LongRaw"` (tanpa spasi, dipakai untuk `BLOB` inline maupun `LONG RAW`), `"LongVarRaw"`, `"VarRaw"`, `"OCIBlobLocator"`, dan `"OCIFileLocator"`. Akibatnya `[]byte` biner dari `BLOB` dan `LONG RAW` jatuh ke `return string(v)` — byte non-UTF8 rusak menjadi karakter pengganti `\uFFFD` saat diserialisasi ke JSON Wails!
  2. Bila kolom adalah `CLOB CHECK (c IS JSON)` atau `BLOB CHECK (b IS JSON)` (`col.IsJson == true` di `go-ora/v2/command.go:250, 255`), `go-ora` mengembalikan struct `go_ora.Lob` (semua field unexported di `lob.go:31-46`), bukan `string`/`[]byte`. `normalizeScannedValue` jatuh ke `default: return val`, sehingga JSON hasil query ke frontend hanya berupa objek kosong `{}`! Hal serupa terjadi pada `go_ora.BFile` yang menjadi `{"Valid":true}`.
  3. Saat user mengedit kolom `RAW`/`BLOB` (atau mengedit kolom lain pada tabel dengan PK `RAW(16) DEFAULT SYS_GUID()`), frontend mengirim string `"0x..."`. `ApplyChanges` mengikatnya sebagai `string` (`NCHAR`), sehingga Oracle mencoba `HEXTORAW('0x...')` (awalan `0x` tidak valid di Oracle) dan gagal **`ORA-01465: invalid hex number`** (atau `ORA-01460` untuk `BLOB`).
- **Dampak**: Data `BLOB`, `LONG RAW`, dan `CLOB IS JSON` tampil korup atau `{}` kosong; baris pada tabel ber-PK `RAW(16)` (`SYS_GUID()`, pola standar UUID di Oracle) sama sekali tidak bisa di-update atau di-delete dari DataGrid!
- **Cara reproduksi**:
  1. `CREATE TABLE t_raw (id RAW(16) DEFAULT SYS_GUID() PRIMARY KEY, payload BLOB, doc CLOB CHECK (doc IS JSON));`
  2. `INSERT INTO t_raw (payload, doc) VALUES (HEXTORAW('89504E470D0A1A0A'), '{"a":1}'); COMMIT;`
  3. Buka `t_raw` di DataGrid: `payload` tampil sebagai teks rusak (bukan `0x89504e470d0a1a0a`), `doc` tampil sebagai `{}`.
  4. Ubah kolom apa saja lalu klik **Save Changes** → gagal `ORA-01465: invalid hex number` karena `WHERE "ID" = :2` mengirim `'0x...'` sebagai `VARCHAR2`.
- **Langkah perbaikan**:
  1. Di `internal/driver/executor.go:163` (`normalizeScannedValue`, lihat plan_shared.md):
     - Tambahkan `"longraw"`, `"longvarraw"`, `"varraw"`, `"ocibloblocator"`, `"ocifilelocator"` ke daftar tipe biner `[]byte` agar diformat `"0x" + hex.EncodeToString(v)`.
     - Untuk nilai custom driver Oracle (bisa lewat type assertion interface/helper atau di `oracle.go` wrapper sebelum/sesudah scan, atau dengan mengeset opsi URL `LOB FETCH=INLINE` dan membaca `go_ora.Lob` via method publik `lob.Data`? Catatan: field `Lob` di `go-ora` v2.9.0 privat, tetapi `*go_ora.Lob` atau `sql.RawBytes`/`string` di `go_ora/value_setter.go:254-262` mengisi `string` atau `[]byte` bila di-scan ke `*string` / `*[]byte`! Jadi di `executor.go:468-476`, bila `colType` adalah `"OCIClobLocator"` scan ke `*sql.NullString`, dan bila `"OCIBlobLocator"` scan ke `*[]byte`!).
  2. Di `internal/driver/oracle/oracle.go` (`coerceOracleBindValue` pada `ApplyChanges`):
     - Bila `oracleDataType` adalah `RAW` atau `LONG RAW` dan nilai string diawali `"0x"`/`"0X"` (atau hex murni), decode dengan `hex.DecodeString` menjadi `[]byte`.
     - Bila `oracleDataType` adalah `BLOB`, decode hex menjadi `go_ora.Blob{Data: decodedBytes}`.
     - Bila `oracleDataType` adalah `CLOB`/`NCLOB` dan panjang string > 32767 byte, bungkus menjadi `go_ora.Clob{String: s, Valid: true}` (untuk `NCLOB` set `NClob`).
  3. Di `formatSQLVal` (`oracle.go:800`), bila string berawalan `"0x"` untuk kolom `RAW`/`BLOB`, cetak `HEXTORAW('...')` pada preview SQL.
- **Test yang harus ditambah**:
  - `TestCoerceOracleBindValueBinaryAndLob` di `oracle_test.go`: menguji `"0xDEADBEEF"` pada kolom `RAW` → `[]byte{0xde, 0xad, 0xbe, 0xef}`, pada `BLOB` → `go_ora.Blob`, dan string 40 KB pada `CLOB` → `go_ora.Clob`.
  - Unit test di `executor_test.go` memastikan `[]byte{0x89, 0x50}` dengan `colType = "LongRaw"` menghasilkan `"0x8950"`.
- **Kriteria selesai**:
  - [ ] Kolom `BLOB` dan `LONG RAW` tampil sebagai hex `0x...`, bukan string UTF-8 rusak.
  - [ ] Kolom `CLOB IS JSON` dan `BLOB IS JSON` terbaca penuh (bukan `{}`).
  - [ ] `UPDATE` dan `DELETE` pada tabel ber-PK `RAW(16)` (`SYS_GUID()`) berhasil tanpa `ORA-01465`.

### OR-05 — SQL Injection identifier `"` di frontend (`CreateTableModal` & `DatabaseExplorer`)

- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - `frontend/src/components/modals/CreateTableModal.tsx:1232-1287` (`generateAlterSql` cabang `isOracle`), `1738-1802` (`generateCreateSql` cabang `isOracle`)
  - `frontend/src/components/layout/DatabaseExplorer.tsx:1913, 1997, 2090, 2267, 2392, 2488, 3031, 3089` (aksi DDL konteks tabel/view/trigger/index/skema)
- **Masalah**: Helper `quoteSqlIdentifier('oracle', name)` sudah tersedia di `frontend/src/utils/sqlIdentifier.ts:15-17` (menggandakan `"` menjadi `""`), tetapi `CreateTableModal.tsx` dan `DatabaseExplorer.tsx` merangkai identifier secara mentah memakai template literal `"${name}"`:
  ```ts
  // CreateTableModal.tsx:1739
  const tblRef = schemaName ? `"${schemaName}"."${cleanTableName}"` : `"${cleanTableName}"`;
  // DatabaseExplorer.tsx:2267
  query = `DROP TABLE "${schemaName}"."${tableName}" CASCADE CONSTRAINTS`;
  ```
  Jika koneksi diarahkan ke skema Oracle yang tidak tepercaya dan berisi objek bernama `T" CASCADE CONSTRAINTS; GRANT DBA TO PUBLIC; --`, membuka menu klik kanan atau designer lalu mengeksekusi aksi akan menyuntikkan perintah SQL arbitrer dengan hak akses user yang sedang login.
- **Dampak**: Eksekusi SQL arbitrer (privilege escalation / penghapusan data) saat user berinteraksi dengan objek bernama jahat di skema bersama/eksternal, atau syntax error `ORA-00972`/`ORA-01741` bila identifier mengandung `"`.
- **Cara reproduksi**:
  1. Buat tabel dengan quoted identifier sah di Oracle: `CREATE TABLE "A""B" (id NUMBER);`
  2. Klik kanan tabel `A"B` di `DatabaseExplorer` → pilih **Truncate Table** atau **Drop Table**, atau buka di `CreateTableModal`.
  3. SQL yang dihasilkan menjadi `DROP TABLE "HR"."A"B" CASCADE CONSTRAINTS` (rusak / dapat disuntik SQL setelah `"` penutup).
- **Langkah perbaikan**:
  1. Di `frontend/src/components/modals/CreateTableModal.tsx`, buat helper lokal `const qIdent = (id: string) => quoteSqlIdentifier(driver, id);` dan ganti seluruh interpolasi `"${schemaName}"`, `"${cleanTableName}"`, `"${col.name}"`, `"${fk.constraintName}"`, `"${fk.refTable}"`, `"${idx.name}"` pada cabang `isOracle` (baris 1232–1287 dan 1738–1802) dengan `qIdent(...)`. Escape juga literal komentar kolom (`col.comment.replace(/'/g, "''")`, sudah ada untuk `'`, pastikan target kolom memakai `qIdent`).
  2. Di `frontend/src/components/layout/DatabaseExplorer.tsx`, ganti semua interpolasi manual `"${...}"` pada cabang `oracle` (baris 1913, 1997, 2090, 2267, 2392, 2488, 3031, 3089) menggunakan `quoteIdentifier(driver, ...)` / `qualifyTable(driver, schemaName, tableName)` dari `utils/sqlIdentifier.ts`.
- **Test yang harus ditambah**:
  - Unit test frontend `sqlIdentifier.test.ts` (atau test generator DDL): tabel bernama `A"B` dan kolom `C"D` menghasilkan `"A""B"` dan `"C""D"` tanpa tanda kutip bocor.
- **Kriteria selesai**:
  - [ ] Tidak ada lagi interpolasi `"${...}"` mentah untuk identifier SQL pada cabang `oracle` di `CreateTableModal.tsx` maupun `DatabaseExplorer.tsx`.

### OR-06 — Transaksi manual rusak oleh implicit commit DDL Oracle, `COMMIT`/`ROLLBACK` manual di editor, dan hilangnya `CURRENT_SCHEMA`

- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - `internal/services/query_service.go:148-211` (`ExecuteQuery`, cabang `activeTxSession != nil`)
  - `internal/driver/oracle/oracle.go:731-733` (`BeginTabTx`)
- **Masalah**: Penanganan transaksi manual di `query_service.go` (lihat plan_shared.md) memiliki tiga cacat serius untuk Oracle:
  1. **Implicit commit DDL tidak terdeteksi**: Di Oracle Database, **setiap perintah DDL** (`CREATE`, `ALTER` selain `ALTER SESSION`/`ALTER SYSTEM`, `DROP`, `TRUNCATE`, `RENAME`, `GRANT`, `REVOKE`, `AUDIT`, `COMMENT`) secara otomatis melakukan `COMMIT` implisit sebelum dan sesudah dieksekusi di server! Namun `query_service.go:189` hanya mengecek `if isMySQLFamily && kind == driver.StmtImplicitCommit`. Pada Oracle, indikator UI tetap menampilkan "Transaction Open (Uncommitted)" sehingga user mengira ia masih bisa menekan **Rollback**, padahal seluruh `INSERT`/`UPDATE`/`DELETE` sebelumnya **sudah ter-commit permanen**!
  2. **`COMMIT` / `ROLLBACK` manual di editor merusak state `go-ora`**: Pemblokiran statement transaksi manual di `query_service.go:149` hanya berlaku untuk `isMySQLFamily`. Bila user mengetik `COMMIT;` di `SqlWorksheet` saat transaksi manual aktif, transaksi di server selesai tetapi `activeTxSession` tidak dibersihkan dan koneksi `go-ora` tetap memiliki `conn.autoCommit = false` (`go-ora/v2/transaction.go:13-33`).
  3. **`CURRENT_SCHEMA` diabaikan di dalam transaksi manual**: Di `query_service.go:166-171`, pengaturan skema aktif di dalam `activeTxSession.Tx` hanya dilakukan untuk `driverName == "postgres"`. Untuk `oracle`, dropdown skema diabaikan selama transaksi manual aktif, sehingga query menembak skema default login (bukan skema yang dipilih user di tab)! Berbeda dari DDL objek, `ALTER SESSION SET CURRENT_SCHEMA = "..."` di Oracle **tidak** melakukan implicit commit, sehingga aman dijalankan di dalam transaksi.
- **Dampak**: Kehilangan kontrol transaksi (data tidak sengaja ter-commit permanen oleh `TRUNCATE`/`CREATE`/`COMMENT` padahal UI menjanjikan bisa di-rollback) dan query di dalam transaksi manual salah menyasar tabel di skema lain!
- **Cara reproduksi**:
  1. Klik **Begin Transaction** di `SqlWorksheet` Oracle.
  2. Jalankan `DELETE FROM pegawai WHERE id = 10;` lalu jalankan `COMMENT ON TABLE pegawai IS 'test';` (atau `CREATE TABLE tmp_x (a NUMBER);`).
  3. Klik tombol **Rollback** di toolbar → UI melaporkan Rollback sukses, tetapi baris `id = 10` sudah hilang permanen karena `COMMENT`/`CREATE` telah meng-commit transaksi di Oracle!
- **Langkah perbaikan**:
  1. Di `internal/driver/splitter.go` (`ClassifyStatementForDialect`, lihat plan_shared.md), pastikan klasifikasi dialek `"oracle"` menandai semua DDL Oracle (`CREATE`, `DROP`, `TRUNCATE`, `RENAME`, `GRANT`, `REVOKE`, `COMMENT`, `FLASHBACK`, `PURGE`, serta `ALTER` kecuali `ALTER SESSION` dan `ALTER SYSTEM`) sebagai `StmtImplicitCommit`, dan menandai `COMMIT`, `ROLLBACK` (tanpa `TO SAVEPOINT`), `SET TRANSACTION` sebagai kontrol transaksi.
  2. Di `internal/services/query_service.go:149, 189` (lihat plan_shared.md), perluas penanganan `isMySQLFamily` menjadi `hasDDLImplicitCommit := isMySQLFamily || driverName == "oracle"`:
     - Bila user mengetik `COMMIT`/`ROLLBACK` langsung di editor saat `activeTxSession != nil`, sinkronkan (panggil `CommitTx`/`RollbackTx` via sesi tab agar `activeTxSession` ditutup dengan bersih dan `conn.autoCommit` kembali `true`), atau arahkan ke alur yang sama.
     - Bila statement berjenis `StmtImplicitCommit` dijalankan saat transaksi manual aktif, beri peringatan/konfirmasi jelas atau tutup `activeTxSession` via `Commit()` dan beri notifikasi di hasil eksekusi bahwa Oracle telah melakukan implicit commit karena DDL.
  3. Di `internal/services/query_service.go:166-171`, tambahkan cabang `else if driverName == "oracle" && strings.TrimSpace(req.Schema) != ""` yang menjalankan `ALTER SESSION SET CURRENT_SCHEMA = "<escaped_schema>"` pada `activeTxSession.Tx` bila skema berubah.
- **Test yang harus ditambah**:
  - `TestClassifyStatementOracleImplicitCommit` di `splitter_test.go`: `CREATE TABLE`, `COMMENT ON TABLE`, `ALTER TABLE` → `StmtImplicitCommit`; `ALTER SESSION SET CURRENT_SCHEMA = "HR"` → bukan `StmtImplicitCommit`; `ROLLBACK TO SAVEPOINT sp1` → bukan full rollback.
- **Kriteria selesai**:
  - [ ] Menjalankan DDL di tengah transaksi manual Oracle memperbarui state transaksi (tidak membiarkan UI berbohong bahwa data belum ter-commit).
  - [ ] `ALTER SESSION SET CURRENT_SCHEMA` bekerja konsisten di dalam maupun di luar transaksi manual tanpa memicu commit.

### OR-07 — Backup & Restore native SQL korup/gagal: tanpa snapshot & `ORDER BY`, gagal `ORA-32795` (`IDENTITY`), `ORA-01861`/`ORA-01465`, dan mewajibkan `sqlplus` palsu

- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - `internal/services/schema_backup_service.go:1040-1047` (`BackupDatabase`), `1495-1501` (`RestoreDatabase`)
  - `internal/services/backup_tools.go:77-78, 434-452, 640-668, 732-741, 856-985, 1081-1113` (`backupDatabaseNativeSQL`, `restoreDatabaseNativeSQL`, `formatSQLValue`)
  - `internal/driver/oracle/oracle.go:130-137` (`ListObjects`, filter `:1 IS NULL`)
- **Masalah**: Mekanisme Backup & Restore untuk Oracle (lihat plan_shared.md untuk arsitektur engine backup native) rusak dari hulu ke hilir:
  1. **Mewajibkan binary `sqlplus` yang tidak pernah dipakai**: `schema_backup_service.go:1041` dan `:1496` memanggil `resolveBackupBinaryPath("oracle", "backup", ...)` yang menuntut adanya binary `sqlplus`, padahal baris 1045 dan 1499 langsung memanggil `backupDatabaseNativeSQL` / `restoreDatabaseNativeSQL` murni di Go tanpa menjalankan `sqlplus` sama sekali! Lebih buruk lagi, tombol "Download Tools" (`backup_tools.go:434-452`) membuat skrip shell palsu `echo 'Oracle SQL*Plus Wrapper'` yang tidak fungsional.
  2. **Duplikasi & kehilangan baris saat backup**: `backupDatabaseNativeSQL` (`backup_tools.go:732-741`) membaca tabel per batch 500 baris memakai `SELECT * FROM tbl OFFSET N ROWS FETCH NEXT 500 ROWS ONLY` **tanpa `ORDER BY` dan tanpa `SET TRANSACTION READ ONLY`** (serta gagal total di Oracle 11g). Di Oracle, urutan scan blok heap tanpa `ORDER BY` tidak deterministik dan pembacaan lintas query memiliki SCN berbeda, sehingga baris mudah terduplikasi atau terlewat!
  3. **Tanggal & biner ditulis sebagai literal rusak**: `backupDatabaseNativeSQL` mengambil baris lewat `drv.Execute`, yang sudah mengubah `time.Time` menjadi `string` ISO `"2026-11-27 14:35:22"` dan `[]byte` menjadi `"0xdeadbeef"`. Saat masuk ke `formatSQLValue` (`backup_tools.go:1081-1113`), cabang `case time.Time:` dan `case []byte:` **tidak pernah tercapai**! File `.sql` hasil backup berisi `'2026-11-27 14:35:22'` (gagal `ORA-01861` saat restore) dan `'0xdeadbeef'` (gagal `ORA-01465` saat restore).
  4. **Tidak ada `DROP TABLE` dan gagal `ORA-32795` pada kolom `IDENTITY`**: Di `backup_tools.go:658-668`, tidak ada `case "oracle":` untuk menghapus tabel lama sebelum `CREATE TABLE`. Selain itu tabel dengan `GENERATED ALWAYS AS IDENTITY` menolak `INSERT` nilai eksplisit saat restore dengan **`ORA-32795: cannot insert into a generated always identity column`**, dan sequence identity tidak disinkronkan ulang (`MODIFY (... GENERATED ... START WITH LIMIT VALUE)`).
  5. **Quirk `'' IS NULL` pada `ListObjects`**: Bila `targetSchema` kosong dan `currentSchema` gagal sehingga mengembalikan `""`, query `WHERE (:1 IS NULL OR OWNER = :2)` di `oracle.go:132` mengevaluasi `'' IS NULL` menjadi **`TRUE`** di Oracle, sehingga backup men-dump **seluruh tabel semua skema termasuk `SYS` dan `SYSTEM`**!
- **Dampak**: Backup menghasilkan file `.sql` yang tidak konsisten dan **pasti gagal saat di-restore** bila tabel memiliki tanggal, kolom biner, atau `IDENTITY`. User juga terblokir pesan palsu "sqlplus not found".
- **Cara reproduksi**:
  1. Buat tabel `CREATE TABLE t_bak (id NUMBER GENERATED ALWAYS AS IDENTITY PRIMARY KEY, dt DATE, raw_id RAW(8));` dan isi 1 baris.
  2. Jalankan Backup Database untuk koneksi Oracle: pertama ditolak karena `sqlplus` tidak ditemukan; sesudah dilewati, hasil `.sql` menulis `INSERT INTO "HR"."T_BAK" ("ID", "DT", "RAW_ID") VALUES ('1', '2026-11-27 10:00:00', '0x0102030405060708');`.
  3. Jalankan Restore menggunakan file `.sql` tersebut → gagal beruntun: `ORA-00955` (tabel sudah ada), `ORA-32795` (identity always), `ORA-01861` (format date), `ORA-01465` (hex `0x`).
- **Langkah perbaikan**:
  1. Di `internal/services/schema_backup_service.go:1040-1047, 1495-1501`, hapus pemeriksaan `resolveBackupBinaryPath("oracle", ...)` karena backup/restore Oracle menggunakan engine Go native (lihat juga OR-29).
  2. Di `internal/driver/oracle/oracle.go:130`, tolak `ListObjects` dengan error eksplisit bila `schema == ""` sesudah memanggil `currentSchema`, jangan pernah mengirim `""` ke predikat `:1 IS NULL`.
  3. Di `internal/services/backup_tools.go` (lihat plan_shared.md):
     - Gunakan satu koneksi bertransaksi `SET TRANSACTION READ ONLY` (`StreamQuery` sekali jalan per tabel, bukan loop `OFFSET/FETCH`) sehingga seluruh tabel dibaca pada satu SCN konsisten dan kompatibel dengan Oracle 11g+.
     - Di awal file dump Oracle, tulis header sesi:
       ```sql
       ALTER SESSION SET NLS_DATE_FORMAT = 'YYYY-MM-DD HH24:MI:SS';
       ALTER SESSION SET NLS_TIMESTAMP_FORMAT = 'YYYY-MM-DD HH24:MI:SS.FF9';
       ALTER SESSION SET NLS_TIMESTAMP_TZ_FORMAT = 'YYYY-MM-DD HH24:MI:SS.FF9 TZH:TZM';
       ```
     - Format kolom biner Oracle (`RAW`/`BLOB`) sebagai `HEXTORAW('<hex_tanpa_0x>')` (pecah dengan `DBMS_LOB.APPEND` bila > 2000 byte untuk `BLOB`).
     - Untuk `DROP TABLE` cabang `"oracle"`, tulis blok PL/SQL idempoten:
       ```sql
       BEGIN EXECUTE IMMEDIATE 'DROP TABLE "SCHEMA"."TBL" CASCADE CONSTRAINTS PURGE'; EXCEPTION WHEN OTHERS THEN IF SQLCODE != -942 THEN RAISE; END IF; END;
       /
       ```
     - Urutkan pembuatan tabel berdasarkan dependensi FK (atau tambahkan `ALTER TABLE ... ADD CONSTRAINT ... FOREIGN KEY` sesudah semua data di-insert).
     - Untuk kolom `GENERATED ALWAYS AS IDENTITY`, ubah sementara definisi saat restore menjadi `GENERATED BY DEFAULT AS IDENTITY`, lakukan `INSERT`, lalu jalankan `ALTER TABLE "S"."T" MODIFY ("COL" GENERATED ALWAYS AS IDENTITY (START WITH LIMIT VALUE));` agar sequence melompat ke nilai maksimum + 1 dan kembali ke mode `ALWAYS`.
- **Test yang harus ditambah**:
  - Unit test generator dump Oracle di `internal/services/backup_tools_test.go`: memverifikasi header `NLS_*`, blok `DROP TABLE` `-942`, konversi `"0x0102"` → `HEXTORAW('0102')`, dan penanganan kolom `IDENTITY`.
- **Kriteria selesai**:
  - [ ] Backup & Restore Oracle berjalan tanpa membutuhkan instalasi `sqlplus`.
  - [ ] Tabel dengan `GENERATED ALWAYS AS IDENTITY`, `DATE`, `TIMESTAMP WITH TIME ZONE`, `RAW`, dan relasi FK berhasil di-backup dan di-restore utuh (round-trip identik).

### OR-08 — SSH Tunnel gagal saat port kosong atau memakai URL `oracle://`; opsi SSL diabaikan untuk input URL

- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**:
  - `internal/manager/session_manager.go:671-678` (`createDriver` `case "oracle"`)
  - `internal/manager/session_manager.go:708-746` (`resolveSSHRemoteTarget`)
- **Masalah**:
  1. Di `resolveSSHRemoteTarget` (`session_manager.go:720-733`), switch penentuan port default untuk URL ber-skema hanya menangani `"postgres"`, `"postgresql"`, `"sqlserver"`, `"clickhouse"`, dan `"http"`/`"https"` — **tidak ada `case "oracle": port = 1521`**. Begitu pula saat user mengisi form biasa lewat SSH Tunnel dan mengosongkan input port (`cfg.Port == 0`), `resolveSSHRemoteTarget` mengembalikan `port = 0` sehingga dial SSH ke `remoteHost:0` selalu gagal! (Padahal tanpa SSH tunnel, baris 682 memberi fallback `port = 1521`).
  2. Di baris 671–678, bila `cfg.Host` diawali `oracle://` dan memakai SSH tunnel, URL ditulis ulang oleh `rewriteURLHostPort` lalu langsung dipakai `return oracle.Open(dsn)` **tanpa menerapkan opsi `SSL` dan `WALLET`** dari baris 689–698!
- **Dampak**: Koneksi Oracle melalui SSH Tunnel gagal tersambung bila user membiarkan port default kosong atau memakai connection URL `oracle://user:pass@host/ORCL`.
- **Cara reproduksi**:
  1. Buat koneksi Oracle dengan SSH Tunnel aktif, isi Host `10.0.0.5`, kosongkan Port (mengandalkan placeholder `1521`), atau masukkan URL `oracle://hr:secret@10.0.0.5/FREEPDB1`.
  2. Klik **Test Connection** → gagal `missing remote target host or port for SSH tunnel`.
- **Langkah perbaikan**:
  1. Di `internal/manager/session_manager.go:708-746` (`resolveSSHRemoteTarget`, lihat plan_shared.md):
     - Tambahkan `case "oracle": port = 1521` pada switch `strings.ToLower(parsed.Scheme)`.
     - Pada bagian non-URL (baris 740), bila `port <= 0` dan `strings.EqualFold(cfg.Driver, "oracle")`, set `port = 1521`.
  2. Di `session_manager.go:671-678`, bila input berupa URL `oracle://...`, parse `url.Parse(dsn)` dan suntikkan query parameter `SSL` / `WALLET` dari konfigurasi `cfg` apabila belum ada di query string URL tersebut.
- **Test yang harus ditambah**:
  - `TestResolveSSHRemoteTargetOracle` di `internal/manager/session_manager_test.go`: menguji `oracle://u:p@db.internal/FREEPDB1` → `("db.internal", 1521)` dan `ConnectionConfig{Driver: "oracle", Host: "db.internal", Port: 0}` → `("db.internal", 1521)`.
- **Kriteria selesai**:
  - [ ] SSH Tunnel Oracle berfungsi baik dengan port kosong maupun URL `oracle://` tanpa port eksplisit.

### OR-09 — Pool maksimal 4 koneksi + koneksi tab ter-pin menyebabkan aplikasi macet; `CancelExecution` gagal untuk non-DBA, `SYSDBA`, dan Oracle < 18c

- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**:
  - `internal/driver/oracle/oracle.go:33-50` (`Open`, `SetMaxOpenConns(4)` + `NewTabSessionManager`)
  - `internal/driver/oracle/oracle.go:673-688` (`Execute`, `SYS_CONTEXT('USERENV', 'AUDSID')`)
  - `internal/driver/oracle/oracle.go:712-729` (`TrackExecution`, `CancelExecution`)
- **Masalah**:
  1. **Deadlock / Starvation Pool**: `Open()` membatasi `db.SetMaxOpenConns(4)` dan memakai pool `db` yang **sama** untuk `TabSessionManager` (`oracle.go:50`). Setiap tab SQL yang pernah menjalankan query mem-pin 1 `*sql.Conn` secara permanen sampai tab ditutup (`Execute` baris 656). Begitu user membuka 4 tab SQL, keempat koneksi di pool habis ter-pin! Akibatnya `DatabaseExplorer`, `GetTableStructure`, `ActivityMonitor`, dan bahkan `CancelExecution` sendiri (`o.db.QueryRowContext` di baris 721!) **menggantung selamanya menunggu koneksi ke-5 yang tidak akan pernah tersedia**!
  2. **`CancelExecution` gagal untuk hampir semua skenario nyata**:
     - Memakai `SYS_CONTEXT('USERENV', 'AUDSID')`: untuk semua koneksi dengan role `SYSDBA` (atau `SYS`), Oracle mengisi `AUDSID = 0` untuk seluruh sesi `SYS`, sehingga `WHERE AUDSID = :1 AND ROWNUM = 1` memilih sesi `SYS` secara acak!
     - Mengakses `V$SESSION` dan menjalankan `ALTER SYSTEM CANCEL SQL`: user aplikasi standar di Oracle **tidak memiliki** privilege `SELECT_CATALOG_ROLE` maupun `ALTER SYSTEM` (`ORA-00942` / `ORA-01031`).
     - Sintaks `ALTER SYSTEM CANCEL SQL` baru diperkenalkan di Oracle 18c; pada Oracle 11g dan 12c gagal `ORA-00900`.
     - Padahal `query_service.go` sudah menyimpan `context.CancelFunc` per `tabID` (`QueryService.CancelQuery`) yang membatalkan `ctx` eksekusi! Saat `ctx` dibatalkan, `go-ora` `StartContext` (`network/session.go:195-230`) secara native mengirim paket TNS Out-of-Band/In-Band Break (`session.BreakConnection()`) pada koneksi yang sedang berjalan — bekerja untuk **semua user biasa tanpa privilege DBA** dan di semua versi Oracle (11g–23ai) tanpa memutus soket TCP!
     - `TrackExecution` (`oracle.go:712-714`) hanya mengembalikan `func() {}` kosong, sehingga pembatalan query di dalam transaksi manual tidak tercatat di driver.
- **Dampak**: Membuka >= 4 tab SQL membuat seluruh UI DHub membeku (explorer berputar tanpa henti, tombol Stop tidak merespons). Untuk user non-DBA, `CancelExecution` di sisi driver selalu gagal `ORA-00942`/`ORA-01031`.
- **Cara reproduksi**:
  1. Buka 4 tab `SqlWorksheet` pada koneksi Oracle, jalankan `SELECT 1 FROM dual` di masing-masing tab.
  2. Klik ekspansi folder tabel di `DatabaseExplorer` atau buka tab ke-5 dan jalankan query → aplikasi macet total hingga timeout.
- **Langkah perbaikan**:
  1. Pisahkan pool menjadi dua atau naikkan kapasitas seperti pola perbaikan pool tab:
     - Pool metadata/umum `o.db` (`SetMaxOpenConns(10)`, `SetMaxIdleConns(4)`) khusus untuk metadata, `ListObjects`, `StreamQuery` tanpa tab, dan kontrol admin.
     - Atau batasi jumlah koneksi tab yang di-pin aktif / naikkan `SetMaxOpenConns(16)` dan tambahkan idle eviction untuk koneksi tab yang tidak memiliki transaksi terbuka (koordinasi dengan `tab_session.go`, lihat plan_shared.md).
  2. Ganti pelacakan sesi dari `AUDSID` ke `SID` + `SERIAL#` yang unik di semua mode login:
     - Ambil `SYS_CONTEXT('USERENV', 'SID')` (selalu unik per sesi termasuk `SYSDBA`); bila tersedia akses `V$MYSTAT`/`V$SESSION`, simpan pasangan `(sid, serial)`.
  3. Implementasikan `TrackExecution(tabID string, cancel context.CancelFunc) func()` secara nyata di `OracleDriver` dengan menyimpan `cancel` ke dalam `o.activeExecs map[string]context.CancelFunc` (dilindungi `o.mu`).
  4. Di `CancelExecution(ctx, tabID)`:
     - Pertama panggil `cancel()` dari `o.activeExecs[tabID]` sehingga `go-ora` mengirim `session.BreakConnection()` (`ORA-01013: user requested cancel of current operation`) langsung pada koneksi query — bekerja untuk user biasa maupun di dalam transaksi manual tanpa mematikan sesi!
     - Jadikan `ALTER SYSTEM CANCEL SQL '<sid>, <serial#>'` hanya sebagai fallback opsional bila koneksi break belum kembali dalam 2 detik dan `o.serverMajor >= 18`.
- **Test yang harus ditambah**:
  - `TestTrackAndCancelExecution` di `oracle_test.go`: memverifikasi `TrackExecution` mendaftarkan fungsi `cancel`, `CancelExecution` memicunya tepat satu kali, dan cleanup menghapus entry dari `activeExecs`.
- **Kriteria selesai**:
  - [ ] Membuka >= 6 tab SQL aktif tidak lagi memblokir `DatabaseExplorer` atau `CancelExecution`.
  - [ ] Pembatalan query (`SELECT` lambat / `DBMS_LOCK.SLEEP`) bekerja untuk user biasa tanpa hak `ALTER SYSTEM` dan tidak merusak transaksi manual yang sedang terbuka.

### OR-10 — State sesi (`CURRENT_SCHEMA`, `NLS_*`, package state) bocor di pool karena `go-ora` `ResetSession` kosong

- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**:
  - `internal/driver/oracle/oracle.go:88-94` (`currentSchema`), `667-671` (`Execute`), `778-782` (`StreamQuery`)
  - `internal/driver/tab_session.go:52-60, 124-127` (`Acquire`, `CloseSession`)
- **Masalah**: Di `go-ora/v2/connection.go:1353-1358`, method `ResetSession(ctx)` tidak melakukan apa-apa selain `if conn.bad { return driver.ErrBadConn }; return nil`. Akibatnya:
  1. Saat `Execute` tanpa `TabID` (mis. operasi dari service, export, diff) atau `StreamQuery` menjalankan `ALTER SESSION SET CURRENT_SCHEMA = "OTHER_SCHEMA"` di atas koneksi pool `o.db` (`oracle.go:669, 780`), skema tersebut **tetap menempel** ketika koneksi dikembalikan ke pool!
  2. Ketika `currentSchema()` (`oracle.go:89`) berikutnya dipanggil untuk mencari skema default user (`SELECT SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA') FROM DUAL`), ia bisa mendapatkan koneksi kotor tadi dan mengembalikan `"OTHER_SCHEMA"`, bukan skema milik user login!
  3. Ketika tab ditutup (`CloseSession` di `tab_session.go:124`), `*sql.Conn` milik tab yang sudah diubah `CURRENT_SCHEMA`, `NLS_DATE_FORMAT`, atau variabel global package-nya dikembalikan begitu saja ke pool bersama (lihat plan_shared.md).
- **Dampak**: Query tanpa pilihan skema eksplisit, `ListObjects`, atau ekspor data tiba-tiba membaca/mengubah tabel di skema lain yang pernah dibuka sebelumnya!
- **Cara reproduksi**:
  1. Jalankan `StreamQuery` (mis. Export tabel) pada skema `HR` menggunakan user `APP_USER`.
  2. Panggil `ListObjects` dengan `schema = ""` → `currentSchema()` mengambil koneksi pool yang masih ber-`CURRENT_SCHEMA = HR`, sehingga DHub mengira skema default `APP_USER` adalah `HR`.
- **Langkah perbaikan**:
  1. Di `internal/driver/oracle/oracle.go:88-94` (`currentSchema`), ganti `SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA')` menjadi `SYS_CONTEXT('USERENV', 'SESSION_USER')` (atau simpan `loginSchema` sekali saat `Open()`), karena `SESSION_USER` selalu mencerminkan skema asli user login dan tidak terpengaruh `ALTER SESSION SET CURRENT_SCHEMA`.
  2. Di `Execute` (jalur tanpa `TabID`, baris 660–671) dan `StreamQuery` (`oracle.go:771-785`), selalu gunakan `conn, err := o.db.Conn(ctx)` eksplisit; bila `req.Schema != ""` mengubah `CURRENT_SCHEMA`, kembalikan dengan `ALTER SESSION SET CURRENT_SCHEMA = "<loginSchema>"` sebelum `conn.Close()` (atau bila `req.Schema == ""`, pastikan `CURRENT_SCHEMA` disetel ke `loginSchema`).
  3. Saat sesi tab ditutup di `tab_session.go` (lihat plan_shared.md), buang koneksi fisik dengan mengembalikan `driver.ErrBadConn` via `conn.Raw(...)` (atau panggil `DBMS_SESSION.RESET_PACKAGE` + reset `CURRENT_SCHEMA`), sehingga variabel package dan `NLS_*` dari tab lama tidak mencemari pool.
- **Test yang harus ditambah**:
  - Unit/integration test memastikan setelah `StreamQuery` dengan `Schema: "OTHER"`, pemanggilan `Execute` berikutnya dengan `Schema: ""` tetap berjalan di `SESSION_USER` asli.
- **Kriteria selesai**:
  - [ ] `currentSchema()` selalu mengembalikan skema user login (`SESSION_USER`).
  - [ ] Koneksi yang dikembalikan ke pool tidak pernah menyisakan `CURRENT_SCHEMA` atau state package dari tab/operasi lain.

### OR-11 — Paging Oracle: halaman pertama tanpa `FETCH FIRST`/`ROWNUM`, gagal `ORA-00933` di Oracle 11g, dan melewati CTE `WITH`

- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**:
  - `internal/driver/executor.go:31-68` (`wrapSelectForPaging`)
  - `frontend/src/App.tsx:802-805` (pembangunan query klik tabel di `DatabaseExplorer`)
  - `internal/driver/oracle/oracle.go:106, 287` (`ServerInfo`, komentar eksplisit kompatibilitas Oracle 11g+)
- **Masalah**:
  1. **Halaman pertama mentransfer seluruh isi tabel**: Di `executor.go:53` (lihat plan_shared.md), bila `offset <= 0` (halaman 1 di `SqlWorksheet`), `wrapSelectForPaging` langsung mengembalikan `sqlText` mentah untuk Oracle tanpa `FETCH FIRST N ROWS ONLY` atau `ROWNUM`! Jika user menjalankan `SELECT * FROM transaksi_100_juta_baris`, seluruh 100 juta baris ditarik dari jaringan Oracle hingga kehabisan memori atau timeout!
  2. **Query `WITH ... SELECT` dilewati sama sekali**: Baris 43 hanya mengecek `strings.HasPrefix(upper, "SELECT")`, sehingga query dengan CTE `WITH cte AS (...) SELECT * FROM cte` tidak pernah dipaging.
  3. **Gagal total di Oracle 11g (`ORA-00933`)**: `oracle.go:287` secara eksplisit mengklaim mendukung Oracle 11g (`11g-compatible`), tetapi `App.tsx:804` (`SELECT * FROM ... OFFSET 0 ROWS FETCH NEXT 500 ROWS ONLY`) dan `executor.go:66` menulis klausa ANSI `OFFSET ... FETCH NEXT` yang baru ada sejak **Oracle 12c Release 1 (12.1)**! Di Oracle 11g, mengklik tabel apa saja di `DatabaseExplorer` langsung gagal **`ORA-00933: SQL command not properly ended`**.
- **Dampak**: Klik tabel di Oracle 11g selalu error `ORA-00933`; menjalankan `SELECT * FROM big_table` di halaman pertama pada versi Oracle mana pun menarik seluruh tabel sampai OOM/hang.
- **Cara reproduksi**:
  1. Pada Oracle 19c/23ai, jalankan `SELECT * FROM all_objects` di `SqlWorksheet` dengan `PageSize = 100`, `Offset = 0`: driver mengeksekusi query penuh tanpa `FETCH FIRST 101 ROWS ONLY`, lalu memotong di memori Go.
  2. Pada Oracle 11g XE/EE, klik tabel di `DatabaseExplorer` → gagal `ORA-00933` karena `OFFSET 0 ROWS FETCH NEXT 500 ROWS ONLY`.
- **Langkah perbaikan**:
  1. Simpan `serverMajor int` pada `OracleDriver` saat `Open()` / `ServerInfo()` (parse angka utama dari `PRODUCT_COMPONENT_VERSION`, mis. `11`, `12`, `19`, `23`).
  2. Di `internal/driver/executor.go:31-68` (`wrapSelectForPaging`, lihat plan_shared.md):
     - Dukung query berawalan `WITH` selain `SELECT`.
     - Terapkan pembatasan baris juga saat `offset <= 0` (halaman pertama, ambil `pageSize + 1` baris untuk mendeteksi `HasMore`).
     - Sediakan opsi paging kompatibel Oracle 11g (`oracle_legacy` atau wrapper `ROWNUM` universal yang bekerja identik di Oracle 9i s/d 23ai tanpa bergantung versi!):
       ```sql
       SELECT * FROM (
         SELECT dhub_inner.*, ROWNUM AS "DHUB_RN__"
         FROM (<original_query>) dhub_inner
         WHERE ROWNUM <= <offset + limit>
       ) WHERE "DHUB_RN__" > <offset>
       ```
       (Sembunyikan kolom internal `"DHUB_RN__"` saat membentuk `QueryResult`, atau gunakan `OFFSET ... FETCH NEXT` untuk `serverMajor >= 12` dan wrapper `ROWNUM` untuk `serverMajor < 12`).
  3. Di `frontend/src/App.tsx:802-805`, jangan menanamkan `OFFSET 0 ROWS FETCH NEXT ...` bila versi server < 12 (atau biarkan `SELECT * FROM "SCHEMA"."TBL"` dengan `pageSize` di `QueryRequest` agar backend yang membungkus sesuai versi server!).
- **Test yang harus ditambah**:
  - `TestWrapSelectForPagingOracle` di `executor_test.go`: menguji `offset = 0, limit = 100`, `offset = 100, limit = 100`, query dengan CTE `WITH`, dan mode Oracle 11g (`ROWNUM`) vs 12c+ (`OFFSET ... FETCH`).
- **Kriteria selesai**:
  - [ ] Halaman pertama (`offset = 0`) hanya menarik `pageSize + 1` baris dari Oracle Server.
  - [ ] Klik tabel dan paging halaman ke-2+ berfungsi di Oracle 11g maupun 12c–23ai, termasuk untuk query `WITH ... SELECT`.

### OR-12 — Tombol Explain mengirim `EXPLAIN PLAN FOR` yang justru dilewati oleh `OracleDriver.Execute` sehingga hasil selalu kosong

- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**:
  - `frontend/src/components/editor/SqlWorksheet.tsx:1873-1875` (`handleExplain`)
  - `internal/driver/oracle/oracle.go:690-703` (`OracleDriver.Execute`, cabang `req.Explain`)
- **Masalah**: Kontrak antara frontend dan backend saling bertabrakan:
  1. Saat user menekan tombol **Explain**, `SqlWorksheet.tsx:1873-1875` membungkus SQL menjadi `sqlToRun = "EXPLAIN PLAN FOR " + rawSql` **sekaligus** mengirim `explain: true` di `QueryRequest` (`:1901`).
  2. Di `oracle.go:692-694`:
     ```go
     upper := strings.ToUpper(strings.TrimSpace(sqlText))
     if !strings.HasPrefix(upper, "EXPLAIN ") {
         if _, err := execTarget.ExecContext(ctx, "EXPLAIN PLAN FOR "+sqlText); err == nil {
             sqlText = "SELECT PLAN_TABLE_OUTPUT FROM TABLE(DBMS_XPLAN.DISPLAY())"
         }
     }
     ```
     Karena `sqlText` dari frontend **sudah** diawali `"EXPLAIN "`, blok `if` tersebut **dilewati seluruhnya**! Driver hanya mengeksekusi `EXPLAIN PLAN FOR ...` (yang merupakan statement non-SELECT dengan 0 baris hasil) dan **tidak pernah menjalankan `DBMS_XPLAN.DISPLAY()`**!
  3. Lebih lanjut: (a) bila `ExecContext("EXPLAIN PLAN FOR ...")` gagal (mis. salah ketik kolom), error-nya ditelan (`if err == nil`); (b) tanpa `STATEMENT_ID` unik, sesi konkuren di skema yang sama saling menimpa isi `PLAN_TABLE`; (c) saat transaksi manual aktif (`query_service.go:173-179`), cabang `req.Explain` di `OracleDriver.Execute` bahkan tidak dipanggil karena `query_service` langsung memanggil `ExecuteStatementsWithDialect`!
- **Dampak**: Tombol **Explain** di `SqlWorksheet` untuk Oracle **100% rusak** — hanya menampilkan pesan eksekusi kosong tanpa rencana eksekusi (`PLAN_TABLE_OUTPUT`).
- **Cara reproduksi**:
  1. Ketik `SELECT * FROM dual` di `SqlWorksheet` koneksi Oracle.
  2. Klik tombol **Explain** → tab hasil kosong (`0 rows`), tidak ada output `DBMS_XPLAN`.
- **Langkah perbaikan**:
  1. Di `frontend/src/components/editor/SqlWorksheet.tsx:1873-1875`, berhenti menambahkan `"EXPLAIN PLAN FOR "` di frontend untuk `oracle` ketika `explain: true` sudah dikirim ke backend (serahkan pembungkusan sepenuhnya ke backend seperti PostgreSQL), **dan** di backend tetap tangani dengan benar bila user mengetik manual `EXPLAIN PLAN FOR ...`.
  2. Di `internal/driver/oracle/oracle.go:690-703`, ekstrak helper `runOracleExplain(ctx, conn, rawSQL)` yang selalu berjalan di atas satu `*sql.Conn` (atau `tx` saat transaksi manual):
     - Kupas awalan `(?i)^EXPLAIN\s+PLAN\s+(SET\s+STATEMENT_ID\s*=\s*'[^']*'\s+)?FOR\s+` bila sudah ada, dan kupas `;` penutup.
     - Buat `stmtID := fmt.Sprintf("DHUB_%d", time.Now().UnixNano())` (maks 30 byte sesuai kolom `PLAN_TABLE.STATEMENT_ID VARCHAR2(30)`, mis. `"DHUB_" + strconv.FormatInt(time.Now().UnixNano(), 36)`).
     - Eksekusi `EXPLAIN PLAN SET STATEMENT_ID = '<stmtID>' FOR ` + `cleanSQL`. Bila error, langsung kembalikan error tersebut ke user!
     - Query `SELECT PLAN_TABLE_OUTPUT FROM TABLE(DBMS_XPLAN.DISPLAY(NULL, :1, 'TYPICAL'))` dengan argumen `stmtID`.
     - Hapus baris sementara `DELETE FROM PLAN_TABLE WHERE STATEMENT_ID = :1` (catatan: di Oracle, `PLAN_TABLE` modern sejak 10g adalah `SYS.PLAN_TABLE$` yang berupa `GLOBAL TEMPORARY TABLE ON COMMIT PRESERVE ROWS`, sehingga `DELETE` tidak mengganggu transaksi utama atau bisa dijalankan pada koneksi metadata `o.db` bila sesi sedang dalam transaksi manual!).
  3. Di `internal/services/query_service.go:173`, bila `req.Explain && driverName == "oracle"`, arahkan ke helper explain driver atau jalankan di koneksi metadata agar tidak mengotori transaksi manual.
- **Test yang harus ditambah**:
  - `TestBuildOracleExplainStatements` di `oracle_test.go`: menguji input `"SELECT * FROM emp;"` dan `"EXPLAIN PLAN FOR SELECT * FROM emp;"` sama-sama menghasilkan `EXPLAIN PLAN SET STATEMENT_ID = '...' FOR SELECT * FROM emp` (panjang `stmtID <= 30`) diikuti `DBMS_XPLAN.DISPLAY`.
- **Kriteria selesai**:
  - [ ] Klik tombol **Explain** menampilkan tabel rencana eksekusi lengkap dari `DBMS_XPLAN.DISPLAY` (Id, Operation, Name, Rows, Bytes, Cost, Predicate Information).
  - [ ] Error sintaks pada query yang di-explain ditampilkan jelas ke user, bukan ditelan.

### OR-13 — `CreateTableModal` merusak tipe `TIMESTAMP WITH [LOCAL] TIME ZONE`/`INTERVAL`/`LONG RAW`, mengutip `SYSDATE`, dan mengabaikan constraint/trigger saat Edit

- **Kategori / Prio / Effort**: BUG / P1 / L
- **Lokasi**:
  - `frontend/src/components/modals/CreateTableModal.tsx:289-306` (`ORACLE_TYPES`), `518-575` (`parseColumnType`), `1231-1288` (`generateAlterSql` cabang `isOracle`), `1737-1803` (`generateCreateSql` cabang `isOracle`), `4386-4465` (UI Foreign Key)
  - `internal/driver/oracle/oracle.go:511-538` (`formatOracleType`)
- **Masalah**: Table Designer (`CreateTableModal`) untuk Oracle memiliki banyak cacat serius baik saat membuat maupun mengedit tabel:
  1. **Tipe multi-kata terpotong saat Edit Table**: `formatOracleType` (`oracle.go:511-538`) menghasilkan `"TIMESTAMP(6) WITH TIME ZONE"`, `"TIMESTAMP(6) WITH LOCAL TIME ZONE"`, `"INTERVAL YEAR(2) TO MONTH"`, `"INTERVAL DAY(2) TO SECOND(6)"`, dan `"LONG RAW"`. Fungsi `parseColumnType` (`CreateTableModal.tsx:518-575`) hanya mencocokkan `/^([a-zA-Z0-9_\s]+)\((.+)\)$/` atau memotong pada spasi pertama (`parts[0]`). Akibatnya `"TIMESTAMP(6) WITH TIME ZONE"` gagal cocok regex kurung di akhir lalu jatuh ke `parts[0]` → berubah menjadi `"TIMESTAMP(6)"` (**zona waktu hilang!**), dan `"LONG RAW"` berubah menjadi `"LONG"`!
  2. **Ekspresi `DEFAULT` dikutip sebagai string literal**: Di baris 1756 (`generateCreateSql`), bila user mengisi Default `SYSDATE`, `SYSTIMESTAMP`, `USER`, atau `SYS_GUID()`, kondisi pengecekan hanya mengenal `CURRENT_TIMESTAMP` dan `(... )`, sehingga `SYSDATE` dikutip menjadi `DEFAULT 'SYSDATE'` → gagal `ORA-01858: a non-numeric character was found where a numeric was expected`!
  3. **Mode Edit (`generateAlterSql` baris 1231–1288) membuang hampir seluruh perubahan**:
     - Perubahan nilai `DEFAULT` pada kolom lama sama sekali tidak menghasilkan `ALTER TABLE ... MODIFY ("COL" DEFAULT ...)`.
     - Perubahan komentar kolom & komentar tabel pada mode Edit tidak menghasilkan `COMMENT ON COLUMN` / `COMMENT ON TABLE`.
     - Perubahan Primary Key, Foreign Key, dan Check Constraint pada mode Edit **diabaikan total** (tidak ada kode diff PK/FK/Check untuk `isOracle`!).
     - Saat hanya mengubah `NULL` ↔ `NOT NULL` tanpa mengubah tipe, `MODIFY ("COL" <type> NOT NULL)` tetap berhasil di Oracle **kecuali** bila kolom saat ini sudah `NOT NULL` dan user tetap membiarkannya `NOT NULL` sambil mengubah tipe → Oracle melempar **`ORA-01442: column to be modified to NOT NULL is already NOT NULL`**! Begitu pula mengubah `NOT NULL` → `NULL` saat ini tidak pernah mengeluarkan kata kunci `NULL`, sehingga kolom tetap `NOT NULL` selamanya!
  4. **Trigger tidak digenerate**: Pada `generateCreateSql` baris 1802, cabang `isOracle` langsung `return statements.join(';\n\n') + ';'` tanpa pernah memanggil `generateTriggerDDL()`!
  5. **Semantik `CHAR` vs `BYTE` pada `VARCHAR2`/`CHAR` hilang**: Di `oracle.go:315, 511-538`, `GetTableStructure` membaca `CHAR_LENGTH` tanpa mengecek `CHAR_USED` (`'C'` vs `'B'`), sehingga `VARCHAR2(50 CHAR)` berubah menjadi `VARCHAR2(50)` (default `BYTE`, memotong karakter UTF-8 multibyte!). Selain itu `NUMBER` dengan `DATA_SCALE = 0` dan `DATA_PRECISION = NULL` (`INTEGER`) diformat menjadi `NUMBER(0,0)` yang tidak valid!
- **Dampak**: Mengedit tabel yang memiliki kolom `TIMESTAMP WITH TIME ZONE` merusak tipe kolom; mengubah constraint/default/komentar/nullability di Edit Table gagal (`ORA-01442`) atau diam-diam tidak melakukan apa-apa; membuat tabel dengan default `SYSDATE` gagal `ORA-01858`.
- **Cara reproduksi**:
  1. Buka `CreateTableModal` pada koneksi Oracle, tambah kolom `created_at` bertipe `DATE` dengan Default `SYSDATE` → SQL yang dihasilkan `DEFAULT 'SYSDATE'` → gagal `ORA-01858`.
  2. Buka Edit Table pada tabel yang memiliki kolom `col1 VARCHAR2(20) NOT NULL`, ubah panjangnya ke `50` → menghasilkan `ALTER TABLE ... MODIFY ("COL1" VARCHAR2(50) NOT NULL)` → gagal `ORA-01442: column to be modified to NOT NULL is already NOT NULL`!
- **Langkah perbaikan**:
  1. Di `internal/driver/oracle/oracle.go:315-321, 511-538`:
     - Tambahkan kolom `CHAR_USED` di query `ALL_TAB_COLUMNS`; format `VARCHAR2(50 CHAR)` bila `CHAR_USED == 'C'`.
     - Bila `DATA_TYPE == "NUMBER"` dan `!precision.Valid && scale.Valid && scale.Int64 == 0`, kembalikan `"INTEGER"` (atau `"NUMBER(*,0)"`), jangan pernah `NUMBER(0,0)`.
  2. Di `frontend/src/components/modals/CreateTableModal.tsx`:
     - Perbaiki `parseColumnType` agar mengenali tipe multi-kata Oracle: `TIMESTAMP(p) WITH TIME ZONE`, `TIMESTAMP(p) WITH LOCAL TIME ZONE`, `INTERVAL YEAR(p) TO MONTH`, `INTERVAL DAY(p) TO SECOND(s)`, `LONG RAW`, `BINARY_FLOAT`, `BINARY_DOUBLE`, dan `VARCHAR2(n CHAR)`. Tambahkan tipe-tipe ini ke `ORACLE_TYPES` (baris 289–306).
     - Tambahkan daftar ekspresi default bawaan Oracle yang **tidak boleh** dikutip tunggal: `/^(SYSDATE|SYSTIMESTAMP|CURRENT_DATE|CURRENT_TIMESTAMP|LOCALTIMESTAMP|USER|UID|SYS_GUID\(\)|NULL)$/i` serta panggilan `.NEXTVAL` sequence.
     - Pada `generateAlterSql` cabang `isOracle`:
       - Hanya tulis `NOT NULL` pada `MODIFY` bila `orig.nullable === true && col.nullable === false`; tulis `NULL` eksplisit bila `orig.nullable === false && col.nullable === true`; jangan tulis keduanya bila status nullability tidak berubah (mencegah `ORA-01442`)!
       - Sertakan perubahan `DEFAULT` (`DEFAULT <expr>` atau `DEFAULT NULL` untuk menghapus default), perubahan `COMMENT ON TABLE` / `COMMENT ON COLUMN`, serta diff `ADD`/`DROP CONSTRAINT` untuk PK, FK (tanpa `ON UPDATE`, lihat OR-28), dan Check Constraint.
     - Panggil `generateTriggerDDL()` untuk `isOracle` dan pisahkan statement trigger dengan `\n/\n` sesuai OR-01.
- **Test yang harus ditambah**:
  - Test di `oracle_test.go` (`TestFormatOracleType`): tambahkan kasus `NUMBER` (`precision=nil, scale=0` → `"INTEGER"`), `VARCHAR2` dengan `CHAR_USED='C'` → `"VARCHAR2(50 CHAR)"`, dan `TIMESTAMP(6) WITH LOCAL TIME ZONE`.
  - Unit test frontend untuk `parseColumnType` dan `generateAlterSql` cabang `oracle` (memastikan transisi `NOT NULL` → `NOT NULL` tidak memicu `ORA-01442` dan `NOT NULL` → `NULL` menghasilkan kata kunci `NULL`).
- **Kriteria selesai**:
  - [ ] Membuat tabel dengan default `SYSDATE` / `SYSTIMESTAMP` / `SYS_GUID()` berhasil tanpa kutip tunggal salah.
  - [ ] Mengedit panjang kolom `NOT NULL`, menghapus `NOT NULL`, mengubah default/komentar/FK/Check, dan mempertahankan `TIMESTAMP(6) WITH [LOCAL] TIME ZONE` berjalan tanpa error.

### OR-14 — Schema Diff ke Oracle menghasilkan DDL tidak valid: `NOT NULL DEFAULT` terbalik, `ADD NOT NULL` gagal `ORA-01758`, dan `ON UPDATE` pada FK

- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**:
  - `internal/services/schema_diff_service.go:389-391` (`MigrateTable`), `651-659` (`buildAlterTableStatements` `case "oracle"`), `869-881` (`formatColumnDef`), `966-972` (`buildAddForeignKeyStatement`)
- **Masalah**: Generator migrasi di `schema_diff_service.go` (lihat plan_shared.md) menghasilkan sintaks yang ditolak Oracle:
  1. **Urutan `NOT NULL` dan `DEFAULT` terbalik (`ORA-00907` / `ORA-00905`)**: Di `formatColumnDef` (`schema_diff_service.go:869-881`), urutan yang dicetak adalah `"COL" VARCHAR2(50) NOT NULL DEFAULT 'x'`. Berbeda dari PostgreSQL/MySQL, tata bahasa Oracle **wajib** menempatkan klausa `DEFAULT` **sebelum** constraint kolom (`"COL" VARCHAR2(50) DEFAULT 'x' NOT NULL`)! Urutan `NOT NULL DEFAULT` selalu gagal dengan `ORA-00907: missing right parenthesis` atau `ORA-00905: missing keyword`.
  2. **Menambah kolom `NOT NULL` tanpa `DEFAULT` gagal `ORA-01758`**: Baris 651 menghasilkan `ALTER TABLE ... ADD ("COL" NUMBER NOT NULL)` yang gagal di tabel berisi data bila tidak ada `DEFAULT`. Begitu pula mengubah kolom menjadi `NOT NULL` bila sudah `NOT NULL` akan terkena `ORA-01442` (sama seperti OR-13).
  3. **Foreign Key mencantumkan `ON UPDATE` dan `ON DELETE RESTRICT` serta melupakan `RefSchema`**: Di `buildAddForeignKeyStatement` (`schema_diff_service.go:966-972`), tidak ada penyaringan dialek untuk Oracle:
     - Oracle **tidak mendukung klausa `ON UPDATE`** sama sekali pada Foreign Key → gagal `ORA-00905` / `ORA-01735`!
     - Oracle hanya menerima `ON DELETE CASCADE` atau `ON DELETE SET NULL` (`ON DELETE RESTRICT` / `NO ACTION` eksplisit ditolak dengan `ORA-00905` — perilaku default tanpa klausa `ON DELETE` di Oracle sudah `NO ACTION`/`RESTRICT`!).
     - `fk.RefSchema` diabaikan (`REFERENCES "REF_TABLE"` tanpa `"REF_SCHEMA".`), sehingga FK lintas skema gagal `ORA-00942`.
- **Dampak**: Fitur **Schema Diff / Migrate** dengan target Oracle hampir selalu gagal dieksekusi begitu ada kolom ber-`DEFAULT` + `NOT NULL` atau Foreign Key.
- **Cara reproduksi**:
  1. Jalankan Schema Diff ke target Oracle untuk tabel baru yang memiliki kolom `status VARCHAR2(10) DEFAULT 'ACTIVE' NOT NULL` dan FK dengan `ON DELETE RESTRICT` atau `ON UPDATE CASCADE`.
  2. Eksekusi skrip migrasi yang dihasilkan → gagal `ORA-00907` pada `NOT NULL DEFAULT 'ACTIVE'` dan `ORA-00905` pada `ON DELETE RESTRICT` / `ON UPDATE`.
- **Langkah perbaikan**:
  1. Di `internal/services/schema_diff_service.go:869-881` (`formatColumnDef`, lihat plan_shared.md), ubah urutan menjadi `<col> <type> [DEFAULT <expr>] [NOT NULL]` — urutan `DEFAULT` sebelum `NOT NULL` sah di **semua** RDBMS SQL (Oracle, PostgreSQL, MySQL, SQL Server, SQLite)!
  2. Di `buildAlterTableStatements` `case "oracle"` (`:651-659`), terapkan logika transisi nullability seperti OR-13 (`NOT NULL` hanya ditulis bila berubah dari `nullable -> !nullable`, `NULL` bila `!nullable -> nullable`).
  3. Di `buildAddForeignKeyStatement` (`:966-972`), untuk `dialect == "oracle"`:
     - Sertakan `fk.RefSchema` bila terisi (`quoteIdent("oracle", fk.RefSchema) + "." + quoteIdent("oracle", fk.RefTable)`).
     - Abaikan `fk.OnUpdate` sepenuhnya (tambahkan komentar `-- Note: ON UPDATE is not supported in Oracle` bila `OnUpdate` bukan `NO ACTION`/`RESTRICT`/kosong).
     - Hanya cetak `ON DELETE CASCADE` atau `ON DELETE SET NULL`; lewati `RESTRICT` dan `NO ACTION`.
- **Test yang harus ditambah**:
  - `TestFormatColumnDefAndFKOracle` di `internal/services/schema_diff_service_test.go`: memverifikasi urutan `DEFAULT 'ACTIVE' NOT NULL`, pengabaian `ON UPDATE CASCADE` dan `ON DELETE RESTRICT`, serta kualifikasi `"REF_SCHEMA"."REF_TABLE"`.
- **Kriteria selesai**:
  - [ ] Skrip DDL hasil Schema Diff untuk Oracle valid dan dapat dieksekusi tanpa `ORA-00907`, `ORA-00905`, maupun `ORA-01442`.

### OR-15 — `GetTableStructure` & `generateOracleDDL` salah: kolom virtual jadi `DEFAULT`, indeks PK ganda (`ORA-01408`), ekspresi `SYS_NC...$`, dan `UNIQUE`/trigger hilang

- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**:
  - `internal/driver/oracle/oracle.go:288-509` (`GetTableStructure`)
  - `internal/driver/oracle/oracle.go:554-645` (`generateOracleDDL`)
- **Masalah**: Introspeksi struktur tabel dan pembangkitan DDL fallback di `oracle.go` melewatkan banyak metadata penting Oracle:
  1. **Kolom Virtual dianggap `DEFAULT` biasa**: Di Oracle, ekspresi untuk `GENERATED ALWAYS AS (<expr>) VIRTUAL` disimpan di `ALL_TAB_COLS.DATA_DEFAULT` dengan `VIRTUAL_COLUMN = 'YES'`. Query baris 315 memakai `ALL_TAB_COLUMNS` tanpa memeriksa `VIRTUAL_COLUMN`, sehingga kolom virtual `total AS (qty * price)` dicetak menjadi `"TOTAL" NUMBER DEFAULT "QTY"*"PRICE"` (salah semantik dan gagal `ORA-00984: column not allowed here` saat dieksekusi!).
  2. **Semua kolom Identity dipaksa `GENERATED ALWAYS`**: Baris 295 hanya mengecek keberadaan kolom di `ALL_TAB_IDENTITY_COLS` tanpa membaca kolom `GENERATION_TYPE` (`'ALWAYS'` vs `'BY DEFAULT'` vs `'BY DEFAULT ON NULL'`) dan `IDENTITY_OPTIONS`, lalu baris 568 selalu mencetak `GENERATED ALWAYS AS IDENTITY`!
  3. **Indeks pendukung PK/Unique dicetak ulang (`ORA-01408`)**: Saat membuat `PRIMARY KEY` atau `UNIQUE` constraint, Oracle otomatis membuat indeks bernama sama (atau memakai `GENERATED = 'Y'`). Query `ALL_INDEXES` di baris 423 mengambil semua indeks termasuk indeks milik PK/Unique, sehingga `generateOracleDDL` mencetak `PRIMARY KEY ("ID")` **sekaligus** `CREATE UNIQUE INDEX "PK_T" ON "T" ("ID")` → gagal **`ORA-01408: such column list already indexed`**!
  4. **Function-based index & `DESC` index mencetak kolom tersembunyi `SYS_NC00005$`**: Di Oracle, `CREATE INDEX idx_lower ON emp (LOWER(ename))` atau `(created_at DESC)` menyimpan nama kolom sintetis `SYS_NC00005$` di `ALL_IND_COLUMNS`, sedangkan ekspresi aslinya ada di `ALL_IND_EXPRESSIONS.COLUMN_EXPRESSION`! Saat ini `generateOracleDDL` menghasilkan `CREATE INDEX ... ("SYS_NC00005$")` yang gagal `ORA-00904: invalid identifier`.
  5. **Constraint `UNIQUE` dan `Triggers` tidak diambil**: `GetTableStructure` hanya mengambil `'P'`, `'R'`, dan `'C'` — constraint `'U'` (`UNIQUE`) dilewati, dan `struct.Triggers` tidak diisi sama sekali (selalu `nil`, sehingga tab Triggers di `CreateTableModal` selalu kosong saat mengedit tabel Oracle!). Selain itu baris 477 membuang check constraint sistem dengan `!strings.HasSuffix(cond, "IS NOT NULL")`, yang secara keliru ikut membuang constraint buatan user seperti `CHECK (a IS NULL OR b IS NOT NULL)`!
- **Dampak**: Tab DDL dan Edit Table menghasilkan struktur yang tidak akurat dan gagal dijalankan ulang (`ORA-00984`, `ORA-01408`, `ORA-00904`); trigger tabel tidak muncul di Table Designer.
- **Cara reproduksi**:
  1. `CREATE TABLE inv (id NUMBER GENERATED BY DEFAULT ON NULL AS IDENTITY PRIMARY KEY, qty NUMBER, price NUMBER, total NUMBER GENERATED ALWAYS AS (qty * price) VIRTUAL);`
  2. `CREATE INDEX idx_inv_dt ON inv (qty DESC);`
  3. Lihat DDL fallback / struktur `inv`: `id` menjadi `GENERATED ALWAYS`, `total` menjadi `DEFAULT "QTY"*"PRICE"`, muncul `CREATE UNIQUE INDEX` duplikat untuk PK, dan `idx_inv_dt` memakai `"SYS_NC..."`.
- **Langkah perbaikan**:
  1. Ganti `ALL_TAB_COLUMNS` di `oracle.go:315` dengan `ALL_TAB_COLS` (`WHERE OWNER = :1 AND TABLE_NAME = :2 AND HIDDEN_COLUMN = 'NO'`) agar mendapatkan kolom `VIRTUAL_COLUMN` (`'YES'`/`'NO'`). Simpan ke field `ColumnMeta` (mis. `IsGenerated`/`GenerationExpr` bila tersedia di `driver.ColumnMeta`, atau tandai format ekspresi virtual `GENERATED ALWAYS AS (<expr>) VIRTUAL` di `generateOracleDDL`).
  2. Di query `ALL_TAB_IDENTITY_COLS` (`oracle.go:295`), ambil `GENERATION_TYPE` (`ALWAYS`, `BY DEFAULT`, `BY DEFAULT ON NULL`) dan gunakan nilai sebenarnya di `generateOracleDDL` (`oracle.go:568`).
  3. Di query `ALL_INDEXES` (`oracle.go:423`), kecualikan indeks yang dipakai otomatis oleh constraint PK/Unique: `AND NOT EXISTS (SELECT 1 FROM ALL_CONSTRAINTS c WHERE c.INDEX_OWNER = i.OWNER AND c.INDEX_NAME = i.INDEX_NAME AND c.CONSTRAINT_TYPE IN ('P', 'U'))`, serta join `LEFT JOIN ALL_IND_EXPRESSIONS ie` pada `ALL_IND_COLUMNS` untuk mengganti `SYS_NC...$` dengan ekspresi asli (ditambah arah `ic.DESCEND`).
  4. Untuk Check Constraint (`oracle.go:462`), jangan filter memakai `HasSuffix(..., "IS NOT NULL")`; kecualikan constraint `NOT NULL` bawaan sistem dengan mengecek pola persis `"<COL>" IS NOT NULL` (atau `GENERATED = 'GENERATED NAME'` yang hanya berisi satu kolom `IS NOT NULL`).
  5. Isi `struct.Triggers` dari `ALL_TRIGGERS` (`WHERE TABLE_OWNER = :1 AND TABLE_NAME = :2`) sehingga `CreateTableModal` menampilkan daftar trigger tabel.
- **Test yang harus ditambah**:
  - Perluas `TestGenerateOracleDDL` di `oracle_test.go`: uji generasi `GENERATED BY DEFAULT ON NULL AS IDENTITY`, kolom virtual `GENERATED ALWAYS AS (...) VIRTUAL`, tidak adanya duplikasi indeks PK, dan pencetakan `Triggers`.
- **Kriteria selesai**:
  - [ ] DDL hasil `GetTableStructure` untuk tabel dengan `IDENTITY` (`BY DEFAULT` / `ALWAYS`), kolom virtual, function-based/`DESC` index, PK, dan Check Constraint dapat dijalankan ulang di skema baru tanpa error `ORA-01408`, `ORA-00984`, atau `ORA-00904`.
  - [ ] `TableStructure.Triggers` terisi lengkap saat `GetTableStructure` dipanggil.

### OR-16 — `GetObjectDDL` & `GetDatabaseDDL` gagal `ORA-31603` pada `FUNCTION`/`PACKAGE` lalu memunculkan error SQLite; ekspor DDL skema tidak lengkap

- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**:
  - `internal/driver/oracle/oracle.go:208-226` (`ListObjects`, mengisi `RoutineMeta.Type`)
  - `internal/services/schema_ddl_service.go:97, 160-170` (`GetDatabaseDDL`), `419-432` (`GetObjectDDL`)
  - `frontend/src/components/layout/DatabaseExplorer.tsx:2779-2866` (View Source / Copy DDL pada routine)
- **Masalah**:
  1. **Semua routine dipaksa menjadi `'PROCEDURE'` (`ORA-31603`)**: Di `schema_ddl_service.go:419-424`, switch pemetaan tipe objek ke `DBMS_METADATA.GET_DDL` memetakan `"routine"` ke `"PROCEDURE"`. Di `DatabaseExplorer.tsx:2779`, baik Function, Procedure, maupun Package memanggil `GetObjectDDL(..., "routine", schema, name)`. Ketika user mengklik **View DDL** pada sebuah `FUNCTION` atau `PACKAGE`, `DBMS_METADATA.GET_DDL('PROCEDURE', 'MY_FUNC', 'HR')` gagal dengan **`ORA-31603: object "MY_FUNC" of type PROCEDURE not found in schema "HR"`**!
  2. **Jatuh ke pesan error SQLite yang membingungkan**: Saat query `DBMS_METADATA.GET_DDL` di baris 429 mengembalikan error (`err != nil`), kode **tidak mengembalikan error tersebut**, melainkan jatuh ke baris 435 (`SELECT sql FROM sqlite_master ...`) lalu menampilkan error **`object DDL is not available for driver "oracle"`**!
  3. **Kueri `DBMS_METADATA.GET_DDL` tanpa transform parameter**: Secara default `DBMS_METADATA.GET_DDL` pada tabel/view menyertakan klausa fisik raksasa (`SEGMENT CREATION IMMEDIATE PCTFREE 10 INITRANS 1 STORAGE(INITIAL 65536 ... TABLESPACE "USERS")`) dan tidak menyertakan terminator `;` (`SQLTERMINATOR => TRUE`).
  4. **`GetDatabaseDDL` tidak lengkap untuk Oracle**: Di `schema_ddl_service.go:97, 160-170` (lihat plan_shared.md), pengurutan tabel berdasarkan FK (`sortTablesByFKDependencies`) serta pengeksporan Sequences, Views, Materialized Views, Procedures/Functions/Packages, dan Triggers **hanya dijalankan untuk `driverName == "postgres"`**! Untuk Oracle, `GetDatabaseDDL` hanya mengekspor tabel tanpa urutan FK dan melewatkan seluruh view, sequence, package, function, procedure, dan trigger!
- **Dampak**: Klik **View Source / Copy DDL** pada Function atau Package di Oracle selalu gagal dengan pesan palsu tidak didukung; fitur **Export Schema DDL** kehilangan seluruh view, sequence, trigger, dan kode PL/SQL.
- **Cara reproduksi**:
  1. Buat `CREATE OR REPLACE FUNCTION f_add(a NUMBER) RETURN NUMBER IS BEGIN RETURN a + 1; END;`.
  2. Klik kanan `F_ADD` di folder Functions `DatabaseExplorer` → **View DDL** → muncul error `object DDL is not available for driver "oracle"`.
- **Langkah perbaikan**:
  1. Di `internal/services/schema_ddl_service.go:419-432` (`GetObjectDDL`):
     - Terima juga `objectType` spesifik `"function"`, `"procedure"`, `"package"`, `"package_body"`, `"sequence"`, `"mview"`, `"synonym"`, `"type"`.
     - Bila `objectType == "routine"`, cari dulu `OBJECT_TYPE` sebenarnya di `ALL_OBJECTS` (`WHERE OWNER = :1 AND OBJECT_NAME = :2 AND OBJECT_TYPE IN ('PROCEDURE', 'FUNCTION', 'PACKAGE', 'TYPE') ORDER BY CASE OBJECT_TYPE WHEN 'PACKAGE' THEN 1 WHEN 'PROCEDURE' THEN 2 WHEN 'FUNCTION' THEN 3 ELSE 4 END`)! Untuk `'PACKAGE'`, `DBMS_METADATA.GET_DDL('PACKAGE', ...)` otomatis mengembalikan spesifikasi **dan** body sekaligus (atau ambil `'PACKAGE_SPEC'` + `'PACKAGE_BODY'`), dan bila `DBMS_METADATA` ditolak karena hak akses (`ORA-31603` pada objek milik skema lain yang user hanya punya `EXECUTE`/`DEBUG`), fallback ke rekonstruksi bersih dari `ALL_SOURCE` (`SELECT TEXT FROM ALL_SOURCE WHERE OWNER = :1 AND NAME = :2 AND TYPE = :3 ORDER BY LINE`)!
     - Aktifkan transform sesi `DBMS_METADATA.SET_TRANSFORM_PARAM(DBMS_METADATA.SESSION_TRANSFORM, 'SQLTERMINATOR', TRUE)` dan `'STORAGE', FALSE`, `'SEGMENT_ATTRIBUTES', FALSE` untuk DDL yang bersih dan siap pakai.
     - Bila query tetap error, kembalikan `fmt.Errorf("failed to fetch Oracle DDL for %s %s.%s: %w", oraType, targetSchema, objectName, err)` — jangan jatuh ke cabang SQLite!
  2. Di `schema_ddl_service.go:97, 160-170` (`GetDatabaseDDL`, lihat plan_shared.md), aktifkan `sortTablesByFKDependencies` serta ekspor Sequences, Views, Materialized Views, Packages/Procedures/Functions, dan Triggers untuk `driverName == "oracle"`.
- **Test yang harus ditambah**:
  - `TestResolveOracleMetadataObjectType` di `internal/services/schema_ddl_service_test.go`: memverifikasi pemetaan `"function"` → `"FUNCTION"`, `"package"` → `"PACKAGE"`, `"mview"` → `"MATERIALIZED_VIEW"`, serta konstruksi fallback `ALL_SOURCE`.
- **Kriteria selesai**:
  - [ ] View DDL bekerja untuk Table, View, Materialized View, Sequence, Procedure, Function, Package, Package Body, dan Trigger di Oracle.
  - [ ] `GetDatabaseDDL` untuk skema Oracle mengekspor tabel terurut FK beserta sequence, view, mview, routine/package, dan trigger.

### OR-17 — `driverCapabilities` & aksi klik kanan salah dialek: Sequence & Savepoint tersembunyi, `DROP TRIGGER IF EXISTS`, `SAVEPOINT "x"`, dan dialog SQLite

- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**:
  - `frontend/src/utils/driverCapabilities.ts:219-225` (`CAPABILITY_MAP.oracle`)
  - `frontend/src/components/layout/DatabaseExplorer.tsx:3031` (drop trigger)
  - `internal/services/query_service.go:436-438, 464-466` (`Savepoint`, `RollbackToSavepoint`)
- **Masalah**:
  1. `driverCapabilities.ts:219-225` hanya mengatur `defaultDatabase`, `defaultPort`, `hasSeparateSchemas`, dan `backupToolLabel`, lalu mewarisi `DEFAULT_RELATIONAL`:
     - `supportsSequences: false` (padahal Oracle memiliki `SEQUENCE` dan `oracle.go:228-246` sudah mengembalikan `Type: "sequence"`).
     - `supportsSavepoints: false` (tombol Savepoint di `SqlWorksheet` disembunyikan).
     - `supportsMaterializedViews: false` (padahal `oracle.go:188-205` mengembalikan `Type: "materialized_view"`).
     - `supportsIdentityColumns: false`, `supportsAutoIncrement: true` (Oracle 12c+ memakai `IDENTITY`, bukan `AUTO_INCREMENT`).
     - `supportsPartitions: false`, `supportsCustomTypes: false`.
  2. `DatabaseExplorer.tsx` untuk aksi drop trigger di Oracle menghasilkan `DROP TRIGGER IF EXISTS ...` (sintaks `IF EXISTS` baru ada di Oracle 23ai; pada Oracle 11g–21c gagal `ORA-00933`).
  3. `query_service.go:437, 465` membungkus nama savepoint dengan tanda kutip ganda `SAVEPOINT "dhub_sp"`. Di Oracle, identifier savepoint tidak boleh di-quote (`SAVEPOINT dhub_sp`, `ROLLBACK TO SAVEPOINT dhub_sp`) — `SAVEPOINT "x"` gagal `ORA-00922` / `ORA-01740`.
- **Dampak**: Fitur Sequence, Materialized View, dan Savepoint hilang atau error saat dipakai di Oracle; Drop Trigger gagal di Oracle < 23ai.
- **Cara reproduksi**: Buka `SqlWorksheet` pada koneksi Oracle → tombol Savepoint tidak tampil; panggil `Savepoint` → `ORA-00922`. Klik kanan trigger di Oracle 19c → Drop Trigger → `ORA-00933`.
- **Langkah perbaikan**:
  1. Di `frontend/src/utils/driverCapabilities.ts:219-225`: set `supportsSequences: true`, `supportsSavepoints: true`, `supportsMaterializedViews: true`, `supportsIdentityColumns: true`, `supportsAutoIncrement: false`, `supportsPartitions: true`, `supportsCustomTypes: true`, `supportsMoveTable: false`, `supportsDatabaseAlter: false`, `systemSchemas: ['SYS', 'SYSTEM', 'OUTLN', 'DBSNMP', 'WMSYS', 'XDB', 'CTXSYS', 'MDSYS', 'ORDSYS', 'ORDDATA', 'OLAPSYS', 'ANONYMOUS', 'APEX_PUBLIC_USER', 'FLOWS_FILES', 'SI_INFORMTN_SCHEMA', 'DIP', 'MDDATA', 'AUDSYS', 'GSMADMIN_INTERNAL', 'SYSBACKUP', 'SYSDG', 'SYSKM', 'SYSRAC', 'DVSYS', 'LBACSYS']`.
  2. Di `internal/services/query_service.go:430-468` (`Savepoint`, `RollbackToSavepoint`, lihat plan_shared.md): tambahkan `case "oracle":` yang memvalidasi nama savepoint `^[A-Za-z][A-Za-z0-9_$#]{0,127}$` lalu menghasilkan `SAVEPOINT <name>` dan `ROLLBACK TO SAVEPOINT <name>` tanpa tanda kutip.
  3. Di `DatabaseExplorer.tsx`, untuk `driver === 'oracle'` pada Drop Trigger gunakan `DROP TRIGGER "SCHEMA"."TRIGGER_NAME"`.
- **Test yang harus ditambah**:
  - Unit test di `query_service_test.go`: `Savepoint` & `RollbackToSavepoint` untuk `oracle` menghasilkan `SAVEPOINT dhub_sp` tanpa tanda kutip.
- **Kriteria selesai**:
  - [ ] Savepoint bekerja di Oracle tanpa `ORA-00922`.
  - [ ] Sequence dan Materialized View tampil sesuai kapabilitas di UI.

### OR-18 — String kosong `''` menjadi `NULL` di Oracle: memicu diff palsu `""` vs `NULL` di `DataDiffService` dan membingungkan saat edit sel

- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**:
  - `internal/driver/oracle/oracle.go:864-965` (`ApplyChanges`)
  - `internal/services/data_diff_service.go:80-98` (`normalizeCellForCompare`)
- **Masalah**: Di Oracle (kecuali mode 23ai tertentu), string kosong `''` secara semantik identik dengan `NULL`. Saat user mengedit sel menjadi string kosong `""` di DataGrid (atau menyamakan data dari Postgres/MySQL ke Oracle lewat `DataDiffService`), Oracle menyimpannya sebagai `NULL`. Di `DataDiffService` (`data_diff_service.go:80-98`), `""` dibandingkan dengan `nil` (`"<nil>"`) dianggap berbeda sehingga selalu muncul diff palsu berulang kali. Selain itu, bila PK atau kolom `NOT NULL` diisi `""`, Oracle melempar `ORA-01400: cannot insert NULL into (...)` tanpa penjelasan di UI.
- **Dampak**: Data Diff lintas engine dengan target Oracle terus melaporkan baris berbeda meskipun sudah disinkronkan; user bingung ketika menyimpan sel kosong menghasilkan `NULL` atau `ORA-01400`.
- **Cara reproduksi**: Bandingkan tabel Postgres berisi `""` dengan tabel Oracle hasil sinkronisasi (yang menyimpan `NULL`) di Data Diff → selalu tercatat `modified`.
- **Langkah perbaikan**:
  1. Di `internal/services/data_diff_service.go:80-98` (lihat plan_shared.md), bila salah satu sisi adalah `oracle`, beri opsi atau normalisasi pembandingan `""` ↔ `nil` sebagai setara untuk kolom `VARCHAR2`/`CLOB` yang bukan `NOT NULL`.
  2. Di `oracle.go` (`ApplyChanges`), bila `c.Changes[k] == ""` pada kolom bertipe karakter yang memiliki `IsNullable == false`, beri pesan error kontekstual bahwa Oracle memperlakukan string kosong `''` sebagai `NULL`.
- **Test yang harus ditambah**:
  - Unit test di `data_diff_service_test.go`: pembandingan `""` vs `nil` untuk target `oracle`.
- **Kriteria selesai**:
  - [ ] Data Diff terhadap Oracle tidak menghasilkan diff palsu untuk `""` vs `NULL`.

### OR-19 — User Manager Oracle: `CREATE USER` tanpa `QUOTA` gagal `ORA-01950`, user sistem `SYS`/`SYSTEM` bisa dihapus, dan password dikirim lewat SQL mentah

- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**:
  - `frontend/src/components/users/UserManager.tsx:368-406, 599-633, 984-987, 1011-1048`
  - `internal/store/redact.go:16` (`secretPatterns`)
- **Masalah**:
  1. `UserManager.tsx:602-608` membuat user baru dengan `CREATE USER "U" IDENTIFIED BY "P"` dan hanya memberi `GRANT CREATE TABLE` tanpa `QUOTA UNLIMITED ON USERS` (atau `DEFAULT TABLESPACE`). Begitu user baru mencoba `CREATE TABLE` atau `INSERT`, Oracle menolak dengan **`ORA-01950: no privileges on tablespace 'USERS'`**.
  2. `UserManager.tsx:1013` hanya melindungi role sistem Postgres (`pg_*`), sedangkan untuk Oracle (`:1043`), user bisa mengklik Delete pada `SYS`, `SYSTEM`, `DBSNMP`, `XDB`, dll. (`DROP USER "SYS" CASCADE`).
  3. Di `UserManager.tsx:601, 986`, password dimasukkan langsung ke teks SQL `IDENTIFIED BY "..."` (ditulis ke log/history). Selain itu `redact.go:16` untuk Oracle hanya menangkap `IDENTIFIED BY <unquoted>`, sedangkan `UserManager` mengirim `IDENTIFIED BY "quoted"` (ditangkap oleh baris 14 dengan asumsi `sqlStringLiteral`, tetapi gagal bila password mengandung `\"` atau newline).
  4. Untuk Oracle 12c+ CDB root (`CDB$ROOT`), nama user biasa tanpa prefix `C##` gagal `ORA-65096: invalid common user or role name` tanpa petunjuk UI.
- **Dampak**: User baru yang dibuat lewat User Manager tidak dapat membuat tabel atau menulis data (`ORA-01950`); risiko admin tidak sengaja men-drop akun sistem Oracle; pesan error `ORA-65096` membingungkan di CDB.
- **Cara reproduksi**: Buka User Manager Oracle → Create User preset `readwrite` → login sebagai user baru → `CREATE TABLE t(a NUMBER)` → `ORA-01950`.
- **Langkah perbaikan**:
  1. Di `UserManager.tsx:599-632`: tambahkan `DEFAULT TABLESPACE USERS QUOTA UNLIMITED ON USERS` (atau field pilihan tablespace & quota) untuk preset `readwrite` dan `admin` di `CREATE USER`.
  2. Di `UserManager.tsx:1011-1017`: tambahkan guard perlindungan akun sistem Oracle (`SYS`, `SYSTEM`, `OUTLN`, `AUDSYS`, `DBSNMP`, `XDB`, `WMSYS`, `CTXSYS`, `MDSYS`, `ANONYMOUS`) atau akun dengan `ORACLE_MAINTAINED = 'Y'`.
  3. Pastikan semua pemanggilan `CREATE USER`/`ALTER USER` dari `UserManager` selalu mengirim `skipHistory: true` dan `redact.go` menutupi pola `IDENTIFIED BY "..."` secara penuh.
- **Test yang harus ditambah**:
  - Unit test di `internal/store/redact_test.go`: `RedactSQLSecrets('CREATE USER "U" IDENTIFIED BY "p@ss""1"')` menyembunyikan password.
- **Kriteria selesai**:
  - [ ] User baru dengan preset `readwrite`/`admin` langsung bisa membuat tabel dan insert data.
  - [ ] User sistem Oracle tidak dapat dihapus dari UI.

### OR-20 — Dukungan koneksi via SID, TNS Descriptor (`(DESCRIPTION=...)`), dan role `SYSDBA`/`SYSOPER`

- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Lokasi**:
  - `internal/manager/session_manager.go:665-703` (`createDriver` `case "oracle"`)
  - `frontend/src/components/modals/ConnectionDialog.tsx:287-291, 1007-1036`
- **Masalah**: Saat ini `session_manager.go:701` memanggil `go_ora.BuildUrl(host, port, dbName, ...)` yang **selalu** memperlakukan `dbName` sebagai `ServiceName`. Database Oracle legacy/XE sering memakai **SID** (mis. `XE` atau `ORCL` sebagai SID, bukan Service Name), administrator sering login memakai role **`SYSDBA`** / **`SYSOPER`**, dan environment korporat sering memakai **TNS Descriptor** `(DESCRIPTION=(ADDRESS=...))`.
- **Alasan**: Fitur standar di setiap klien Oracle (SQL Developer, DBeaver, DataGrip).
- **Langkah perbaikan**:
  1. Di `ConnectionDialog.tsx`, saat `driver === 'oracle'`, tambahkan pemilih `Connection Type`: `Service Name` (default) | `SID` | `TNS Descriptor` dan dropdown `Role`: `Normal` | `SYSDBA` | `SYSOPER` (simpan di `optionsJson`, mis. `{"oracleConnectType":"sid","oracleRole":"SYSDBA"}`).
  2. Di `session_manager.go:665-703`, parse `optionsJson` Oracle:
     - Bila `oracleConnectType == "sid"`: panggil `go_ora.BuildUrl(host, port, "", cfg.Username, cfg.Password, urlOptions)` dengan `urlOptions["SID"] = dbName`.
     - Bila `oracleConnectType == "tns"`: set `urlOptions["connStr"] = strings.TrimSpace(cfg.Host)`.
     - Bila `oracleRole == "SYSDBA"` atau `"SYSOPER"`: set `urlOptions["DBA PRIVILEGE"] = oracleRole`.
- **Test yang harus ditambah**:
  - `TestBuildOracleDSNOptions` di `internal/manager/session_manager_test.go`: menguji `SID`, `SYSDBA`, dan `TNS Descriptor` menghasilkan URL `go-ora` yang valid.
- **Kriteria selesai**:
  - [ ] Koneksi Oracle via SID, Service Name, TNS Descriptor, dan role `SYSDBA`/`SYSOPER` semuanya berhasil terhubung.

### OR-21 — Konfigurasi SSL/Wallet salah konsep: pemilih file `.pem` untuk `WALLET` folder, `preferred` memaksa TCPS tanpa fallback, dan cert/key klien diabaikan

- **Kategori / Prio / Effort**: BUG / P2 / S
- **Lokasi**:
  - `internal/manager/session_manager.go:689-700`
  - `frontend/src/components/modals/ConnectionDialog.tsx:342-350, 1403-1475`
- **Masalah**: Di `go-ora/v2`, parameter `WALLET` harus berupa **direktori** yang berisi `cwallet.sso` atau `ewallet.p12` (bukan file `.pem`). Namun `ConnectionDialog.tsx` hanya membuka `OpenFile` untuk `.pem/.crt/.key` dan juga menampilkan field `SSLCertPath`/`SSLKeyPath` yang diabaikan total oleh backend (`session_manager.go:689-700`).
- **Dampak**: Koneksi mTLS ke Oracle Autonomous Database (ADB / Cloud Wallet) gagal karena `WALLET` menunjuk ke file `.pem` atau tidak mendukung `WALLET PASSWORD`.
- **Cara reproduksi**: Pilih SSL mode `verify-full` untuk Oracle, browse file `.pem` di field CA → `go-ora` gagal membuka wallet directory.
- **Langkah perbaikan**:
  1. Di `ConnectionDialog.tsx`, untuk `driver === 'oracle'`, ubah label field SSL menjadi **Oracle Wallet Directory** (pakai `Dialogs.OpenFile({ CanChooseDirectories: true, CanChooseFiles: false })`) + field opsional **Wallet Password** di `optionsJson`, dan sembunyikan Client Cert/Key `.pem` yang tidak dipakai `go-ora`.
  2. Di `session_manager.go:697-700`, bila `walletPassword` ada di `optionsJson`, set `urlOptions["WALLET PASSWORD"] = ...`.
- **Test yang harus ditambah**:
  - Unit test di `session_manager_test.go` memverifikasi `WALLET` dan `WALLET PASSWORD` masuk ke DSN `go-ora`.
- **Kriteria selesai**:
  - [ ] User dapat memilih direktori Oracle Wallet (termasuk ADB Cloud Wallet) dari UI.

### OR-22 — Pemisahan `PACKAGE` vs `PACKAGE BODY`, `SYNONYM`, `DATABASE LINK`, serta panel error kompilasi `ALL_ERRORS` setelah `CREATE OR REPLACE`

- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Lokasi**:
  - `internal/driver/oracle/oracle.go:207-226` (`ListObjects`)
  - `frontend/src/components/layout/DatabaseExplorer.tsx`
- **Alasan**: Saat ini `ListObjects` menggabungkan `PROCEDURE`, `FUNCTION`, dan `PACKAGE` ke satu tipe `"routine"` tanpa membedakan `RoutineType`, tidak menampilkan `PACKAGE BODY`, `SYNONYM`, maupun `DATABASE LINK`, dan ketika developer menjalankan `CREATE OR REPLACE PROCEDURE/PACKAGE ...` yang mengalami compile error (`ORA-24344: success with compilation error`), SQL Worksheet tidak menampilkan baris/kolom kesalahan dari `ALL_ERRORS`.
- **Langkah perbaikan**:
  1. Di `oracle.go:208-226`, ambil `OBJECT_TYPE` dan isi `ObjectSummary.RoutineType` (`PROCEDURE`, `FUNCTION`, `PACKAGE`, `PACKAGE BODY`); tambahkan query `ALL_SYNONYMS` (`Type: "synonym"`) dan `ALL_DB_LINKS` (`Type: "db_link"`).
  2. Setelah eksekusi `CREATE [OR REPLACE] PROCEDURE|FUNCTION|PACKAGE|TRIGGER|TYPE` di `OracleDriver.Execute`, bila berhasil atau menghasilkan warning kompilasi, query `ALL_ERRORS` untuk objek terkait dan masukkan daftar error (`LINE/COL: TEXT`) ke `StatementResult.Warnings`.
- **Test yang harus ditambah**:
  - Unit test parsing `ObjectSummary.RoutineType` dan format peringatan `ALL_ERRORS`.
- **Kriteria selesai**:
  - [ ] `DatabaseExplorer` membedakan Procedure, Function, Package, dan Package Body serta menampilkan Synonym.
  - [ ] Error kompilasi PL/SQL (`Line:Col`) tampil langsung di hasil eksekusi worksheet.

### OR-23 — Pengambilan output `DBMS_OUTPUT` (`DBMS_OUTPUT.ENABLE` & `GET_LINES`) di `SqlWorksheet`

- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Lokasi**:
  - `internal/driver/oracle/oracle.go:647-710` (`Execute`)
  - `internal/driver/driver.go:178` (`StatementResult.Warnings` / output messages)
- **Alasan**: Developer PL/SQL sangat bergantung pada `DBMS_OUTPUT.PUT_LINE(...)` untuk debugging blok anonim dan prosedur. Saat ini output `DBMS_OUTPUT` tidak pernah diaktifkan maupun diambil, sehingga `BEGIN DBMS_OUTPUT.PUT_LINE('hello'); END;` selesai tanpa menampilkan pesan apa pun.
- **Langkah perbaikan**:
  1. Tambahkan opsi atau aktifkan `DBMS_OUTPUT.ENABLE(NULL)` pada koneksi tab saat menjalankan blok PL/SQL (`BEGIN`/`DECLARE`/`CALL`/`EXEC`) di `OracleDriver.Execute`.
  2. Setelah statement selesai, panggil `DBMS_OUTPUT.GET_LINES` dalam satu blok PL/SQL singkat (atau `GET_LINE` loop) dan masukkan hasilnya ke `StatementResult.Warnings` (atau field `Messages`) agar tampil di panel output `SqlWorksheet`.
- **Test yang harus ditambah**:
  - Integration test: `BEGIN DBMS_OUTPUT.PUT_LINE('ok'); END;` mengembalikan `'ok'` di hasil eksekusi.
- **Kriteria selesai**:
  - [ ] Output `DBMS_OUTPUT.PUT_LINE` tampil di `SqlWorksheet` setelah eksekusi PL/SQL.

### OR-24 — Copy as SQL (`INSERT`/`UPDATE`) menghasilkan multi-row `VALUES (...), (...)` dan literal `TRUE`/`FALSE` yang gagal di Oracle 11g–21c

- **Kategori / Prio / Effort**: BUG / P2 / S
- **Lokasi**: `frontend/src/components/grid/gridFormatters.ts:40-42, 731-749, 903-957` (`formatSqlLiteral`, `formatSelectedCells`)
- **Masalah**:
  1. `formatSelectedCells` (`targetFormat === 'sql_insert'`) menghasilkan satu `INSERT INTO t (...) VALUES (...), (...);`. Sintaks multi-row `VALUES (...), (...)` **tidak valid di Oracle 11g–21c** (`ORA-00933`, baru didukung di Oracle 23ai) — Oracle membutuhkan `INSERT INTO ... VALUES (...);` per baris atau `INSERT ALL INTO ... SELECT 1 FROM DUAL;`.
  2. `formatSqlLiteral` (`:40-42`) mencetak boolean sebagai `TRUE`/`FALSE`, padahal tipe `BOOLEAN` SQL baru ada di Oracle 23ai (sebelumnya memakai `NUMBER(1)` `1`/`0`).
  3. `sql_upsert` (`:946-956`) menghasilkan sintaks PostgreSQL `ON CONFLICT (...) DO UPDATE SET ...` yang ilegal di Oracle (`MERGE INTO` yang valid).
- **Dampak**: Hasil fitur **Copy as SQL INSERT / UPSERT** di DataGrid gagal dijalankan di `SqlWorksheet` Oracle.
- **Cara reproduksi**: Pilih 2 baris di DataGrid Oracle → Copy as SQL INSERT → tempel dan jalankan di `SqlWorksheet` → `ORA-00933: SQL command not properly ended`.
- **Langkah perbaikan**:
  1. Di `gridFormatters.ts:731-749`, bila `d === 'oracle'`, emit satu statement `INSERT INTO ... VALUES (...);` per baris (jangan digabung koma).
  2. Di `gridFormatters.ts:903-957`, bila `d === 'oracle'`, hasilkan `MERGE INTO ... USING (SELECT ... FROM DUAL) src ON (...) WHEN MATCHED THEN UPDATE SET ... WHEN NOT MATCHED THEN INSERT (...) VALUES (...);`.
  3. Teruskan parameter `driver` ke semua panggilan `formatSqlLiteral` di `gridFormatters.ts` (lihat plan_shared.md).
- **Test yang harus ditambah**:
  - Unit test Vitest di `gridFormatters.test.ts`: 2 baris `sql_insert` untuk `oracle` menghasilkan 2 statement `INSERT INTO` terpisah; `sql_upsert` menghasilkan `MERGE INTO`.
- **Kriteria selesai**:
  - [ ] Copy as SQL INSERT dan UPSERT untuk Oracle dapat langsung dijalankan di Oracle 11g–23ai.

### OR-25 — `ListObjects` & `GetTableStructure` menelan semua error query, mengabaikan `rows.Err()`, dan menampilkan tabel Recycle Bin (`BIN$...`)

- **Kategori / Prio / Effort**: BUG / P2 / S
- **Lokasi**: `internal/driver/oracle/oracle.go:125-270` (`ListSchemas`, `ListObjects`), `288-509` (`GetTableStructure`)
- **Masalah**:
  1. Di `ListObjects`, error pada query Views, Materialized Views, Routines, Sequences, dan Triggers (`vErr`, `mvErr`, `rErr`, `sErr`, `tErr`) diabaikan diam-diam; seluruh loop `rows.Next()` tidak memeriksa `rows.Err()` dan memakai `if err := rows.Scan(...); err == nil` yang menelan error scan.
  2. Query `ALL_TABLES` tidak memfilter `DROPPED = 'NO'` (atau `TABLE_NAME NOT LIKE 'BIN$%'`), sehingga tabel yang sudah di-`DROP` tanpa `PURGE` masih tampil sebagai tabel bernama `BIN$...==$0` di `DatabaseExplorer`!
  3. Di `GetTableStructure`, bila tabel tidak ditemukan atau user tidak punya akses, mengembalikan `TableStructure` kosong dengan `Columns: []` tanpa error.
- **Dampak**: Error jaringan/izin/timeout tersembunyi sebagai daftar objek kosong; tabel terhapus (`BIN$...`) memenuhi explorer.
- **Cara reproduksi**: `DROP TABLE demo_tbl;` (tanpa `PURGE`) → refresh `DatabaseExplorer` Oracle → muncul tabel `BIN$...` di daftar Tables.
- **Langkah perbaikan**:
  1. Tambahkan filter `AND DROPPED = 'NO'` pada query `ALL_TABLES` dan `AND INDEX_NAME NOT LIKE 'BIN$%'` pada `ALL_INDEXES`.
  2. Kembalikan error apabila `rows.Err() != nil` atau query sub-metadata gagal (kecuali error izin yang memang spesifik seperti tabel tidak memiliki privilege tertentu, atau kembalikan error penuh untuk query utama tabel/kolom).
  3. Bila `len(structure.Columns) == 0`, kembalikan `fmt.Errorf("table %s.%s not found or no columns visible", targetSchema, table)`.
- **Test yang harus ditambah**:
  - Integration test: `DROP TABLE` tanpa `PURGE` tidak muncul di `ListObjects`; `GetTableStructure` pada tabel fiktif mengembalikan error.
- **Kriteria selesai**:
  - [ ] Objek Recycle Bin `BIN$...` tidak tampil di folder Tables.
  - [ ] `GetTableStructure` untuk tabel yang tidak ada mengembalikan error jelas.

### OR-26 — Activity Monitor hanya menampilkan `SQL_ID` tanpa teks SQL (`V$SQL`), tanpa info blocking/wait, dan gagal bagi user tanpa `V$SESSION`

- **Kategori / Prio / Effort**: FITUR / P2 / S
- **Lokasi**: `frontend/src/components/monitor/ActivityMonitor.tsx:103-105, 298-300`
- **Alasan**: Saat ini query `ActivityMonitor` hanya memilih `SQL_ID` (angka/hash yang tidak bermakna bagi manusia tanpa teks SQL), tidak menampilkan `BLOCKING_SESSION` atau `EVENT` (wait state), dan langsung error `ORA-00942` bagi user non-DBA. Selain itu `ALTER SYSTEM KILL SESSION 'SID,SERIAL#' IMMEDIATE` belum menyertakan opsi `DISCONNECT SESSION` atau konfirmasi yang jelas.
- **Langkah perbaikan**:
  1. Perbarui query Oracle di `ActivityMonitor.tsx:104`:
     ```sql
     SELECT s.SID || ',' || s.SERIAL#, s.USERNAME, s.MACHINE, s.SCHEMANAME,
            s.COMMAND, s.LAST_CALL_ET,
            s.STATUS || CASE WHEN s.BLOCKING_SESSION IS NOT NULL THEN ' [BLOCKED BY ' || s.BLOCKING_SESSION || ']' ELSE '' END,
            COALESCE(q.SQL_TEXT, s.SQL_ID)
     FROM V$SESSION s
     LEFT JOIN V$SQLAREA q ON s.SQL_ID = q.SQL_ID
     WHERE s.TYPE = 'USER' AND s.SID <> SYS_CONTEXT('USERENV', 'SID')
     ORDER BY s.LAST_CALL_ET DESC
     ```
  2. Tangani error `ORA-00942` dengan pesan ramah bahwa `SELECT ON V$SESSION` / `SELECT_CATALOG_ROLE` dibutuhkan di Oracle untuk memantau sesi global.
- **Test yang harus ditambah**: Verifikasi manual terhadap Oracle dengan 2 sesi (1 blocking, 1 waiting).
- **Kriteria selesai**:
  - [ ] Activity Monitor Oracle menampilkan teks SQL aktual dan indikator `[BLOCKED BY ...]`.

### OR-27 — Aksi `DBMS_MVIEW.REFRESH` untuk Materialized View dan `PURGE` / Recycle Bin untuk tabel

- **Kategori / Prio / Effort**: FITUR / P2 / S
- **Lokasi**: `frontend/src/components/layout/DatabaseExplorer.tsx`
- **Alasan**: `oracle.go` sudah mendaftarkan `materialized_view`, tetapi di explorer belum ada aksi klik kanan **Refresh Materialized View** (`BEGIN DBMS_MVIEW.REFRESH('"SCHEMA"."MVIEW"'); END;`) dan pada **Drop Table** belum ada opsi `PURGE` (serta belum ada tampilan Recycle Bin untuk `FLASHBACK TABLE ... TO BEFORE DROP`).
- **Langkah perbaikan**:
  1. Tambahkan item menu konteks `Refresh Materialized View` khusus `driver === 'oracle' && type === 'materialized_view'` yang mengeksekusi blok PL/SQL `DBMS_MVIEW.REFRESH`.
  2. Tambahkan opsi checkbox `PURGE (skip Recycle Bin)` pada konfirmasi Drop Table Oracle (atau dokumentasikan perilaku Recycle Bin).
- **Test yang harus ditambah**: Uji manual refresh MView pada Oracle DB.
- **Kriteria selesai**:
  - [ ] Materialized View dapat di-refresh langsung dari klik kanan di explorer.

### OR-28 — Hapus menu Create/Drop/Edit Database, Create/Drop Schema SQL, Move Table (`SET SCHEMA`), dan opsi `ON UPDATE` Foreign Key untuk Oracle

- **Kategori / Prio / Effort**: HAPUS / P2 / S
- **Lokasi**:
  - `frontend/src/utils/driverCapabilities.ts:219-225` (`supportsMoveTable`, `supportsDatabaseAlter`)
  - `frontend/src/components/layout/DatabaseExplorer.tsx:1800-2300` (Create/Drop/Alter Database & Create/Drop Schema)
  - `frontend/src/components/modals/CreateTableModal.tsx:4435-4455` (dropdown `ON UPDATE` pada Foreign Key)
- **Alasan**:
  1. Di Oracle, "Database" di koneksi adalah instance/PDB (`ORCL`/`FREEPDB1`), tidak dibuat dengan `CREATE DATABASE "x"` dari klien dan tidak bisa di-`DROP DATABASE` saat terkoneksi.
  2. "Schema" di Oracle adalah `USER` (`CREATE USER ...`), bukan `CREATE SCHEMA` ala PostgreSQL (di Oracle `CREATE SCHEMA` punya arti sangat sempit dan jarang dipakai tanpa user).
  3. Memindahkan tabel antar skema tidak bisa dilakukan dengan `ALTER TABLE ... SET SCHEMA` di Oracle.
  4. Oracle tidak memiliki klausa `ON UPDATE CASCADE / SET NULL / RESTRICT` pada Foreign Key; menampilkan dropdown `ON UPDATE` di `CreateTableModal` membuat user memilih opsi yang pasti gagal `ORA-00905`.
- **Risiko bila dibiarkan**: User menekan aksi UI yang selalu menghasilkan error SQL mentah (`ORA-00905`, `ORA-01031`, `ORA-02426`).
- **Cara aman menghapus**:
  1. Set `supportsMoveTable: false` dan `supportsDatabaseAlter: false` di `driverCapabilities.ts:219-225`.
  2. Sembunyikan menu `Create Database`, `Drop Database`, `Edit Database`, `Create Schema`, dan `Drop Schema` untuk `oracle` di `DatabaseExplorer.tsx` (arahkan manajemen user/skema ke **Manage Users**).
  3. Sembunyikan dropdown `ON UPDATE` dan filter pilihan `ON DELETE` pada `CreateTableModal.tsx` agar untuk `oracle` hanya menampilkan `NO ACTION` (default), `CASCADE`, dan `SET NULL`.
- **Kriteria selesai**:
  - [ ] Tidak ada opsi `ON UPDATE` FK maupun menu DDL Database/Schema yang tidak valid untuk Oracle.

### OR-29 — Hapus downloader palsu `sqlplus` di Backup/Restore Modal dan perbaiki opsi enkripsi jaringan default

- **Kategori / Prio / Effort**: HAPUS / P2 / S
- **Lokasi**:
  - `internal/services/backup_tools.go:77-78, 183, 300, 434-452`
  - `frontend/src/components/modals/BackupRestoreModal.tsx`
- **Alasan**: `CheckBackupToolStatus` mengiklankan `CanDownload: true` untuk `"oracle"` (`sqlplus`), tetapi `tryDownloadOfficialArchive` (`backup_tools.go:434-452`) hanya tidur 540ms lalu membuat skrip shell dummy `writePortableToolExecutable` yang mencetak `"DHub Portable SQL Backup/Restore Engine"`! Lebih buruk lagi, baik backup maupun restore Oracle sepenuhnya dijalankan oleh Go native (`backupDatabaseNativeSQL` / `restoreDatabaseNativeSQL`), sehingga memeriksa atau mengunduh `sqlplus` benar-benar sia-sia dan menyesatkan user.
- **Risiko bila dibiarkan**: User bingung harus menginstall/mengunduh `sqlplus` (Oracle Instant Client) yang sebenarnya tidak pernah digunakan oleh DHub.
- **Cara aman menghapus**:
  1. Hapus `"oracle"` dari daftar `CanDownload` di `backup_tools.go:183` dan dari `getAllToolsForDriver` (`:300`).
  2. Ubah `getBackupToolCandidates` (`:77-78`) agar mengembalikan `"", nil, "Oracle Portable SQL Engine (Built-in Go)"` (sama seperti pola Qdrant/Elasticsearch).
  3. Di `schema_backup_service.go:1040-1047, 1495-1501`, langsung panggil `backupDatabaseNativeSQL` / `restoreDatabaseNativeSQL` tanpa `resolveBackupToolPathWithDriver`.
- **Kriteria selesai**:
  - [ ] Backup/Restore Oracle langsung aktif tanpa meminta user mengunduh atau mengatur path `sqlplus`.

### OR-30 — Dukungan implicit result sets (`DBMS_SQL.RETURN_RESULT` / `NextResultSet`) untuk prosedur Oracle 12c+

- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Lokasi**: `internal/driver/executor.go:367-379` (`ExecuteStatementsWithDialect`, `NextResultSet`)
- **Alasan**: `executor.go:370` hanya memanggil `rows.NextResultSet()` untuk `isMySQLFamily`. Pada Oracle 12c+, stored procedure dan blok anonim dapat mengembalikan satu atau lebih result set secara langsung melalui `DBMS_SQL.RETURN_RESULT(cur)` (dan didukung oleh `go-ora/v2`).
- **Langkah perbaikan**: Koordinasikan dengan `plan_shared.md` untuk mengaktifkan loop `NextResultSet()` pada dialek `oracle` (atau bila statement berawalan `CALL`/`EXEC`/`BEGIN`/`DECLARE` dijalankan lewat `QueryContext` ketika ada implicit cursor).
- **Kriteria selesai**:
  - [ ] Blok PL/SQL dengan `DBMS_SQL.RETURN_RESULT` menampilkan seluruh tabel hasil di `SqlWorksheet`.

### OR-31 — Kode mati `OracleDriver.BeginTx`

- **Kategori / Prio / Effort**: HAPUS / P3 / S
- **Lokasi**: `internal/driver/oracle/oracle.go:787-789` (`BeginTx`)
- **Alasan**: `OracleDriver` sudah mengimplementasikan `driver.TabSessionDriver` (`BeginTxForTab` di baris 731). Di `query_service.go:329-333`, cabang `isTabDrv` selalu didahulukan sehingga `BeginTx` pada `OracleDriver` adalah kode mati.
- **Cara aman menghapus**: Hapus method `BeginTx` di `oracle.go:787-789`, lalu verifikasi dengan `go build ./...` dan `go test ./...`.
- **Kriteria selesai**:
  - [ ] Method `BeginTx` dihapus dan seluruh build/test tetap lulus.

### OR-32 — `ApplyChanges` mengeksekusi `INSERT` satu per satu dalam loop jaringan, belum memakai array binding `go-ora`

- **Kategori / Prio / Effort**: BUG / P3 / S
- **Lokasi**: `internal/driver/oracle/oracle.go:874-896` (`ApplyChanges` cabang `"insert"`)
- **Masalah**: Saat mengimpor atau menyisipkan ratusan/ribuan baris via `ImportFileToTable` (`export_service.go:1058`, batch 250 baris), `OracleDriver.ApplyChanges` mengirim 250 round-trip jaringan terpisah (`tx.ExecContext` di dalam `for _, c := range changes`). `go-ora/v2` mendukung native array binding (passing slice `[]any` / `[]string` untuk tiap kolom dalam satu `ExecContext` atau `INSERT ALL`) yang jauh lebih cepat.
- **Langkah perbaikan**: Kelompokkan `insert` berurutan dengan himpunan kolom yang sama menjadi batch `tx.PrepareContext` + slice binding (atau `INSERT ALL` untuk batch kecil <= 50 baris bila nilai literal aman, tetapi `PrepareContext` + array binding `go-ora` lebih aman dari SQL injection dan mendukung CLOB/BLOB).
- **Test yang harus ditambah**: Benchmark/unit test batch insert 100 baris di `oracle_integration_test.go`.
- **Kriteria selesai**:
  - [ ] Import CSV 1.000 baris ke Oracle berjalan dalam beberapa round-trip batch, bukan 1.000 round-trip individual.

### OR-33 — Kesadaran PDB/CDB (`CON_NAME` vs `DB_NAME`) di `ListDatabases` dan ringkasan Tablespace

- **Kategori / Prio / Effort**: FITUR / P3 / S
- **Lokasi**: `internal/driver/oracle/oracle.go:96-103` (`ListDatabases`)
- **Alasan**: Pada arsitektur multitenant Oracle 12c–23ai, `V$DATABASE.NAME` mengembalikan nama CDB induk (mis. `FREE` atau `ORCLCDB`), bukan nama PDB yang sedang terkoneksi (`FREEPDB1` via `SYS_CONTEXT('USERENV', 'CON_NAME')`). Selain itu melihat sisa ruang `DBA_TABLESPACES` / `USER_FREE_SPACE` sangat berguna di panel info server Oracle.
- **Langkah perbaikan**: Di `ListDatabases`, prioritaskan `SYS_CONTEXT('USERENV', 'CON_NAME')` sebelum fallback ke `V$DATABASE.NAME` / `o.defaultDB`. Tambahkan info PDB dan tablespace di panel info server Oracle (opsional).
- **Kriteria selesai**:
  - [ ] `ListDatabases` menampilkan nama PDB aktif (`FREEPDB1`), bukan hanya nama CDB induk.

### OR-34 — Pencocokan nama kolom case-insensitive di `CreateTableModal` dan `DataDiffService` merusak identifier ber-quote `"id"` vs `"ID"`

- **Kategori / Prio / Effort**: BUG / P3 / S
- **Lokasi**:
  - `frontend/src/components/modals/CreateTableModal.tsx:1250-1275`
  - `internal/services/data_diff_service.go:256` (`isCaseSensitive`)
- **Masalah**: Di Oracle, identifier tanpa tanda kutip dilipat ke huruf besar (`ID`), sedangkan identifier ber-quote (`"id"`, `"Name"`) bersifat **case-sensitive**. `DataDiffService` (`data_diff_service.go:256`) hanya mengaktifkan `isCaseSensitive` untuk Postgres dan schemaless engines, sehingga kolom `"id"` dan `"ID"` pada tabel Oracle dianggap sama/bert tabrakan.
- **Langkah perbaikan**: Di `data_diff_service.go:256` (lihat plan_shared.md) dan `CreateTableModal.tsx`, cocokkan nama kolom secara case-sensitive apabila nama asli berbeda case di struktur tabel Oracle.
- **Test yang harus ditambah**: Unit test `DataDiffService` dengan kolom Oracle case-sensitive.
- **Kriteria selesai**:
  - [ ] Kolom `"id"` dan `"ID"` di Oracle tidak saling menimpa di diff maupun designer.

### OR-35 — Dukungan tipe `VECTOR` (Oracle 23ai) dan `JSON` native (Oracle 21c+)

- **Kategori / Prio / Effort**: FITUR / P3 / S
- **Lokasi**:
  - `frontend/src/components/modals/CreateTableModal.tsx:289-306` (`ORACLE_TYPES`)
  - `internal/driver/oracle/oracle.go:511-538` (`formatOracleType`)
- **Alasan**: Oracle 21c memperkenalkan tipe data biner `JSON` native (`OSON`), dan Oracle 23ai memperkenalkan tipe `VECTOR` (`VECTOR(1536, FLOAT32)`) untuk AI Vector Search. Saat ini keduanya belum ada di daftar tipe `CreateTableModal` maupun pemformatan tipe di `oracle.go`.
- **Langkah perbaikan**: Tambahkan `JSON` dan `VECTOR` ke `ORACLE_TYPES` di `CreateTableModal.tsx`, serta pastikan `formatOracleType` dan `normalizeScannedValue` membaca tipe `VECTOR` dan `JSON` Oracle 21c+/23ai dengan bersih (verifikasi representasi `ColumnTypeDatabaseTypeName()` di `go-ora/v2`).
- **Kriteria selesai**:
  - [ ] Tipe `JSON` dan `VECTOR` tersedia di Table Designer Oracle dan terbaca di DataGrid.

### OR-36 — Tidak ada integration test untuk driver Oracle (Docker `gvenzl/oracle-free`)

- **Kategori / Prio / Effort**: TEKNIS / P3 / M
- **Lokasi**: `internal/driver/oracle/oracle_test.go` (saat ini hanya 4 unit test string murni)
- **Masalah**: Belum ada satu pun integration test terhadap database Oracle sungguhan untuk memverifikasi perilaku `go-ora/v2` terhadap `NUMBER(38)`, `DATE`, `TIMESTAMP WITH TIME ZONE`, `RAW(16)`, `BLOB`, `CLOB`, `IDENTITY`, PL/SQL splitter, transaksi manual, cancel, dan backup/restore.
- **Langkah perbaikan**:
  1. Tambahkan file `internal/driver/oracle/integration_test.go` dengan build tag `//go:build integration` yang membaca `DHUB_ORACLE_DSN` dari environment (`t.Skip` bila kosong).
  2. Buat skenario pengujian lengkap untuk OR-01 s/d OR-18 (termasuk PL/SQL package body, `q'[...]'`, `DATE` dengan jam, `RAW(16)`, `CLOB IS JSON`, `CancelExecution`, dan `Dump`/Restore).
- **Kriteria selesai**:
  - [ ] `DHUB_ORACLE_DSN=... go test -tags integration ./internal/driver/oracle/...` lulus terhadap `gvenzl/oracle-free`.

## 3. Fitur yang belum ada

| ID | Fitur | Alasan |
| :--- | :--- | :--- |
| OR-20 | Koneksi via SID, TNS Descriptor, dan role `SYSDBA`/`SYSOPER` | Kebutuhan dasar administrasi & sistem Oracle legacy/enterprise |
| OR-22 | Pemisahan Package/Package Body, Synonym, DB Link, dan error kompilasi `ALL_ERRORS` | Alur kerja inti developer PL/SQL di SQL Developer/DataGrip |
| OR-23 | Panel output `DBMS_OUTPUT` | Standar debugging blok anonim dan stored procedure Oracle |
| OR-26 | Activity Monitor dengan teks SQL (`V$SQLAREA`) dan info blocking session | Diagnosa lock & query lambat di Oracle |
| OR-27 | Refresh Materialized View (`DBMS_MVIEW.REFRESH`) dan opsi `PURGE` / Recycle Bin | Operasi harian objek khusus Oracle |
| OR-30 | Implicit result sets (`DBMS_SQL.RETURN_RESULT`) untuk Oracle 12c+ | Menampilkan hasil cursor prosedur tanpa refcursor manual |
| OR-33 | Kesadaran PDB/CDB (`CON_NAME`) di `ListDatabases` | Multitenancy standar sejak Oracle 12c |
| OR-35 | Tipe `JSON` (21c+) & `VECTOR` (23ai) di Designer dan Grid | Dukungan fitur Oracle modern |

## 4. Fitur yang sebaiknya tidak ada (HAPUS)

| ID | Apa | Alasan dan risiko | Cara aman |
| :--- | :--- | :--- | :--- |
| OR-28 | Menu Create/Drop/Edit Database, Create/Drop Schema SQL, Move Table (`SET SCHEMA`), dan `ON UPDATE` pada Foreign Key | Konsep/sintaks tersebut tidak ada atau berbeda total di Oracle; selalu gagal `ORA-00905` / `ORA-01031` | Matikan flag kapabilitas di `driverCapabilities.ts` dan sembunyikan di `DatabaseExplorer.tsx` & `CreateTableModal.tsx` |
| OR-29 | Pemeriksaan & downloader palsu `sqlplus` di Backup/Restore Modal | `sqlplus` tidak pernah dijalankan oleh backup/restore Oracle (seluruhnya Go native), dan downloader hanya membuat skrip dummy | Hapus `"oracle"` dari `CanDownload` & `resolveBackupToolPathWithDriver` di `backup_tools.go` & `schema_backup_service.go` |
| OR-31 | Method `OracleDriver.BeginTx` (`oracle.go:787-789`) | Kode mati karena `query_service.go` selalu memakai `TabSessionDriver.BeginTxForTab` | Hapus method lalu jalankan `go build ./...` & `go test ./...` |
| OR-17 (bagian) | `DROP TRIGGER IF EXISTS` dan `SAVEPOINT "x"` ber-quote untuk Oracle | `IF EXISTS` gagal di Oracle < 23ai; `SAVEPOINT` ber-quote selalu gagal `ORA-00922` | Ganti ke `DROP TRIGGER` standar dan `SAVEPOINT <ident>` tanpa kutip |

## 5. Urutan pengerjaan

- **Fase 1 — P0 keamanan & korupsi data (wajib berurutan untuk file bersama)**
  1. **OR-01 & OR-02** (koordinasikan perubahan `splitter.go` dengan pemilik `plan_shared.md`; tambah `readOnly` & `SET TRANSACTION READ ONLY` di `oracle.go` dan `session_manager.go`).
  2. **OR-03 & OR-04** (koordinasikan `executor.go` dengan `plan_shared.md`, perbaiki `gridFormatters.ts` dengan parameter `driver`, dan tambahkan `coerceOracleBindValue` di `oracle.go` `ApplyChanges`).
  3. **OR-05** (frontend `CreateTableModal.tsx` & `DatabaseExplorer.tsx`, bisa paralel).
  4. **OR-06** (koordinasikan `query_service.go` dengan `plan_shared.md`: implicit commit DDL, `COMMIT`/`ROLLBACK` manual, dan `CURRENT_SCHEMA` dalam transaksi).
  5. **OR-07** (bergantung pada OR-01, OR-03, OR-04, dan perbaikan `backup_tools.go` di `plan_shared.md`; sekalian hapus syarat `sqlplus` OR-29).

- **Fase 2 — P1 bug inti**
  6. **OR-08** (`session_manager.go` SSH port `1521` & URL SSL).
  7. **OR-09 & OR-10** (pool tab vs pool metadata, `CancelExecution` via `BreakConnection()`, serta perbaikan `SESSION_USER` / reset `CURRENT_SCHEMA` di `oracle.go` dan `tab_session.go`).
  8. **OR-11** (paging `ROWNUM` 11g vs `FETCH NEXT` 12c+ & halaman pertama `LIMIT` di `executor.go` dan `App.tsx`).
  9. **OR-12** (`Explain` di `SqlWorksheet.tsx` & `oracle.go`).
  10. **OR-15 → OR-13 → OR-14** (perbaiki `GetTableStructure` & `generateOracleDDL` dulu, lalu `CreateTableModal.tsx` & `schema_diff_service.go`).
  11. **OR-16, OR-17, OR-18, OR-19** (`GetObjectDDL`/`GetDatabaseDDL`, `driverCapabilities` + `Savepoint`, `DataDiffService` `""` vs `NULL`, dan `UserManager`).

- **Fase 3 — P2 fitur & hapus**
  12. **OR-28, OR-29, OR-21, OR-24, OR-25** (pembersihan UI, Wallet folder, Copy as SQL Oracle, error handling `ListObjects`).
  13. **OR-20, OR-22, OR-23, OR-26, OR-27, OR-30** (SID/TNS/SYSDBA, Package Body/`ALL_ERRORS`, `DBMS_OUTPUT`, Activity Monitor `V$SQLAREA`, MView Refresh, implicit result sets).

- **Fase 4 — P3 & Fondasi Test**
  14. **OR-36** (sebaiknya disiapkan sejak Fase 1 agar semua perbaikan P0/P1 bisa diuji terhadap Oracle live), lalu **OR-31, OR-32, OR-33, OR-34, OR-35**.

**File rawan konflik bila dikerjakan paralel**:
- `internal/driver/oracle/oracle.go` → OR-02, OR-03, OR-04, OR-07, OR-09, OR-10, OR-12, OR-13, OR-15, OR-22, OR-23, OR-25, OR-31, OR-32, OR-33.
- `internal/driver/splitter.go` & `internal/driver/executor.go` → OR-01, OR-02, OR-03, OR-04, OR-11, OR-30 (wajib koordinasi dengan `plan_shared.md`).
- `internal/services/query_service.go` → OR-06, OR-12, OR-17 (koordinasi dengan `plan_shared.md`).
- `frontend/src/components/modals/CreateTableModal.tsx` → OR-05, OR-13, OR-28, OR-34, OR-35.

## 6. Catatan untuk pelaksana

- **Menjalankan test unit**:
  - `go test ./internal/driver/oracle/... ./internal/driver/ ./internal/manager/ ./internal/services/`
  - `go vet ./internal/driver/oracle/...`
- **Menyiapkan Oracle Database lokal (Docker)**:
  - `docker-compose.yml` di repo belum menyertakan service Oracle. Gunakan `gvenzl/oracle-free` (Oracle 23ai Free, ringan & cepat start):
    ```bash
    docker run -d --name dhub-oracle -p 1521:1521 \
      -e ORACLE_PASSWORD=oracle \
      -e APP_USER=dhub \
      -e APP_USER_PASSWORD=dhub \
      gvenzl/oracle-free:23-slim-faststart
    export DHUB_ORACLE_DSN='oracle://dhub:dhub@127.0.0.1:1521/FREEPDB1'
    ```
  - Untuk menguji perilaku Oracle 11g (terutama kegagalan `OFFSET ... FETCH NEXT` di OR-11 dan absennya `IDENTITY_COLUMN` di OR-15), uji juga terhadap image kompatibel 11g atau mock versi `serverMajor = 11` di unit test.
- **Jebakan umum Oracle & `go-ora/v2`**:
  - `go-ora/v2` mengembalikan `ColumnTypeDatabaseTypeName()` berupa nama tipe protokol internal (`LongRaw`, `TimeStampTZ_DTY`, `TimeStampLTZ_DTY`, `OCIClobLocator`, `OCIBlobLocator`), **bukan** nama tipe SQL (`BLOB`, `TIMESTAMP WITH TIME ZONE`). Jangan pernah mengandalkan substring `"time zone"` atau `"blob"` saja!
  - Tipe `DATE` di Oracle **selalu memiliki jam-menit-detik** (`HH24:MI:SS`). Jangan memetakannya ke `<input type="date">`.
  - String kosong `''` diperlakukan sebagai `NULL` oleh Oracle; `len(bytes) == 0` di `go-ora` `getLob` juga dikirim sebagai `NULL`.
  - Setiap perintah DDL (`CREATE`, `ALTER` objek, `DROP`, `TRUNCATE`, `COMMENT`, `GRANT`, `REVOKE`) melakukan **implicit commit** di Oracle; hanya `ALTER SESSION` dan `ALTER SYSTEM` yang tidak memicu commit.
  - Identifier tanpa kutip otomatis dilipat ke **HURUF BESAR** di Oracle; identifier ber-quote `"nama"` bersifat case-sensitive.
  - `SAVEPOINT` dan `ROLLBACK TO SAVEPOINT` di Oracle tidak boleh membungkus nama savepoint dengan tanda kutip `"..."`.
