# Rencana Perbaikan Driver ClickHouse — DHub

Tanggal review: 2026-11-27. Commit basis: f61b076.

## 0. Cakupan

| Area | File | Catatan |
| :--- | :--- | :--- |
| Backend driver | `internal/driver/clickhouse/clickhouse.go` (933 baris) | Pool per database (`dbFor`), `Execute` (`WithQueryID`, `WithProgress`), `CancelExecution` (`KILL QUERY`), `StreamQuery`, metadata `system.*`, DDL, `GenerateDMLPreview`, `ApplyChanges` |
| Test driver | `internal/driver/clickhouse/clickhouse_test.go` (119 baris) | 4 unit test murni (quoting, DDL sederhana, DML preview; tanpa koneksi DB) |
| Session manager | `internal/manager/session_manager.go:566-664, 708-746, 970-1056` (`createDriver` `case "clickhouse"`, `resolveSSHRemoteTarget`, `buildHTTPDriverTLSConfig`), `internal/manager/session_manager_test.go:187-209` | Penyusunan URL Native TCP vs HTTP/HTTPS, TLS, SSH tunnel, `readonly` |
| Model konfigurasi | `internal/store/connections_repo.go:13-44` (`ConnectionConfig.Protocol`) | Menyimpan `"native"` / `"http"` |
| Service (cabang ClickHouse) | `internal/services/query_service.go:65-367, 536-560`, `internal/services/backup_tools.go:81-83, 650-1149`, `internal/services/schema_backup_service.go:1034-1039, 1490-1493`, `internal/services/schema_ddl_service.go:396-418`, `internal/services/schema_diff_service.go:371-373, 475-489, 520-544, 972-974`, `internal/services/export_service.go:288-289, 346-418, 823-836, 944-1067`, `internal/services/data_diff_service.go:50-98` | Eksekusi query, cancel, backup/restore SQL portabel, DDL objek, schema/data diff, import/export |
| Kode bersama (cabang ClickHouse) | `internal/driver/executor.go:24-55, 132-258, 267-365`, `internal/driver/splitter.go:22-61, 1021-1097`, `internal/driver/tab_session.go`, `internal/driver/driver.go` | Detail akar masalah bersama ada di `plan_shared.md`; di sini dijelaskan dampak khusus ClickHouse |
| Frontend | `frontend/src/utils/driverCapabilities.ts:117-160, 343-363`, `utils/sqlIdentifier.ts:1-55`, `components/modals/ConnectionDialog.tsx:282-287, 359-421, 775-850, 1026-1036`, `components/modals/CreateTableModal.tsx:308-329, 518-530, 1288-1329, 1805-1839, 1994-2030, 2069-2088, 2211-2255`, `components/modals/RenameTableModal.tsx:62-68`, `components/modals/DmlPreviewModal.tsx:73-81`, `components/modals/BackupRestoreModal.tsx:105-108, 374`, `components/modals/ViewDdlModal.tsx:27, 173`, `components/modals/DangerousQueryModal.tsx:85-86`, `components/users/UserManager.tsx:348-368, 655-677, 708-907, 981-984, 1041-1043, 1263-1356`, `components/layout/DatabaseExplorer.tsx:1049-1076, 1832-1848, 2216-2295, 2343-2500, 3660-3672, 4860-5210, 6403-6516, 7032-7910`, `components/grid/DataGrid.tsx:295-390`, `components/grid/gridFormatters.ts:35-115, 429, 591-594, 634, 731-807, 903-906`, `components/grid/VectorSearchPanel.tsx:314-345, 706-1220`, `components/editor/SqlWorksheet.tsx:342-362, 1803, 1871-1873`, `components/monitor/ActivityMonitor.tsx:56-57, 101-103, 296-320`, `App.tsx:1144-1215, 1609-1789, 3545-3610` | Seluruh referensi ClickHouse di frontend direview |
| Library | `github.com/ClickHouse/clickhouse-go/v2 v2.51.0` + `github.com/ClickHouse/ch-go v0.75.0` (`go.mod` baris 6 & 23), Go 1.26.0 | Perilaku diverifikasi langsung dari source module cache dan probe runtime Go 1.26 |

Hasil test & static check (dijalankan saat review, tanpa Docker):

- `/home/tss/sdk/go1.25.0/bin/go test -v ./internal/driver/clickhouse/...` → **lulus** (4 unit test, `0.041s`). Tidak ada integration test yang menguji server ClickHouse nyata.
- `/home/tss/sdk/go1.25.0/bin/go vet ./internal/driver/clickhouse/...` → **bersih** (exit 0).

Perilaku `clickhouse-go/v2 v2.51.0` yang diverifikasi dari source library dan probe runtime sebagai dasar temuan:

- `clickhouse_options.go:411-424` (`Options.fromDSN`): skema `https` **wajib** disertai `secure=true` di query DSN; tanpa itu `ParseDSN` mengembalikan error `clickhouse [dsn parse]: https without TLS`. Sebaliknya skema `http` dengan `secure=true` ditolak dengan `clickhouse [dsn parse]: http with TLS specify` (terverifikasi).
- `lib/churl/churl.go:3-6, 185-200`: `clickhouse-go` menyertakan parser URL khusus `churl.Parse` karena `net/url.Parse` standar Go 1.26 menolak host multi-node dipisah koma (`clickhouse://host1:9000,host2:9000/default` gagal di `net/url.Parse` dengan `invalid port ":9000,host2:9000" after host`, terverifikasi).
- `conn.go:36-38` vs `conn_http.go:112-138, 255`: pada protokol Native TCP, `opt.TLS != nil` memakai `tls.DialWithDialer(..., opt.TLS)`; pada protokol HTTP, `opt.TLS != nil` mengaktifkan header `X-ClickHouse-User` / `X-ClickHouse-Key` (menggantikan Basic URL userinfo) dan bila `Password` kosong otomatis mengirim `X-ClickHouse-SSL-Certificate-Auth: on` (`conn_http.go:129`) yang menyebabkan gagal autentikasi pada user tanpa password yang tidak memakai sertifikat klien X.509!
- `lib/column/bigint.go:41-47` & `clickhouse_std.go:455-464`: kolom `Int128`, `UInt128`, `Int256`, dan `UInt256` (baik biasa maupun `Nullable`) dikembalikan ke `database/sql` sebagai nilai struct `big.Int` (bukan pointer `*big.Int`). Karena `(*big.Int).String()` dan `(*big.Int).MarshalJSON()` memiliki pointer receiver, `v.(fmt.Stringer)` bernilai `false` dan `json.Marshal` menghasilkan `{}` (objek kosong, terverifikasi).
- `clickhouse_std.go:398-401` & `lib/column/lowcardinality.go:77-79, 95-101` & `lib/column/nullable.go:65-72`: untuk kolom `LowCardinality(Nullable(T))`, `ColumnTypeNullable` mengembalikan `false` karena tipe kolom luar adalah `*column.LowCardinality`, bukan `*column.Nullable`. Akibatnya `Row(i, false)` mengembalikan pointer mentah (`*string`, `*int32`, `*time.Time`, dll.) untuk setiap baris tidak-NULL (terverifikasi: `fmt.Sprintf("%v", v)` mencetak alamat memori hex `"0x..."`).
- `lib/column/decimal.go:79-85` & `lib/column/uuid.go`: `decimal.Decimal` dan `uuid.UUID` mengimplementasikan `driver.Valuer` sehingga pada kolom top-level diubah `stdRows.Next` (`clickhouse_std.go:441-447`) menjadi `string` tanpa kehilangan presisi, tetapi di dalam `Array(Decimal(...))` tetap berupa `[]decimal.Decimal`.
- `lib/column/fixed_string.go:325-328`: `FixedString(N)` dikembalikan sebagai `string` sepanjang `N` byte yang masih mengandung padding `\x00` di bagian akhir.
- `clickhouse_std.go:283`: `stdDriver.ExecContext` **selalu** mengembalikan `driver.RowsAffected(0)`. Untuk `INSERT`, `ExecContext` dengan argumen `?` meng-interpolasi nilai menjadi teks SQL di sisi klien (`bind.go:257-331`), sedangkan batch kolom biner cepat hanya aktif jika memakai `PrepareContext` / `PrepareBatch` (`clickhouse_std.go:311-331`).

---

## 1. Ringkasan temuan

| ID | Judul | Kategori | Prio | Effort |
| :--- | :--- | :--- | :--- | :--- |
| CH-01 | Mode read-only bisa dibobol (fallback URI multi-host melewatkan `readonly`, fungsi tabel `url`/`s3`/`file`/`remote`/`mysql` lolos, dan `readonly=1` memblokir `SETTINGS` query) | BUG | P0 | M |
| CH-02 | Korupsi data baca/ekspor/backup: `Int128`/`UInt128`/`Int256`/`UInt256` menjadi `{}` dan `LowCardinality(Nullable(T))` tertulis sebagai alamat pointer memori `0x...` | BUG | P0 | M |
| CH-03 | `ApplyChanges` memakai `sorting_key` tidak unik di MergeTree (menimpa/menghapus banyak baris tanpa rollback), mengabaikan `SupportsMutations`, dan salah mengikat `DateTime64`/kompleks | BUG | P0 | M |
| CH-04 | Designer `CreateTableModal` mengubah tipe case-sensitive menjadi UPPERCASE saat ALTER, membuang `CODEC`/`DEFAULT`, dan membungkus `Array`/`JSON` ke `Nullable(...)` yang tidak valid saat CREATE | BUG | P0 | M |
| CH-05 | Koneksi TLS/HTTPS/SSH/IPv6/HA rusak (`https without TLS`, `http with TLS specify`, IPv6 tanpa bracket di `dbFor`, gagal parse HA host koma di Go 1.26, SSH HTTP salah ke port 9000, dan UI tanpa opsi protokol) | BUG | P0 | M |
| CH-06 | Backup & Restore native SQL menghasilkan dump rusak / berbahaya (`.inner.` MV ikut di-dump, `Kafka`/`Distributed` ikut di-SELECT/INSERT, paging `OFFSET` tanpa `ORDER BY` duplikat/hilang baris, nama DB sumber tertanam di DDL) | BUG | P0 | M |
| CH-07 | `wrapSelectForPaging` gagal membatasi halaman pertama pada CTE `WITH ... SELECT`, komentar awal, newline sebelum `LIMIT`, dan memotong `SETTINGS` di dalam literal/subquery | BUG | P1 | S |
| CH-08 | `VectorSearchPanel` pada tabel ClickHouse menghasilkan SQL PostgreSQL (`pgvector` `<=>` dan `::vector`) yang selalu error | BUG | P1 | M |
| CH-09 | `DROP MATERIALIZED VIEW` gagal syntax error, objek `dictionary` & `function` hilang dari Database Explorer, dan shadow table `.inner` tampil sebagai tabel biasa | BUG | P1 | S |
| CH-10 | State sesi worksheet (`SET` & `TEMPORARY TABLE`) hilang antar statement (khususnya di HTTP tanpa `session_id`) dan `CancelExecution` bisa kelaparan koneksi di pool berukuran 4 | BUG | P1 | M |
| CH-11 | Copy as SQL INSERT/UPDATE di DataGrid lupa meng-escape backslash (`\`) untuk ClickHouse dan memotong presisi sub-detik `DateTime64(3/6/9)` | BUG | P1 | S |
| CH-12 | Modal Permissions di `UserManager.tsx` diam-diam tidak menyimpan perubahan apa pun untuk ClickHouse dan mengirim password user sebagai teks biasa di SQL | BUG | P1 | M |
| CH-13 | `GetTableStructure` & `SchemaDiff` menelan error tabel tidak ada, kehilangan `engine_full`/`MATERIALIZED`/`ALIAS`/`CODEC`, dan salah memotong `TableTTL` bila ada column TTL | BUG | P2 | S |
| CH-14 | Kebocoran perilaku/label OLTP: klik `Edit Database` memunculkan pesan SQLite, label `Restore Database ()` kosong, `backupToolLabel` menyesatkan, dan `BeginTx` kode mati mengimplementasikan `TxDriver` | HAPUS | P2 | S |
| CH-15 | Partition & Parts Manager (`system.parts`, rasio kompresi kolom, aksi `DROP`/`DETACH`/`ATTACH`/`OPTIMIZE PARTITION`) belum ada | FITUR | P2 | M |
| CH-16 | Inspeksi `system.mutations` (+ Kill Mutation), `system.merges`, dan `system.replicas` di Activity Monitor belum ada | FITUR | P2 | M |
| CH-17 | Pilihan Engine MergeTree family, `PARTITION BY`, `PRIMARY KEY` terpisah dari `ORDER BY`, `TTL`, `CODEC`, Skipping Indexes, Projections, dan `ON CLUSTER` di `CreateTableModal` | FITUR | P2 | L |
| CH-18 | Batch import kolom biner cepat via `PrepareBatch` (mencegah `TOO_MANY_PARTS`) dan export/import format native ClickHouse (`Parquet`, `CSVWithNames`, `JSONEachRow`) | FITUR | P2 | M |
| CH-19 | Menu `EXPLAIN` lengkap (`indexes = 1`, `ESTIMATE`, `PIPELINE`, `AST`, `SYNTAX`), penangkapan server logs (`WithLogs`), dan inspeksi `system.query_log` per `query_id` | FITUR | P2 | M |
| CH-20 | Race condition eviksi LRU di `dbFor` menutup pool aktif & `DROP DATABASE` tidak menutup pool database terkait | BUG | P3 | S |
| CH-21 | Kapabilitas `supportsFinalModifier` tidak terpakai: tidak ada toggle `FINAL` di DataGrid untuk tabel `ReplacingMergeTree` / `CollapsingMergeTree` | BUG | P3 | S |
| CH-22 | Badge relasi `TargetTable` Materialized View dan panel status/reload Dictionary (`system.dictionaries`, `SYSTEM RELOAD DICTIONARY`) belum ada | FITUR | P3 | M |
| CH-23 | Hutang teknis duplikasi helper (`qualifiedName` vs `qualifiedCHName`, penyusunan `WHERE` 4x di `GenerateDMLPreview` & `ApplyChanges`) | TEKNIS | P3 | S |
| CH-24 | Tidak ada integration test driver ClickHouse (Native vs HTTP, tipe kompleks, mutasi, cancel, backup/restore) | TEKNIS | P3 | M |

Jumlah: P0 = 6, P1 = 6, P2 = 7, P3 = 5 (Total = 24 temuan).

---

## 2. Detail temuan

### CH-01 — Mode read-only bisa dibobol (fallback URI multi-host melewatkan `readonly`, fungsi tabel eksternal lolos, dan `readonly=1` memblokir `SETTINGS` query)

- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - `internal/manager/session_manager.go:568-595, 644-646` (`createDriver`, `case "clickhouse"`)
  - `internal/driver/clickhouse/clickhouse.go:40-61` (`openPool`)
  - Kode bersama: `internal/driver/splitter.go:1021-1097` (`IsReadOnlySafeQueryForDialect`)
- **Masalah**:
  1. **Bypass penuh `readonly` pada DSN multi-host HA**: Di `session_manager.go:568-595`, ketika `cfg.Host` diawali `clickhouse://`, `http://`, atau `https://`, kode mencoba `url.Parse(connStr)`. Di Go 1.26, `net/url.Parse` **gagal** pada DSN failover multi-host ClickHouse yang sah seperti `clickhouse://node1:9000,node2:9000/default` (terverifikasi: `invalid port ":9000,node2:9000" after host`). Kode lalu jatuh ke baris `594`:
     ```go
     return clickhouse.NewClickHouseDriverWithTLS(connStr, tlsCfg)
     ```
     tanpa menyuntikkan `readonly`! Karena `clickhouse-go` di dalam `sql.Open` memakai `churl.Parse` yang menerima host koma, koneksi berhasil terbuka **dalam mode read-write penuh** walaupun `cfg.IsReadOnly == true`!
  2. **SSRF, baca file server, dan akses jaringan keluar via Table Functions**: Di ClickHouse, statement `SELECT * FROM url('http://169.254.169.254/...', 'LineAsString')` (atau `url()` dengan metode/header tertentu, `s3()`, `file()`, `remote()`, `remoteSecure()`, `mysql()`, `postgresql()`, `mongodb()`, `redis()`, `jdbc()`, `odbc()`, `executable()`) diawali `SELECT` sehingga lolos `IsReadOnlySafeQueryForDialect` (`splitter.go:1049-1096`), dan tetap diizinkan oleh server ClickHouse pada `readonly=1` selama `allow_introspection_functions` / akses sumber belum dibatasi profil server.
  3. **`readonly=1` merusak query analitik ber-`SETTINGS`**: `session_manager.go:581, 645` men-set `readonly=1`. Di ClickHouse, `readonly=1` menolak **semua** modifikasi setting per-query (termasuk `SELECT ... SETTINGS max_threads = 2`, `final = 1`, `max_execution_time = 30`) dengan `Code: 164. DB::Exception: Cannot modify '...' setting in readonly mode`. Padahal ClickHouse menyediakan `readonly=2` yang tetap memblokir seluruh DDL/DML/mutasi namun mengizinkan setting query non-admin.
- **Dampak**: Koneksi produksi yang ditandai Read-Only pada cluster HA terbuka tanpa proteksi read-only di level driver; user/AI chat pada koneksi read-only dapat memicu SSRF atau membaca file/jaringan internal server ClickHouse lewat table function; dan query analitik normal dengan klausa `SETTINGS` selalu ditolak.
- **Cara reproduksi**:
  1. Buat koneksi ClickHouse dengan `Host = "clickhouse://127.0.0.1:9000,127.0.0.1:9000/default"` dan centang **Read-only**. Di level driver (`drv.Execute`), `INSERT INTO t VALUES (1)` berhasil dijalankan karena `readonly` tidak pernah diset!
  2. Pada koneksi Read-Only biasa (`Host = "127.0.0.1"`), jalankan `SELECT * FROM numbers(10) SETTINGS max_threads = 1;` → gagal dengan `Cannot modify 'max_threads' setting in readonly mode`.
  3. Jalankan `SELECT * FROM url('http://example.com/', 'RawBLOB');` pada koneksi Read-Only → lolos validator DHub dan membuat server ClickHouse melakukan request HTTP keluar.
- **Langkah perbaikan**:
  1. Di `internal/driver/clickhouse/clickhouse.go`, tambahkan parameter `readOnly bool` ke konstruktor driver (`NewClickHouseDriverWithOptions(connStr string, tlsCfg *tls.Config, readOnly bool)`) dan buka pool selalu melalui `chdriver.ParseDSN(connStr)` + `chdriver.OpenDB(opts)` (jangan lewat `sql.Open` string mentah):
     ```go
     opts, err := chdriver.ParseDSN(connStr)
     if err != nil {
         return nil, fmt.Errorf("invalid ClickHouse DSN: %w", err)
     }
     if tlsCfg != nil {
         opts.TLS = tlsCfg
     }
     if readOnly {
         if opts.Settings == nil {
             opts.Settings = make(chdriver.Settings)
         }
         opts.Settings["readonly"] = 2
     }
     db := chdriver.OpenDB(opts)
     ```
     Dengan cara ini, `readonly=2` dijamin terpasang di `Options.Settings` untuk **semua** bentuk DSN (termasuk HA multi-host) dan juga diwariskan saat `dbFor` membuka pool database lain.
  2. Di `session_manager.go:568-595`, jangan pernah jatuh ke koneksi tanpa opsi bila parsing URL gagal; gunakan `churl.Parse` (`github.com/ClickHouse/clickhouse-go/v2/lib/churl`) dan kembalikan error eksplisit bila DSN tidak valid.
  3. Di kode bersama `internal/driver/splitter.go` (`IsReadOnlySafeQueryForDialect`, saat `d == "clickhouse"`), tolak pemanggilan table function eksternal/jaringan/sistem berkas (`URL`, `S3`, `S3CLUSTER`, `GCS`, `COSN`, `OSS`, `HDFS`, `HDFSCLUSTER`, `AZUREBLOBSTORAGE`, `FILE`, `REMOTE`, `REMOTESECURE`, `MYSQL`, `POSTGRESQL`, `MONGODB`, `REDIS`, `SQLITE`, `JDBC`, `ODBC`, `EXECUTABLE`, `EXECUTABLEPOOL`, `DELTALAKE`, `ICEBERG`, `HUDI`) ketika diikuti tanda kurung `(`. Akar validator berada di kode bersama, lihat `plan_shared.md`.
- **Test yang harus ditambah**:
  - `internal/manager/session_manager_test.go`: `TestClickHouseReadOnlyMultiHostDSN` — input `Host: "clickhouse://h1:9000,h2:9000/default"`, `IsReadOnly: true` → `opts.Settings["readonly"] == 2` (tidak terlewat).
  - `internal/driver/splitter_test.go` (lihat `plan_shared.md`): `TestClickHouseReadOnlyBlocksExternalTableFunctions` — `SELECT * FROM url('http://x', 'CSV')`, `SELECT * FROM file('passwd', 'CSV')`, `SELECT * FROM remote('127.0.0.1:9000', 'system', 'one')` → `false`; kolom bernama `url` (`SELECT url FROM events`) → `true`; `SELECT 1 SETTINGS max_threads = 2` → `true`.
- **Kriteria selesai**:
  - [ ] Semua koneksi ClickHouse berstatus `IsReadOnly: true` selalu mengirim `readonly=2` ke server pada protokol Native maupun HTTP, termasuk DSN multi-host.
  - [ ] `SELECT ... SETTINGS max_threads = 2` berhasil dijalankan pada koneksi read-only.
  - [ ] Table function eksternal (`url(...)`, `file(...)`, `s3(...)`, `remote(...)`, dll.) ditolak di mode read-only, namun kolom bernama `url` atau `file` tetap bisa di-SELECT.

---

### CH-02 — Korupsi data baca/ekspor/backup: `Int128`/`UInt128`/`Int256`/`UInt256` menjadi `{}` dan `LowCardinality(Nullable(T))` tertulis sebagai alamat pointer memori `0x...`

- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - Kode bersama: `internal/driver/executor.go:135-258` (`normalizeScannedValue`)
  - `internal/services/backup_tools.go:650-668` (`formatSQLValue`)
  - `internal/services/data_diff_service.go:80-98` (`normalizeCellForCompare`)
  - `internal/driver/clickhouse/clickhouse.go:710-745` (`formatSQLVal`)
- **Masalah**:
  1. **`Int128`, `UInt128`, `Int256`, `UInt256` berubah menjadi `{}`**: `clickhouse-go` (`lib/column/bigint.go:41-47` dan `clickhouse_std.go:460-461`) mengembalikan nilai `big.Int` **by value** (bukan `*big.Int`), baik untuk kolom non-null maupun `Nullable(Int128)`. Di `executor.go:253`, pengecekan `case fmt.Stringer:` bernilai `false` karena `(*big.Int).String()` memiliki pointer receiver. Saat di-marshal ke JSON untuk dikirim ke UI atau file JSON/JSONL, `big.Int` tidak memiliki field publik dan `(*big.Int).MarshalJSON()` tidak terpanggil pada value non-pointer, sehingga menghasilkan `{}`! Di `backup_tools.go:665`, `fmt.Sprintf("%v", val)` mencetak representasi struct Go `'{false [1 18446744073709551615]}'`.
  2. **`LowCardinality(Nullable(T))` mengembalikan pointer mentah (`*string`, `*int32`, `*float64`, `*bool`, `*time.Time`)**: Di `clickhouse_std.go:398-401`, `ColumnTypeNullable` hanya memeriksa `Columns[idx].(*column.Nullable)` yang bernilai `false` untuk `*column.LowCardinality`. Akibatnya `LowCardinality.Row(i, false)` memanggil `Nullable.Row(idx, false)` → `base.Row(idx, true)` dan mengembalikan pointer ke nilai skalar. `normalizeScannedValue` (`executor.go:226-255`) hanya menangani `*int64` dan `*uint64`. Akibatnya (terverifikasi dengan probe runtime):
     - Saat backup SQL (`backup_tools.go:665`), export CSV/SQL/Markdown (`export_service.go:828, 845`), atau Data Diff (`data_diff_service.go:97`), `fmt.Sprintf("%v", val)` pada `*string` atau `*int32` menulis **alamat memori hex Go seperti `'0x22fbc9c26640'`** menggantikan isi sel!
     - Untuk `LowCardinality(Nullable(DateTime))`, `*time.Time` cocok dengan `fmt.Stringer` dan diformat menjadi `"2026-11-27 10:00:00 +0000 UTC"`, yang ditolak ClickHouse saat restore/edit.
  3. **Elemen di dalam `Array`, `Map`, dan `Tuple` tidak dinormalisasi**: `Array(Int64)` dengan angka > 2^53 dikirim sebagai `[]int64` mentah ke JavaScript sehingga mengalami pembulatan IEEE-754 di grid, dan `Array(Int128)` menjadi `[{}, {}]`.
  4. **`FixedString(N)` membawa padding `\x00`**: `fixed_string.go:325-328` mengembalikan string dengan trailing byte nol (`"ID01\x00\x00\x00\x00"`). `formatSQLVal` (`clickhouse.go:715-718`) tidak meng-escape `\x00` menjadi `\0`.
- **Dampak**: Tabel ClickHouse yang memakai `LowCardinality(Nullable(...))` (pola standar skema ClickHouse) menghasilkan file backup SQL dan CSV berisi alamat memori `0x...` (korupsi data fatal), sedangkan kolom `Int128`/`UInt128`/`Int256`/`UInt256` tampil sebagai `{}` di seluruh aplikasi.
- **Cara reproduksi** (Terverifikasi):
  1. `CREATE TABLE t (a Int128, b LowCardinality(Nullable(String)), c LowCardinality(Nullable(DateTime))) ENGINE = MergeTree ORDER BY a;`
  2. `INSERT INTO t VALUES (170141183460469231731687303715884105727, 'hello', '2026-11-27 10:00:00');`
  3. Buka tabel `t` di DataGrid → kolom `a` tampil `{}`, kolom `c` tampil `2026-11-27 10:00:00 +0000 UTC`.
  4. Jalankan Backup Database atau Export SQL INSERT / CSV → kolom `b` tertulis `'0x...'` (alamat pointer memori) dan kolom `a` tertulis `'{false [...]}'`.
- **Langkah perbaikan**:
  1. Di kode bersama `internal/driver/executor.go` (`normalizeScannedValue`, lihat `plan_shared.md`), tambahkan normalisasi khusus/umum sebelum switch akhir:
     - Tangani `math/big.Int` (value) dan `*big.Int`:
       ```go
       case big.Int:
           return val.String()
       case *big.Int:
           if val == nil {
               return nil
           }
           return val.String()
       ```
     - Kupas pointer secara umum (`reflect.Pointer`): jika `rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer`, bila `rv.IsNil()` kembalikan `nil`, selain itu panggil rekursif `normalizeScannedValue(rv.Elem().Interface(), dataType, dialect)`. Ini menyelesaikan seluruh variasi `LowCardinality(Nullable(T))` (`*string`, `*int32`, `*time.Time`, `*float64`, `*bool`, dll.) sekaligus!
     - Untuk `dialect == "clickhouse"` dan `reflect.Slice` (selain `[]byte`) atau `reflect.Map`: konversi rekursif setiap elemen/entry melalui `normalizeScannedValue(elem, innerType, dialect)` ke `[]any` dan `map[string]any` (gunakan `fmt.Sprint(normalizedKey)` bila key map bukan string) sehingga `Array(Int64)` > 2^53, `Array(Int128)`, `Map(String, Int128)`, dan `Tuple` tampil akurat di JSON/CSV/SQL.
  2. Untuk `FixedString`: di `formatSQLVal` (`clickhouse.go:715-718`), ganti karakter `\x00` → `\0`, `\n` → `\n`, `\r` → `\r`, `\t` → `\t`. Di tampilan grid atau `normalizeScannedValue` untuk `FixedString`, pertimbangkan mempertahankan string UTF-8 yang valid atau menampilkan hex bila tidak valid UTF-8 (`!utf8.ValidString(s)` → `"unhex('...')"` / hex).
- **Test yang harus ditambah**:
  - Unit test di `internal/driver/clickhouse/clickhouse_test.go` (atau `executor_test.go` untuk fungsi bersama):
    - `TestNormalizeClickHouseBigIntValue`: input `big.Int` (non-pointer) bernilai `2^120` → output string `"1329227995784915872903807060280344576"`, `json.Marshal` menghasilkan string angka, bukan `{}`.
    - `TestNormalizeClickHouseLowCardinalityNullablePointers`: decode blok `column.Type("LowCardinality(Nullable(String))")` dan `"LowCardinality(Nullable(Int32))"` serta `"LowCardinality(Nullable(DateTime))"` → hasil `normalizeScannedValue` adalah `"hello"` (`string`), `int32(42)`, dan `"2026-11-27 10:00:00"` (bukan `*string`, `*int32`, atau `... +0000 UTC`).
    - `TestNormalizeClickHouseNestedArrayInt64AndInt128`: input `[]int64{9007199254740993}` dan `[]big.Int{...}` → elemen menjadi `string` presisi penuh.
- **Kriteria selesai**:
  - [ ] Tidak ada nilai `Int128`/`UInt128`/`Int256`/`UInt256` yang berubah menjadi `{}` di grid maupun JSON export.
  - [ ] Tidak ada nilai `LowCardinality(Nullable(...))` yang tertulis sebagai alamat memori `0x...` pada Backup SQL, Export CSV/SQL, maupun Data Diff.
  - [ ] Semua unit test baru lulus.

---

### CH-03 — `ApplyChanges` memakai `sorting_key` tidak unik di MergeTree (menimpa/menghapus banyak baris tanpa rollback), mengabaikan `SupportsMutations`, dan salah mengikat `DateTime64`/kompleks

- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - `internal/driver/clickhouse/clickhouse.go:405-428, 445, 819-932` (`GetTableStructure`, `isMutableClickHouseEngine`, `ApplyChanges`)
  - `internal/services/query_service.go:544-560` (`SubmitChanges`, timeout 30 detik)
  - `frontend/src/App.tsx:1179-1202, 1619-1628` (`loadTableData`)
  - `frontend/src/components/grid/DataGrid.tsx:354-390` (`isColumnEditable`)
- **Masalah**:
  1. **PK di ClickHouse bukan kunci unik baris**: `GetTableStructure` (`clickhouse.go:411-413`) mengisi `structure.PrimaryKeys` dari kolom dengan `is_in_primary_key == 1`. Pada tabel `MergeTree` (dan `ReplacingMergeTree`, `SummingMergeTree`, `AggregatingMergeTree`), primary key hanyalah **sparse index prefix** (contoh: `ORDER BY (org_id, toDate(event_time))`), sehingga jutaan baris memiliki nilai `PrimaryKeys` yang sama persis! Saat user mengedit 1 sel di grid lalu menekan `Ctrl+S` (yang langsung memanggil `SubmitChanges` tanpa membuka `DmlPreviewModal`!), `ApplyChanges` (`baris 893, 917`) menjalankan:
     ```sql
     ALTER TABLE `db`.`events` UPDATE `status` = ? WHERE `org_id` = ? SETTINGS mutations_sync = 1
     ```
     dan **menimpa/menghapus jutaan baris milik `org_id` tersebut tanpa transaksi/rollback**!
  2. **`SupportsMutations` dihitung tetapi diabaikan**: `clickhouse.go:445` mengisi `structure.SupportsMutations = isMutableClickHouseEngine(engine.String)`, tetapi field ini **tidak pernah dipakai** di `ApplyChanges`, `App.tsx`, maupun `DataGrid.tsx`. Akibatnya tabel non-MergeTree (mis. `Distributed`, `Log`, `TinyLog`, `Kafka`, `View`, `Dictionary`) tidak dicegah dengan benar sebelum mutasi dikirim.
  3. **Mutasi berat tetap jalan di server setelah timeout 30 detik**: `SubmitChanges` (`query_service.go:557`) memakai `context.WithTimeout(..., 30*time.Second)`. Pada tabel MergeTree besar, `ALTER TABLE ... UPDATE/DELETE` menulis ulang data part di background server; ketika context 30 detik habis, client mengembalikan error timeout ke user, namun **mutasi di ClickHouse tetap berjalan sampai selesai** tanpa sepengetahuan user!
  4. **Binding `?` merusak `DateTime64` dan tipe kompleks (`Array`, `Map`, `Tuple`, `UUID`, `Int64` > 2^53)**: Di `clickhouse-go` (`bind.go:301, 566`), `db.ExecContext(ctx, stmt, vals...)` mengganti `?` secara tekstual di klien dengan skala `Seconds` (`format(tz, Seconds, v)`). Jika nilai dari grid berupa string JSON `"[1,2]"` untuk kolom `Array(Int32)`, `?` di-quote sebagai string `'\[1,2\]'` sehingga `UPDATE` / `WHERE` gagal dengan `Type mismatch`. Jika PK bertipe `DateTime64(3)`/`DateTime64(6)` dan dikirim sebagai `time.Time` atau string terpotong (lihat CH-11), presisi sub-detiknya hilang sehingga `WHERE ts = ?` gagal cocok atau mengenai baris lain!
- **Dampak**: Kehilangan atau penimpaan data produksi massal secara permanen saat user mengedit/menghapus satu baris di DataGrid pada tabel MergeTree, mutasi berat tak terpantau setelah timeout, dan error tipe saat menyimpan perubahan kolom `Array`/`Map`/`DateTime64`.
- **Cara reproduksi**:
  1. `CREATE TABLE events (org_id UInt32, msg String) ENGINE = MergeTree ORDER BY org_id;`
  2. `INSERT INTO events VALUES (1, 'row A'), (1, 'row B'), (1, 'row C');`
  3. Buka `events` di DataGrid, ubah `'row A'` menjadi `'edited'` pada baris pertama saja, tekan `Ctrl+S`.
  4. Reload tabel → **ketiga baris** berubah menjadi `'edited'`!
- **Langkah perbaikan**:
  1. Di `ApplyChanges` (`clickhouse.go:819`), ambil informasi engine dan tipe kolom dari `system.tables` + `system.columns` sekali di awal bila terdapat operasi `update` atau `delete`:
     - Jika `!isMutableClickHouseEngine(engine)` dan ada `update`/`delete`, kembalikan error jelas: `fmt.Errorf("table %s.%s uses engine %s which does not support row UPDATE/DELETE mutations", targetDB, table, engine)`.
     - Bangun ekspresi parameter terketik berdasarkan tipe kolom di `system.columns`, misalnya `CAST(? AS <ColType>)` (setelah memvalidasi `<ColType>` berasal dari `system.columns`, bukan input user!), atau parse JSON array/map untuk tipe `Array(...)` / `Map(...)` / `Tuple(...)`.
  2. Tambahkan **preflight uniqueness guard** di `ApplyChanges` untuk setiap `update`/`delete`:
     - Sebelum mengeksekusi mutasi, jalankan `SELECT count() FROM <prefix> WHERE <whereClause>` dengan batas waktu singkat:
       - Jika `count == 0`, kembalikan error bahwa baris target tidak ditemukan (jangan diam-diam menganggap `ra = 1` seperti di `clickhouse.go:899-901`!).
       - Jika `count > 1`, **tolak mutasi** dengan error: `fmt.Errorf("unsafe ClickHouse mutation aborted: WHERE clause on sorting key matched %d rows (expected 1); include all distinguishing columns or run explicit ALTER TABLE ... UPDATE/DELETE in SQL Worksheet", count)`.
     - Di frontend (`DataGrid.tsx`), untuk `driver === 'clickhouse'`, sertakan seluruh kolom skalar (bukan hanya `primaryKeys`) ke dalam `RowChange.PrimaryKey` saat menyusun `update`/`delete` agar baris ber-sorting-key sama tetap terbedakan semaksimal mungkin, **serta** selalu paksa pembukaan `DmlPreviewModal` sebelum eksekusi `update`/`delete` ClickHouse (jangan bypass konfirmasi pada `Ctrl+S`).
  3. Di `DataGrid.tsx` dan `App.tsx`, baca `structure.supportsMutations`: nonaktifkan edit/hapus sel pada tabel ClickHouse yang `supportsMutations === false` (mis. `View`, `MaterializedView`, `Dictionary`, `Distributed`, `Log`, `Kafka`).
  4. Untuk operasi `delete` pada ClickHouse ≥ 23.3, gunakan lightweight delete `DELETE FROM <prefix> WHERE <where>` (mengatur mask `_row_exists = 0` tanpa menulis ulang seluruh data part seketika), dengan fallback ke `ALTER TABLE ... DELETE` bila tidak didukung.
- **Test yang harus ditambah**:
  - Unit test `TestBuildTypedClickHouseCastExpr`: memastikan kolom `DateTime64(6, 'UTC')`, `Array(Int32)`, `UUID`, `UInt64` menghasilkan ekspresi parameter yang tepat dan aman.
  - Integration test `TestClickHouseApplyChangesAbortsNonUniqueKey`: tabel `MergeTree ORDER BY org_id` berisi 2 baris `(1, 'a')` dan `(1, 'b')` → `ApplyChanges` dengan `PrimaryKey: {"org_id": 1}` mengembalikan error `matched 2 rows` dan data tetap utuh (`'a'`, `'b'`). Ketika seluruh kolom dikirim `PrimaryKey: {"org_id": 1, "msg": "a"}`, hanya 1 baris yang berubah.
  - Integration test `TestClickHouseApplyChangesRejectsViewAndLogEngine`: `ApplyChanges` update pada engine `TinyLog` mengembalikan error engine tidak mendukung mutasi.
- **Kriteria selesai**:
  - [ ] Mengedit/menghapus baris yang `WHERE`-nya cocok dengan > 1 baris ditolak sebelum mutasi berjalan.
  - [ ] `Ctrl+S` pada DataGrid ClickHouse yang memiliki `update`/`delete` selalu menampilkan preview peringatan mutasi terlebih dahulu.
  - [ ] Tabel ber-engine non-mutable (`Log`, `Distributed`, `Kafka`, `View`, `Dictionary`) tidak bisa diedit selnya di grid.

---

### CH-04 — Designer `CreateTableModal` mengubah tipe case-sensitive menjadi UPPERCASE saat ALTER, membuang `CODEC`/`DEFAULT`, dan membungkus `Array`/`JSON` ke `Nullable(...)` yang tidak valid saat CREATE

- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - `frontend/src/components/modals/CreateTableModal.tsx:518-530` (`parseColumnType`)
  - `frontend/src/components/modals/CreateTableModal.tsx:1288-1329` (`generateAlterSql`, cabang `driver === 'clickhouse'`)
  - `frontend/src/components/modals/CreateTableModal.tsx:1805-1839` (generator CREATE `driver === 'clickhouse'`)
  - `frontend/src/components/modals/CreateTableModal.tsx:2069-2088, 2243-2258` (mapping Edit Table & `handleAddColumn`)
- **Masalah**:
  1. **Tipe ClickHouse di-UPPERCASE saat mode Edit Table**: Saat modal Edit Table memuat struktur tabel (`baris 2070`), semua driver memakai `parseColumnType(col.dataType)` yang memanggil `.toUpperCase()` (`baris 524, 529`). Tipe asli `UInt64`, `FixedString(16)`, `DateTime64(3, 'UTC')`, `Nullable(String)`, `LowCardinality(Nullable(String))` berubah menjadi `dataType = "UINT64"`, `"FIXEDSTRING"`, `"DATETIME64"`, `"NULLABLE"` (dengan `lengthOrValues = "String"`!), dan `"LOWCARDINALITY"` (dengan `lengthOrValues = "Nullable(String)"`). Begitu user mengubah panjang atau tipe di UI (`baris 1306-1323`), modal menghasilkan:
     ```sql
     ALTER TABLE `default`.`t` MODIFY COLUMN `code` FIXEDSTRING(32);
     ```
     yang langsung ditolak ClickHouse (`Code: 50. DB::Exception: Unknown data type family: FIXEDSTRING. Maybe you meant: ['FixedString']`)!
  2. **`MODIFY COLUMN` menghapus `DEFAULT`/`MATERIALIZED`/`CODEC`/`COMMENT` & mengabaikan perubahan `Nullable`**: Di `baris 1314-1324`, cabang `clickhouse` hanya membandingkan `baseType` dan `lengthOrValues`. Mengubah checkbox `NOT NULL` (`isNotNull`), mengubah `Default`, atau mengubah `Comment` **diabaikan total** (menghasilkan `-- No changes detected`). Sebaliknya jika tipe berubah, `MODIFY COLUMN col <colType>` ditulis tanpa mempertahankan `DEFAULT` dan `CODEC` asli sehingga atribut kolom hilang di server.
  3. **CREATE TABLE membungkus `Array(...)` dan `JSON` dengan `Nullable(...)` ilegal**: Saat user menekan "Add Column" (`baris 2243-2254`), `isNotNull` bernilai `false`. Jika user memilih `Array(String)` atau `JSON` dari dropdown (`baris 327`), `baris 1815-1820` menghasilkan `Nullable(Array(String))` atau `Nullable(JSON)`. ClickHouse melarang tipe komposit berada di dalam `Nullable` (`Code: 43: Nested type Array(String) cannot be inside Nullable type`).
  4. **Pencocokan kolom memakai `.toLowerCase()` (`baris 1294, 1304`)**: Identifier kolom ClickHouse bersifat case-sensitive (`EventID` ≠ `eventid`).
- **Dampak**: Fitur Edit Table dan Create Table dengan kolom `Array`/`JSON`/`FixedString`/`DateTime64`/`LowCardinality` gagal dijalankan atau merusak definisi kolom yang ada.
- **Cara reproduksi**:
  1. Buka **New Table** pada koneksi ClickHouse → klik **Add Column** → pilih tipe `Array(String)` atau `JSON` → SQL preview berisi `` `col_2` Nullable(Array(String)) `` → klik Execute → gagal `Nested type Array(String) cannot be inside Nullable type`.
  2. Buat tabel `CREATE TABLE t (id UInt64, code FixedString(10) CODEC(ZSTD(1))) ENGINE = MergeTree ORDER BY id;` → klik kanan **Edit Table Structure** → ubah panjang `code` menjadi `20` → SQL preview berisi ``MODIFY COLUMN `code` FIXEDSTRING(20)`` → gagal `Unknown data type family: FIXEDSTRING` (dan `CODEC(ZSTD(1))` hilang).
- **Langkah perbaikan**:
  1. Tambahkan parser & builder tipe khusus ClickHouse di `CreateTableModal.tsx` (ekspor agar bisa diuji Vitest):
     ```ts
     export function canClickHouseTypeBeNullable(chType: string): boolean {
       const t = chType.trim();
       return !/^(?:Array|Map|Tuple|Nested|JSON|Object|Dynamic|Variant|AggregateFunction|SimpleAggregateFunction|Point|Ring|Polygon|MultiPolygon|LineString|MultiLineString)\b/i.test(t);
     }

     export function parseClickHouseColumnType(raw: string): {
       baseType: string;
       lengthOrValues: string;
       isLowCardinality: boolean;
       isNullable: boolean;
     }
     ```
     Aturan `parseClickHouseColumnType`:
     - Jangan pernah memanggil `.toUpperCase()` atau `.toLowerCase()` pada nama tipe!
     - Kupas `LowCardinality(...)` lalu `Nullable(...)` secara berimbang.
     - Hanya pecah `lengthOrValues` untuk tipe skalar berparameter (`FixedString`, `Decimal`, `Decimal32`, `Decimal64`, `Decimal128`, `Decimal256`, `DateTime`, `DateTime64`, `Time64`, `Enum8`, `Enum16`); biarkan `Array(...)`, `Map(...)`, `Tuple(...)` utuh sebagai `baseType`.
  2. Buat helper `buildClickHouseColumnType(col)` yang merakit kembali `LowCardinality(Nullable(T))` / `Nullable(T)` / `LowCardinality(T)` / `T` hanya bila `canClickHouseTypeBeNullable(T)` bernilai `true`.
  3. Di `mappedCols` (`baris 2069-2087`), bila `driver === 'clickhouse'`, pakai `parseClickHouseColumnType(col.dataType)` dan simpan `codec: col.codec || ''` serta `defaultKind: col.defaultKind || ''`.
  4. Di `generateAlterSql` (`baris 1288-1329`):
     - Gunakan pencocokan kolom case-sensitive `o.name === col.originalName`.
     - Bandingkan tipe utuh hasil `buildClickHouseColumnType(col)` dengan `origMatch.dataType` secara case-sensitive, ditambah diff `defaultValue`, `comment`, dan `codec`.
     - Saat menghasilkan `MODIFY COLUMN`, sertakan kembali `DEFAULT`/`MATERIALIZED`/`ALIAS`, `CODEC`, dan `COMMENT` yang masih aktif agar tidak terhapus oleh ClickHouse; bila `defaultValue` dikosongkan dari yang tadinya ada, hasilkan `ALTER TABLE ... MODIFY COLUMN col REMOVE DEFAULT;`.
     - Dukung perubahan komentar tabel: `ALTER TABLE ${chTarget} MODIFY COMMENT ${quoteMySqlString(tableComment)};`.
- **Test yang harus ditambah** (Vitest, file baru `frontend/src/components/modals/__tests__/clickhouseTableModal.test.ts`):
  - `parseClickHouseColumnType('LowCardinality(Nullable(FixedString(16)))')` → `{ baseType: 'FixedString', lengthOrValues: '16', isLowCardinality: true, isNullable: true }`.
  - `buildClickHouseColumnType` untuk `Array(String)` dengan `isNotNull: false` → `'Array(String)'` (bukan `Nullable(Array(String))`).
  - `generateAlterSql` untuk tabel dengan `UInt64`, `DateTime64(3, 'UTC')`, `LowCardinality(Nullable(String))`, `Array(Float32)` tanpa perubahan → menghasilkan `-- No changes detected`.
  - `generateAlterSql` mengubah `FixedString(10)` ber-`CODEC(ZSTD(1))` menjadi panjang `20` → menghasilkan ``ALTER TABLE `db`.`t` MODIFY COLUMN `code` FixedString(20) CODEC(ZSTD(1));`` (case `FixedString` terjaga dan `CODEC` tidak hilang).
- **Kriteria selesai**:
  - [ ] Create Table dengan kolom `Array(...)`, `Map(...)`, `Tuple(...)`, dan `JSON` menghasilkan DDL valid tanpa `Nullable(...)`.
  - [ ] Edit Table mempertahankan kapitalisasi tipe ClickHouse (`UInt64`, `FixedString`, `DateTime64`, `LowCardinality`) serta `DEFAULT`/`CODEC`/`COMMENT`.
  - [ ] Seluruh unit test Vitest lulus.

---

### CH-05 — Koneksi TLS/HTTPS/SSH/IPv6/HA rusak (`https without TLS`, `http with TLS specify`, IPv6 tanpa bracket di `dbFor`, gagal parse HA host koma di Go 1.26, SSH HTTP salah ke port 9000, dan UI tanpa opsi protokol)

- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - `internal/manager/session_manager.go:566-664` (`createDriver`, `case "clickhouse"`)
  - `internal/manager/session_manager.go:708-746` (`resolveSSHRemoteTarget`)
  - `internal/manager/session_manager.go:970-1056` (`buildHTTPDriverTLSConfig`)
  - `internal/driver/clickhouse/clickhouse.go:40-61, 67-88, 110-116` (`openPool`, `NewClickHouseDriverWithTLS`, `dbFor`)
  - `frontend/src/components/modals/ConnectionDialog.tsx:282-287, 359-421, 775-850`
- **Masalah** (Seluruh poin telah diverifikasi pada `clickhouse-go/v2@v2.51.0` dan Go 1.26):
  1. **Skema `https://` gagal tanpa `?secure=true`**: Jika user mengisi `Host = "https://xyz.clickhouse.cloud:8443"` atau memilih `Port = 8443` dengan `SSLMode = "disable"` (default di `ConnectionDialog.tsx:286`), `session_manager.go:568-589, 630-664` membentuk URL `https://.../default` tanpa parameter `secure=true`. Di `clickhouse_options.go:417-420`, `ParseDSN` langsung gagal dengan: `clickhouse [dsn parse]: https without TLS`.
  2. **Port `8123` + SSL aktif gagal**: Jika user memakai `Port = 8123` (tanpa `cfg.Protocol = "http"`) dan menyalakan `SSLMode = "require"` / `"verify-full"`, `baris 628-629` memilih `scheme = "http"` sementara `baris 651` menambahkan `secure=true`. `ParseDSN` (`clickhouse_options.go:412-415`) menolak dengan: `clickhouse [dsn parse]: http with TLS specify`.
  3. **IPv6 gagal di `dbFor` karena `fmt.Sprintf("%s:%d", host, port)`**: `session_manager.go:636` menyusun host tanpa `net.JoinHostPort`. Untuk host `::1`, terbentuk `clickhouse://::1:9000/default`. Saat user mengklik database selain `default` di Explorer, `dbFor` (`clickhouse.go:110`) memanggil `net/url.Parse(c.connStr)` yang gagal di Go 1.26: `invalid port "::1:9000" after host`.
  4. **DSN multi-host HA (`host1:9000,host2:9000`) gagal di `dbFor` & `session_manager.go`**: `net/url.Parse` di `clickhouse.go:74, 110` dan `session_manager.go:569` menolak tanda koma di `Host` pada Go 1.26 (`invalid port ":9000,host2:9000" after host`), sehingga failover multi-host ClickHouse tidak bisa berpindah database dan gagal menerapkan SSH/TLS/readonly.
  5. **TLS + SSH Tunnel pada URI `clickhouse://host:9440?secure=true` gagal verifikasi SNI/hostname**: Ketika `cfg.SSLMode == "disable"` namun URI memiliki `?secure=true` dan `cfg.SSHEnabled == true`, `buildHTTPDriverTLSConfig` (`baris 971`) mengembalikan `nil` karena skema bukan `https://`. `u.Host` diubah menjadi `127.0.0.1:<localPort>`, lalu `fromDSN` membuat `tls.Config` kosong yang memverifikasi sertifikat server terhadap `127.0.0.1`, bukan hostname asli!
  6. **SSH Tunnel pada protokol HTTP tanpa port eksplisit meneruskan ke port 9000**: `resolveSSHRemoteTarget` (`baris 738-739`) selalu memakai port `9000` saat `cfg.Port <= 0`, mengabaikan `cfg.Protocol == "http"` (seharusnya `8443` bila SSL aktif, atau `8123` bila non-SSL).
  7. **Header `X-ClickHouse-SSL-Certificate-Auth: on` tak sengaja terkirim pada HTTPS tanpa password**: Di `conn_http.go:123-130`, bila `opt.TLS != nil`, `Username != ""`, dan `Password == ""`, `clickhouse-go` otomatis mengirim header `X-ClickHouse-SSL-Certificate-Auth: on`! Jika user terhubung via HTTPS ke user ClickHouse tanpa password (tanpa mTLS client cert), server menolak login karena mencari user berbasis CN sertifikat TLS!
  8. **UI `ConnectionDialog.tsx` tidak memiliki kontrol `Protocol` (`native` vs `http`) dan menghapus field `protocol` saat edit**: `store.ConnectionConfig.Protocol` ada di backend (`connections_repo.go:40`), tetapi `ConnectionDialog.tsx:365-420` tidak menampilkannya, tidak mengirimkannya di `buildConnectionPayload()`, dan tidak meng-auto-set port `8443`/`9440` + `sslMode = 'verify-full'` saat user menempelkan URL `https://` / `clickhouse://...?secure=true` (saat ini `baris 795` hanya melakukannya untuk `qdrant` dan `elasticsearch`).
- **Dampak**: Koneksi ke ClickHouse Cloud (port `8443` HTTPS atau `9440` Native TLS), server IPv6, cluster HA multi-host, dan HTTP via SSH tunnel gagal terhubung.
- **Cara reproduksi**:
  1. Buka New Connection → pilih **ClickHouse** → isi Host `https://play.clickhouse.com:8443`, User `explorer`, Password kosong, biarkan tab SSL default (`disable`) → klik **Test Connection** → gagal `clickhouse [dsn parse]: https without TLS`.
  2. Isi Host `::1`, Port `9000` → buka database `system` di Explorer → `dbFor("system")` gagal `invalid port "::1:9000" after host`.
- **Langkah perbaikan**:
  1. Ekstrak fungsi `buildClickHouseDSNAndTLS(cfg store.ConnectionConfig, host string, port int) (dsn string, tlsCfg *tls.Config, err error)` di `internal/manager/session_manager.go`:
     - Gunakan `churl.Parse` (`github.com/ClickHouse/clickhouse-go/v2/lib/churl`) untuk mem-parsing input URI (`clickhouse://`, `clickhouses://`, `http://`, `https://`), jangan `net/url.Parse`. Dukung juga skema `clickhouses://` (konvensi umum Native+TLS → ubah ke `clickhouse://` + `wantTLS = true`).
     - Tentukan `wantTLS` dari: `cfg.SSLMode` bukan `""`/`"disable"`/`"disabled"`, **atau** skema URI `https`/`clickhouses`, **atau** query URI `secure=true`/`1`, **atau** `origPort == 8443 || origPort == 9440` (kecuali user eksplisit memilih `disable` pada port kustom).
     - Tentukan protokol HTTP vs Native: HTTP bila `strings.EqualFold(cfg.Protocol, "http")` atau skema URI `http`/`https` atau (`cfg.Protocol == ""` dan `origPort == 8123 || origPort == 8443`). Jika HTTP + `wantTLS`, paksa `scheme = "https"` dan `q.Set("secure", "true")`; jika HTTP tanpa `wantTLS`, paksa `scheme = "http"` dan `q.Del("secure")`. Jika Native + `wantTLS`, paksa `scheme = "clickhouse"` dan `q.Set("secure", "true")`.
     - Selalu gunakan `net.JoinHostPort(host, strconv.Itoa(port))` untuk host tunggal (aman untuk IPv6 `[::1]:9000`).
     - Bila `wantTLS` aktif, bangun `tlsCfg` melalui helper TLS (validasi juga `(certPath == "") != (keyPath == "")` → error eksplisit, dan isi `tlsCfg.ServerName = origHost` saat `cfg.SSHEnabled`).
     - Untuk kasus protokol HTTP + `wantTLS` + `cfg.Password == ""` dan `cfg.SSLCertPath == ""`: set `opts.HttpHeaders["X-ClickHouse-SSL-Certificate-Auth"] = "off"` di `openPool` agar `clickhouse-go` tidak memaksa autentikasi sertifikat klien pada akun tanpa password (mis. `play.clickhouse.com`).
  2. Di `resolveSSHRemoteTarget` (`session_manager.go:738-739`), bila `remotePort <= 0` untuk `clickhouse`:
     - Jika `strings.EqualFold(cfg.Protocol, "http")`: pilih `8443` bila SSL aktif, selain itu `8123`.
     - Jika Native: pilih `9440` bila SSL aktif, selain itu `9000`.
  3. Di `internal/driver/clickhouse/clickhouse.go:74, 110`, ganti `url.Parse` dengan `chdriver.ParseDSN(c.connStr)`: di `dbFor(database)`, clone `*chdriver.Options` hasil `ParseDSN`, ubah `opts.Auth.Database = database`, pasang `opts.TLS = c.tlsCfg`, dan panggil `chdriver.OpenDB(opts)` langsung! Ini menghilangkan ketergantungan pada `net/url.Parse` di `dbFor` sehingga IPv6 dan multi-host HA bekerja mulus.
  4. Di `frontend/src/types/domain.ts` dan `ConnectionDialog.tsx`:
     - Tambahkan field `protocol?: 'native' | 'http'` ke `ConnectionConfig` dan sertakan di `buildConnectionPayload()`.
     - Tampilkan selector **Protocol**: `Native TCP (9000 / 9440)` vs `HTTP / HTTPS (8123 / 8443)` serta tombol preset **ClickHouse Cloud (HTTPS 8443 / Native TLS 9440)** di `ConnectionDialog.tsx`.
     - Perluas auto-detect paste URL (`baris 795`) agar mencakup `driver === 'clickhouse'` untuk `http://`, `https://`, `clickhouse://`, dan `clickhouses://`.
- **Test yang harus ditambah**:
  - `internal/manager/session_manager_test.go`:
    - `TestClickHouseBuildDSN_HTTPSAutoSetsSecure`: input `Host: "https://play.clickhouse.com:8443"`, `SSLMode: "disable"` → DSN memiliki `secure=true`, `tlsCfg != nil`, `chdriver.ParseDSN` sukses.
    - `TestClickHouseBuildDSN_Port8123WithSSLUpgradesSchemeToHTTPS`: input `Host: "ch.example.com"`, `Port: 8123`, `SSLMode: "require"` → skema menjadi `https://` + `secure=true`, `ParseDSN` sukses.
    - `TestClickHouseBuildDSN_IPv6AndMultiHost`: input `Host: "::1"`, `Port: 9000` → `clickhouse://[::1]:9000/default`, lalu panggil `drv.dbFor("system")` → sukses tanpa error; ulangi dengan `clickhouse://n1:9000,n2:9000/default` → `dbFor("system")` sukses.
    - `TestResolveSSHRemoteTarget_ClickHouseHTTP`: `Driver: "clickhouse"`, `Protocol: "http"`, `Port: 0`, `SSLMode: "require"` → `remotePort == 8443`.
- **Kriteria selesai**:
  - [ ] Semua kombinasi Native/HTTP × SSL (`disable`, `require`, `verify-ca`, `verify-full`) × SSH tunnel × IPv6 × multi-host lulus `ParseDSN` dan `dbFor`.
  - [ ] `ConnectionDialog.tsx` memiliki pemilih protokol Native/HTTP, menyimpan `protocol` saat edit, dan mengenali paste URL ClickHouse.

---

### CH-06 — Backup & Restore native SQL menghasilkan dump rusak / berbahaya (`.inner.` MV ikut di-dump, `Kafka`/`Distributed` ikut di-SELECT/INSERT, paging `OFFSET` tanpa `ORDER BY` duplikat/hilang baris, nama DB sumber tertanam di DDL)

- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - `internal/services/schema_backup_service.go:1034-1039, 1490-1493`
  - `internal/services/backup_tools.go:701-1045` (`backupDatabaseNativeSQL`), `1049-1149` (`restoreDatabaseNativeSQL`)
- **Masalah**:
  1. **Paging `LIMIT 2000 OFFSET N` tanpa `ORDER BY` merusak konsistensi data & O(N²)**: `backupDatabaseNativeSQL` (`backup_tools.go:890-979`) mengambil data per halaman 2.000 baris dengan `SELECT * FROM tbl` + `Offset`. Di ClickHouse, eksekusi `SELECT *` multi-thread tanpa `ORDER BY` mengembalikan blok dalam urutan **non-deterministik** antar query! Akibatnya halaman ke-2 (`OFFSET 2000`) bisa mengulang baris dari halaman ke-1 dan melewatkan baris lain — file backup kehilangan data dan berisi duplikat tanpa satu pun pesan error!
  2. **Shadow table `.inner.` / `.inner_id.` ikut di-dump**: `ListObjects` mengembalikan tabel penyimpanan internal Materialized View sebagai `Type: "table"`, `IsInternal: true`. Karena `backupDatabaseNativeSQL` tidak mengecek `obj.IsInternal`, tabel `.inner_id.<uuid>` di-dump sebagai `CREATE TABLE` biasa lalu bentrok saat `CREATE MATERIALIZED VIEW` dijalankan ketika restore.
  3. **Tabel engine non-storage (`Kafka`, `RabbitMQ`, `Distributed`, `Buffer`, `Null`, `MySQL`, `PostgreSQL`, `S3Queue`) ikut di-SELECT & INSERT**: Melakukan `SELECT *` pada tabel `Kafka`/`RabbitMQ` saat backup akan **mengonsumsi pesan antrean produksi** atau hang menunggu pesan! Melakukan `INSERT` ke tabel `Distributed` saat restore (bersamaan dengan tabel lokalnya) menggandakan seluruh data!
  4. **Nama database sumber tertanam keras di `create_table_query`**: `system.tables.create_table_query` di ClickHouse selalu berformat `CREATE TABLE <src_db>.<table_name> (...)`. Saat file backup direstore ke database target bernama lain (mis. dari `prod` ke `staging`), `DROP TABLE IF EXISTS \`users\`;` dijalankan di `staging`, lalu `CREATE TABLE prod.users (...)` justru gagal `Table prod.users already exists` atau merusak database `prod`!
  5. **Format literal SQL salah untuk tipe ClickHouse**: `backup_tools.go:650-668` (`formatSQLValue`) memanggil `escapeSQLString` pada semua tipe non-primitif sehingga `Array`, `Map`, `Tuple`, `Point` ditulis sebagai string `'...'` yang gagal di-INSERT kembali ke kolom bertipe `Array`/`Map`/`Tuple` (ditambah bug CH-02 pada `Int128` dan `LowCardinality(Nullable)`).
  6. **Dictionaries dan SQL Functions tidak ikut di-backup**: `backup_tools.go:752-768` mengabaikan objek bertipe `dictionary` dan `function`.
- **Dampak**: Backup ClickHouse diam-diam korup (baris hilang/ganda), tidak bisa direstore ke database baru maupun database kosong, dan berbahaya bila dijalankan pada database yang memiliki tabel `Kafka`/`Distributed`.
- **Cara reproduksi**:
  1. Buat database `src` berisi tabel `t (id UInt64, tags Array(String)) ENGINE = MergeTree ORDER BY id`, masukkan data `INSERT INTO src.t VALUES (1, ['a','b'])`, dan buat Materialized View `CREATE MATERIALIZED VIEW src.mv ENGINE = MergeTree ORDER BY id AS SELECT * FROM src.t`.
  2. Jalankan **Backup Database** pada `src`, lalu **Restore Database** ke database kosong `dst`.
  3. Restore gagal pada `.inner_id.*` / membuat tabel di `src` alih-alih `dst`, dan `INSERT` gagal karena `['a','b']` ditulis sebagai string literal.
- **Langkah perbaikan**:
  1. Buat file baru `internal/driver/clickhouse/dump.go` dengan method `func (c *ClickHouseDriver) DumpSQL(ctx context.Context, database string, w io.Writer, opts ClickHouseDumpOptions) error`:
     - Ambil daftar objek dari `system.tables` + `system.functions`:
       - Lewati semua objek dengan `strings.HasPrefix(name, ".inner.") || strings.HasPrefix(name, ".inner_id.")`.
       - Klasifikasikan engine yang **tidak boleh di-dump datanya** (`isClickHouseDataBearingEngine(engine) bool == false` untuk `View`, `MaterializedView`, `Dictionary`, `Distributed`, `Buffer`, `Null`, `Set`, `Join`, `URL`, `File`, `Kafka`, `RabbitMQ`, `NATS`, `S3Queue`, `MySQL`, `PostgreSQL`, `MongoDB`, `Redis`, `SQLite`, `JDBC`, `ODBC`, `Executable`, `Loop`).
     - Untuk DDL setiap tabel/view/MV/dictionary: tulis ulang header `CREATE [MATERIALIZED] TABLE|VIEW|DICTIONARY <src_db>.<name>` menjadi `CREATE ... <name>` tanpa kualifier database sumber (gunakan parser token awal sederhana yang melewati `CREATE`, `OR REPLACE`, `TABLE`/`VIEW`/`MATERIALIZED VIEW`/`DICTIONARY`, `IF NOT EXISTS`, lalu menghapus prefix `<src_db>.` sebelum `<name>` — dan lakukan hal serupa pada klausa `TO <src_db>.<target>` bila target berada di database yang sama).
     - Urutan penulisan DDL: (1) SQL Functions (`CREATE FUNCTION IF NOT EXISTS ...`), (2) Dictionaries, (3) Tables biasa, (4) Data tabel (hanya `mode != "schema_only"` dan engine penyimpan data), (5) Views & Materialized Views (untuk MV dengan inner table tanpa `TO`, bila `mode == "full"`, ekspor isi MV atau `.inner` lewat `INSERT INTO <mv_name>` setelah MV dibuat tanpa `POPULATE`).
     - Untuk **Data tabel**: jangan pernah memakai paging `OFFSET` atau `formatSQLValue` Go! Jalankan **satu** query streaming langsung dari ClickHouse:
       - Ambil daftar kolom yang **bukan** `MATERIALIZED`, `ALIAS`, atau `EPHEMERAL` (`SELECT name FROM system.columns WHERE database = ? AND table = ? AND default_kind NOT IN ('MATERIALIZED', 'ALIAS', 'EPHEMERAL') ORDER BY position`).
       - Stream hasil `SELECT <cols> FROM <db>.<table> FORMAT Values` (atau melalui koneksi HTTP/Native `FORMAT TabSeparated` / batch `Values` per 1.000 baris) sehingga ClickHouse sendiri yang memformat literal `Array`, `Map`, `Tuple`, `Decimal256`, `Int256`, `DateTime64(9)`, `FixedString` (`\0`), `UUID`, dan `Enum` secara 100% lossless!
  2. Di `schema_backup_service.go:1034-1039`, panggil `chDrv.DumpSQL(...)` menggantikan `backupDatabaseNativeSQL`.
  3. Di `restoreDatabaseNativeSQL` (`backup_tools.go:1103-1113`), periksa juga `res.Error != ""` (bukan hanya `execErr != nil`, karena `ExecuteStatementsWithDialect` dapat mengembalikan `execErr == nil` dengan `res.Error != ""` pada kegagalan statement ke-2 dst.!).
- **Test yang harus ditambah**:
  - Unit test di `internal/driver/clickhouse/dump_test.go`:
    - `TestStripSourceDatabaseFromCreateDDL`: `CREATE TABLE prod.events (...)` → `CREATE TABLE \`events\` (...)`; `CREATE MATERIALIZED VIEW prod.mv TO prod.agg AS SELECT ...` → `CREATE MATERIALIZED VIEW \`mv\` TO \`agg\` AS SELECT ...`.
    - `TestIsDataBearingEngine`: `MergeTree`, `ReplacingMergeTree`, `TinyLog`, `Memory` → `true`; `Kafka`, `Distributed`, `Null`, `Buffer`, `PostgreSQL`, `View`, `MaterializedView`, `Dictionary` → `false`.
  - Integration test `TestClickHouseDumpAndRestoreRoundTrip`: dump database `src` berisi tabel `MergeTree` dengan kolom `Array(String)`, `Map(String, UInt64)`, `Decimal(38, 6)`, `Int128`, `LowCardinality(Nullable(String))`, `DateTime64(9)`, kolom `MATERIALIZED`, sebuah `Dictionary`, dan sebuah `MaterializedView`, lalu restore ke database `dst` → jumlah baris dan seluruh nilai di `dst` identik 100%, serta `src` tidak tersentuh.
- **Kriteria selesai**:
  - [ ] Backup tidak menggunakan `OFFSET` paging dan tidak menyentuh data tabel `Kafka`/`Distributed`.
  - [ ] Restore ke database dengan nama berbeda berhasil tanpa menyentuh database asal.
  - [ ] Tabel dengan `Array`/`Map`/`Tuple`/`Int128`/`LowCardinality(Nullable)`/MV/Dictionary berhasil di-backup dan di-restore secara utuh.

---

### CH-07 — `wrapSelectForPaging` gagal membatasi halaman pertama pada CTE `WITH ... SELECT`, komentar awal, newline sebelum `LIMIT`, dan memotong `SETTINGS` di dalam literal/subquery

- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**: Kode bersama `internal/driver/executor.go:24-55` (`wrapSelectForPaging`), `executor.go:284` (`ExecuteStatementsWithDialect`)
- **Masalah**:
  1. **CTE `WITH ... SELECT` dan query berkomentar tidak mendapat `LIMIT` halaman 1**: Di `executor.go:36-43`, `wrapSelectForPaging` menolak semua statement yang tidak diawali persis `"SELECT"` (tanpa `StripLeadingComments`, sehingga `-- komentar\nSELECT * FROM logs` langsung ditolak!) dan menolak semua statement yang mengandung `--` atau `/*` di mana pun, serta menolak semua CTE `WITH ... SELECT ...`. Di ClickHouse, tabel log/analitik lazim berukuran ratusan juta hingga miliaran baris; gagal memasang `LIMIT 101` membuat server memproses dan men-stream seluruh tabel!
  2. **Deteksi `LIMIT`/`OFFSET`/`FORMAT`/`WITH TOTALS` gagal pada newline atau tab**: Baris `39` dan `284` mencari substring dengan spasi ASCII `" LIMIT "`, `" OFFSET "`, `" FORMAT "`, `" WITH TOTALS"`. Jika user menulis `SELECT *\nFROM logs\nLIMIT 50` (`\nLIMIT `), substring tidak cocok sehingga query dibungkus ganda atau `offset` tidak di-reset!
  3. **Pemotongan `SETTINGS` (`baris 47-50`) merusak query yang punya kata `SETTINGS` di string atau subquery**: `strings.LastIndex(upper, " SETTINGS ")` memotong pada kemunculan terakhir tanpa memeriksa apakah berada di dalam `'string SETTINGS literal'`, komentar, atau di dalam kurung subquery `(SELECT * FROM t SETTINGS max_threads = 1)`.
  4. **Pembungkusan derived table gagal pada nama kolom duplikat**: `SELECT * FROM (SELECT a.id, b.id FROM a JOIN b ON ...) AS dhub_page LIMIT 101` gagal karena kolisi nama kolom di subquery, lalu fallback di `executor.go:349-358` menjalankan ulang query asli **tanpa `LIMIT` sama sekali**!
- **Dampak**: Worksheet hang, lonjakan memori/jaringan besar, atau error `Memory limit (for query) exceeded` di ClickHouse saat user menjalankan CTE `WITH ... SELECT` atau query dengan komentar tanpa menulis `LIMIT`. Akar berada di kode bersama, lihat `plan_shared.md`.
- **Cara reproduksi**:
  1. Jalankan `-- cek sampel\nSELECT * FROM system.numbers;` di SQL Worksheet ClickHouse → `wrapSelectForPaging` mengembalikan `ok = false` karena ada `--`, sehingga `SELECT * FROM system.numbers` (tak terbatas!) dikirim tanpa `LIMIT 101`!
  2. Jalankan `SELECT 'foo SETTINGS bar' AS msg FROM system.one;` → `wrapSelectForPaging` memotong string di tengah menjadi `SELECT * FROM (SELECT 'foo) AS dhub_page LIMIT 101 SETTINGS bar' AS msg FROM system.one` → **Syntax error**!
- **Langkah perbaikan** (koordinasikan di `executor.go`, lihat `plan_shared.md`):
  1. Buat helper `appendLimitClickHouse(stmt string, limit, offset int) (string, bool)` yang memakai `sanitizeSQLFlags(trimmed, "clickhouse")` (mirip `appendLimitMySQL` di `executor.go:75-130`, namun mengizinkan komentar biasa selama bukan line comment di baris paling akhir tanpa `\n` sebelum kita menyisipkan `\nLIMIT ...`):
     - Scan token level-0 (di luar tanda kurung `depth == 0`, string, backtick, dan komentar).
     - Terima statement bila kata pertama adalah `SELECT` atau `WITH` (dan untuk `WITH`, pastikan terdapat token top-level `SELECT` dan bukan `INSERT`).
     - Tolak (`return "", false`) bila di level-0 sudah ada token `LIMIT`, `OFFSET`, `FETCH`, `FORMAT`, `INTO` (`INTO OUTFILE`), atau `TOTALS` (`WITH TOTALS`).
     - Jika terdapat token `SETTINGS` di level-0 paling akhir, sisipkan `LIMIT <limit+1> [OFFSET <offset>]` **tepat sebelum** posisi klausa `SETTINGS` level-0 tersebut (dengan newline di depannya bila baris sebelumnya berakhiran line comment); bila tidak ada `SETTINGS`, tempelkan `\nLIMIT <limit+1> [OFFSET <offset>]` di akhir statement.
  2. Menempelkan `LIMIT` langsung di level-0 tanpa `SELECT * FROM (...) AS dhub_page` sekaligus menjaga `FINAL`, `PREWHERE`, `SAMPLE`, `ARRAY JOIN`, `ORDER BY ... WITH FILL`, dan kolom bernama sama hasil `JOIN` tetap bekerja tanpa error!
- **Test yang harus ditambah** (`internal/driver/executor_test.go`, lihat `plan_shared.md`):
  - `WITH cte AS (SELECT 1) SELECT * FROM cte` → ditempeli `LIMIT 101`.
  - `-- header\nSELECT * FROM system.numbers` → ditempeli `LIMIT 101` (tidak full scan `system.numbers`!).
  - `SELECT 'a SETTINGS b' FROM t` → `SELECT 'a SETTINGS b' FROM t\nLIMIT 101` (string tidak terpotong!).
  - `SELECT * FROM (SELECT * FROM t SETTINGS max_threads = 2) sub` → `SETTINGS` di dalam kurung tidak dipindahkan keluar.
  - `SELECT * FROM t FINAL PREWHERE x = 1 SETTINGS max_threads = 4` → `SELECT * FROM t FINAL PREWHERE x = 1 LIMIT 101 SETTINGS max_threads = 4`.
  - `SELECT *\nFROM t\nLIMIT 5` → `ok == false` (tidak ditambah `LIMIT` kedua).
- **Kriteria selesai**:
  - [ ] `-- comment\nSELECT * FROM system.numbers` selesai instan (< 100 ms) dengan 100 baris di UI.
  - [ ] Literal string atau subquery yang mengandung kata `SETTINGS` tidak lagi rusak oleh pembungkus halaman.
  - [ ] Semua kasus unit test di atas lulus.

---

### CH-08 — `VectorSearchPanel` pada tabel ClickHouse menghasilkan SQL PostgreSQL (`pgvector` `<=>` dan `::vector`) yang selalu error

- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**:
  - `internal/driver/clickhouse/clickhouse.go:330-332` (`rawTypeFromClickHouse`)
  - `frontend/src/utils/driverCapabilities.ts:158` (`supportsVectorSearch: true`)
  - `frontend/src/components/grid/VectorSearchPanel.tsx:336-339, 706-1220` (`buildSearchQuery`)
  - `frontend/src/App.tsx:1654-1661, 3547-3593`
- **Masalah**:
  1. `clickhouse.go:330-331` menandai semua kolom `Array(Float32)`, `Array(Float64)`, dan `Array(BFloat16)` dengan `RawType = "vector"`. Begitu user membuka tabel ClickHouse yang punya kolom tersebut di DataGrid, `VectorSearchPanel` muncul otomatis (`VectorSearchPanel.tsx:336-338, 543`).
  2. Di `VectorSearchPanel.tsx:706-1220`, `buildSearchQuery` tidak memiliki cabang `driver === 'clickhouse'`, sehingga jatuh ke generator PostgreSQL `pgvector` (`baris 1122-1220`) dan menghasilkan:
     ```sql
     SELECT *, 1 - ("embedding" <=> '[0.1,0.2,0.3]'::vector) AS score
     FROM "my_table"
     ORDER BY "embedding" <=> '[0.1,0.2,0.3]'::vector
     LIMIT 10;
     ```
     Query ini gagal 100% di ClickHouse karena operator `<=>`/`<->`/`<#>` dan sintaks cast `'...'::vector` adalah milik `pgvector`.
  3. Tombol khusus PostgreSQL di dalam `VectorSearchPanel` (mode `2-Stage`, `Hybrid RRF`, `Sparse`, `Recall Benchmark`, dan tombol **Vector Index** yang membuka `PgVectorIndexModal` di `App.tsx:3569`) ikut muncul pada ClickHouse dan gagal bila diklik.
  4. Toggle **Exclude Vectors** (`App.tsx:1654`) hanya mengecek `effectiveDriver === 'elasticsearch' || effectiveDriver === 'postgres'`, sehingga tidak mengecualikan kolom vektor saat me-reload tabel ClickHouse.
- **Dampak**: Pencarian kemiripan vektor di ClickHouse sama sekali tidak berfungsi walaupun `supportsVectorSearch: true` dideklarasikan di `driverCapabilities.ts`.
- **Cara reproduksi**:
  1. `CREATE TABLE docs (id UInt64, title String, emb Array(Float32)) ENGINE = MergeTree ORDER BY id;`
  2. `INSERT INTO docs VALUES (1, 'hello', [0.1, 0.2, 0.3]);`
  3. Buka tabel `docs` di DataGrid → buka panel **Vector Search** di atas grid → klik **Use Sample Row** → klik **Search** → gagal dengan `DB::Exception: Syntax error: failed at position ... (<=>)`.
- **Langkah perbaikan**:
  1. Di `VectorSearchPanel.tsx` (`buildSearchQuery`), tambahkan cabang `if (driver === 'clickhouse')`:
     - Gunakan `buildQualifiedTablePath('clickhouse', database, schema, tableName)` dan `quoteSqlIdentifier('clickhouse', activeVectorCol)`.
     - Tentukan tipe elemen (`Float32`, `Float64`, atau `BFloat16`) dari `activeVectorMeta?.dataType` dan bentuk ekspresi vektor `CAST(${vecJson} AS Array(${elemType}))`.
     - Petakan metrik ke fungsi jarak native ClickHouse:
       - `cosine`: `cosineDistance(${colQ}, ${vecExpr})` (urutkan `ASC`, atau tampilkan `1 - cosineDistance(...) AS score` dengan `ORDER BY cosineDistance(...) ASC`).
       - `l2`: `L2Distance(${colQ}, ${vecExpr}) AS distance`, `ORDER BY distance ASC`.
       - `l1`: `L1Distance(${colQ}, ${vecExpr}) AS distance`, `ORDER BY distance ASC`.
       - `ip`: `-dotProduct(${colQ}, ${vecExpr}) AS distance`, `ORDER BY distance ASC` (`dotProduct(...) AS score`).
     - Dukung `filter` (`WHERE notEmpty(${colQ}) AND (${cleanFilter})`), `threshold`, dan `LIMIT ${k}` (`OFFSET ${searchOffset}`).
  2. Sembunyikan kontrol khusus PostgreSQL (`pgMode` selain `similarity` / `by_row` versi ClickHouse, `PgVectorIndexModal`, `Recall Benchmark`, GUC `hnsw.ef_search`) saat `driver === 'clickhouse'`.
  3. Di `App.tsx:1654`, tambahkan `effectiveDriver === 'clickhouse'` pada logika `excludeVectorsByTab` (gunakan daftar kolom non-vektor ter-quote backtick).
- **Test yang harus ditambah**:
  - Unit test Vitest (`frontend/src/components/grid/__tests__/vectorSearchClickHouse.test.ts`; ekspor helper murni `buildClickHouseVectorSearchSql`):
    - Metrik `cosine` pada tabel `default.docs` kolom `emb` (`Array(Float32)`) dengan `[0.1, 0.2]` → menghasilkan ``SELECT *, 1 - cosineDistance(`emb`, CAST([0.1,0.2] AS Array(Float32))) AS score FROM `default`.`docs` WHERE notEmpty(`emb`) ORDER BY cosineDistance(`emb`, CAST([0.1,0.2] AS Array(Float32))) ASC LIMIT 10;``.
    - Metrik `l2` + filter `category = 'news'` → menghasilkan `L2Distance(...)` dengan `WHERE notEmpty(\`emb\`) AND (category = 'news')`.
- **Kriteria selesai**:
  - [ ] Pencarian vektor dengan metrik `cosine`, `l2`, `l1`, dan `ip` berhasil dieksekusi di ClickHouse.
  - [ ] Tombol khusus `pgvector` tidak muncul pada koneksi ClickHouse, dan toggle **Exclude Vectors** bekerja.

---

### CH-09 — `DROP MATERIALIZED VIEW` gagal syntax error, objek `dictionary` & `function` hilang dari Database Explorer, dan shadow table `.inner` tampil sebagai tabel biasa

- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**:
  - `frontend/src/components/layout/DatabaseExplorer.tsx:2353-2356, 2383-2385` (`handleDeleteTable`)
  - `frontend/src/components/layout/DatabaseExplorer.tsx:3661-3671, 4949-5050` (pengelompokan dan render node tree)
  - `frontend/src/components/modals/RenameTableModal.tsx:62-68` (`buildRenameCommand`)
  - `internal/driver/clickhouse/clickhouse.go:253-306` (`ListObjects`)
- **Masalah**:
  1. **`DROP MATERIALIZED VIEW` ditolak ClickHouse**: Di `DatabaseExplorer.tsx:2355, 2384`, menghapus Materialized View menghasilkan `DROP MATERIALIZED VIEW \`mv_name\`;`. ClickHouse tidak memiliki sintaks `DROP MATERIALIZED VIEW` — statement yang valid adalah `DROP VIEW \`db\`.\`mv_name\`;` (atau `DROP TABLE`). Selain itu baris `2384` lupa menyertakan kualifier database `${dbPrefix}`.
  2. **Dictionaries & SQL Functions tidak pernah tampil di Explorer**: `ListObjects` (`clickhouse.go:259, 302`) mengembalikan objek dengan `Type: "dictionary"` dan `Type: "function"`, tetapi `DatabaseExplorer.tsx:3661-3671` hanya memfilter `table`, `view`, `materialized_view`, `routine`, `trigger`, `event`, dan `sequence`. Seluruh Dictionary dan SQL UDF lenyap di frontend.
  3. **Tabel internal `.inner.` dan `.inner_id.` tampil bercampur dengan tabel user**: `clickhouse.go:276, 288` mengisi `IsInternal: true` untuk `.inner.*` dan `.inner_id.*`, tetapi `DatabaseExplorer.tsx:3664` tidak memfilternya. Jika user menghapus atau men-truncate `.inner_id.<uuid>`, Materialized View induknya rusak.
  4. **Rename Dictionary memakai `RENAME TABLE`**: `RenameTableModal.tsx:62-68` selalu menghasilkan `RENAME TABLE`, padahal Dictionary ClickHouse memakai `RENAME DICTIONARY db.a TO db.b;` dan View tidak selalu mendukung `RENAME TABLE` bila berupa SQL Function.
- **Dampak**: User tidak dapat menghapus Materialized View dari menu klik kanan, tidak dapat melihat/mengelola Dictionaries maupun SQL Functions yang ada di database, dan terpapar tabel internal `.inner` yang rawan terhapus.
- **Cara reproduksi**:
  1. `CREATE MATERIALIZED VIEW mv ENGINE = MergeTree ORDER BY x AS SELECT number AS x FROM numbers(5);`
  2. Refresh Database Explorer → tabel `.inner_id.<uuid>` muncul di folder `tables`, dan klik kanan **Drop Materialized View** pada `mv` gagal dengan `DB::Exception: Syntax error: failed at position 6 ('MATERIALIZED')`.
  3. `CREATE FUNCTION double_val AS (x) -> x * 2;` → refresh Explorer → `double_val` tidak muncul di mana pun.
- **Langkah perbaikan**:
  1. Di `DatabaseExplorer.tsx:2383-2385`, pisahkan cabang `conn.driver === 'clickhouse'`:
     ```ts
     } else if (conn.driver === 'clickhouse') {
       const dbPrefix = db && db !== 'main' ? `${qMy(db)}.` : '';
       if (obj.type === 'function') {
         sql = `DROP FUNCTION ${qMy(obj.name)};`;
       } else if (obj.type === 'dictionary') {
         sql = `DROP DICTIONARY ${dbPrefix}${qMy(obj.name)};`;
       } else if (obj.type === 'view' || obj.type === 'materialized_view') {
         sql = `DROP VIEW ${dbPrefix}${qMy(obj.name)};`;
       } else {
         sql = `DROP TABLE ${dbPrefix}${qMy(obj.name)};`;
       }
     }
     ```
  2. Di `DatabaseExplorer.tsx:3661-3671`:
     - Saring `!o.isInternal` dari `tables` secara default.
     - Tambahkan `const dictionaries = isRedis ? [] : baseList.filter((o) => o.type === 'dictionary');` dan `const chFunctions = isRedis ? [] : baseList.filter((o) => o.type === 'function');`.
     - Render grup folder `dictionaries (${dictionaries.length})` (klik kiri membuka data `handleTableClick`, klik kanan: `Open Data`, `View Dictionary DDL`, `Reload Dictionary`, `Rename`, `Drop Dictionary`) dan `functions (${chFunctions.length})` (klik kiri membuka definisi DDL dari `SchemaService.GetObjectDDL`, klik kanan: `View Function DDL`, `Copy Name`, `Drop Function`).
  3. Di `RenameTableModal.tsx:62-68`, bila `d === 'clickhouse'`: gunakan `RENAME DICTIONARY` untuk `objectType === 'dictionary'`, dan kembalikan `unsupportedReason` untuk `objectType === 'function'`.
- **Test yang harus ditambah**:
  - Unit test Vitest untuk `buildRenameCommand`: `driver: 'clickhouse', objectType: 'dictionary'` → ``RENAME DICTIONARY `default`.`d1` TO `default`.`d2`;``; `objectType: 'function'` → `sql === null` + `unsupportedReason != null`.
  - Integration/manual verifikasi: buat MV, Dictionary, dan SQL Function → MV bisa di-drop, `.inner_id.*` tersembunyi dari `tables`, Dictionary dan Function tampil di grup masing-masing dan bisa dilihat DDL-nya maupun di-drop.
- **Kriteria selesai**:
  - [ ] Drop Materialized View, View, Dictionary, Function, dan Table di ClickHouse semua menghasilkan SQL valid dan berhasil.
  - [ ] Dictionaries dan SQL Functions tampil di Explorer; shadow table `.inner.`/`.inner_id.` tidak lagi mencemari daftar `tables`.

---

### CH-10 — State sesi worksheet (`SET` & `TEMPORARY TABLE`) hilang antar statement (khususnya di HTTP tanpa `session_id`) dan `CancelExecution` bisa kelaparan koneksi di pool berukuran 4

- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**:
  - `internal/driver/clickhouse/clickhouse.go:56, 596-681` (`openPool`, `Execute`, `CancelExecution`)
  - `internal/services/query_service.go:274-296, 501-515` (`CancelQuery`, `CloseTabSession`)
- **Masalah**:
  1. **`SET` dan `TEMPORARY TABLE` gagal bertahan di Worksheet**: Di `Execute` (`clickhouse.go:636-640`), setiap panggilan mengambil koneksi acak dari pool (`db.Conn(ctx)`) lalu langsung mengembalikannya (`defer conn.Close()`). Lebih parah lagi, pada protokol HTTP (`http://` / `https://`), ClickHouse bersifat stateless kecuali parameter `session_id` dikirim! Karena `ExecuteStatementsWithDialect` mengeksekusi script multi-statement satu per satu (`executor.go:334`), menjalankan `SET max_threads = 2; SELECT getSetting('max_threads');` dalam **satu kali klik Run** di protokol HTTP mengirim dua HTTP request terpisah tanpa `session_id`, sehingga `SET` pada baris pertama langsung hilang sebelum baris kedua dijalankan!
  2. **Pool maksimal 4 koneksi membuat `CancelExecution` gagal saat sibuk**: `openPool` men-set `db.SetMaxOpenConns(4)` (`clickhouse.go:56`). `CancelExecution` (`clickhouse.go:671-679`) memanggil `c.dbFor(entry.db)` lalu `db.ExecContext(cctx, "KILL QUERY WHERE query_id = ?", entry.queryID)` menggunakan pool yang sama! Jika 4 query berat sedang berjalan pada database tersebut, keempat slot pool penuh, sehingga `CancelExecution` memblokir selama 5 detik sampai timeout! Untungnya `query_service.go:289` lalu memanggil `op.cancel()`, tetapi itu terjadi setelah jeda beku 5 detik penuh.
- **Dampak**: User tidak bisa memakai `SET <setting> = ...` atau `CREATE TEMPORARY TABLE` di SQL Worksheet ClickHouse, dan pembatalan query lambat mengalami jeda 5 detik saat 4 query berjalan paralel.
- **Cara reproduksi**:
  1. Hubungkan ke ClickHouse via HTTP (`Port = 8123`), jalankan sekaligus di Worksheet:
     ```sql
     SET max_threads = 1;
     SELECT value FROM system.settings WHERE name = 'max_threads';
     ```
     → Hasil tetap nilai default server (bukan `1`)!
  2. Jalankan `CREATE TEMPORARY TABLE tmp_x (a UInt8); INSERT INTO tmp_x VALUES (1);` → gagal `Table default.tmp_x doesn't exist` di HTTP mode, dan hilang pada klik Run berikutnya di Native mode!
- **Langkah perbaikan**:
  1. Implementasikan `driver.TabSessionDriver` pada `ClickHouseDriver` (dengan pool khusus sesi tab `tabPools` terpisah dari pool metadata `pools` agar pin koneksi tab tidak pernah membuat metadata atau `CancelExecution` kelaparan koneksi):
     - Pada protokol **Native TCP**: gunakan `TabSessionManager.Acquire(ctx, req.TabID, targetDB)` saat `req.TabID != ""` sehingga satu koneksi TCP di-pin per tab sampai tab ditutup (`CloseSession`).
     - Pada protokol **HTTP/HTTPS**: saat `req.TabID != ""`, injeksikan `chdriver.WithSettings(chdriver.Settings{"session_id": "dhub-" + sanitizeID(req.TabID), "session_timeout": 3600})` ke `ctx` sehingga server ClickHouse mempertahankan state sesi HTTP (`SET` dan `TEMPORARY TABLE`) antar statement di tab yang sama!
  2. Di `CancelExecution` (`clickhouse.go:664-681`), gunakan pool kontrol terpisah (atau timeout akuisisi 1.5 detik) sehingga `KILL QUERY WHERE query_id = ?` tidak pernah terhalang oleh query user yang sedang berjalan.
- **Test yang harus ditambah**:
  - Integration test `TestClickHouseTabSessionPreservesSettingsAndTempTable` (dijalankan pada subtest Native TCP dan HTTP):
    - `Execute` pertama dengan `TabID: "tab-1"`: `SET max_threads = 1; CREATE TEMPORARY TABLE t_sess (x UInt32); INSERT INTO t_sess VALUES (42);`
    - `Execute` kedua dengan `TabID: "tab-1"`: `SELECT getSetting('max_threads'), (SELECT x FROM t_sess);` → mengembalikan `(1, 42)`.
    - `CloseSession("tab-1")` tidak meninggalkan kebocoran koneksi.
- **Kriteria selesai**:
  - [ ] `SET` dan `CREATE TEMPORARY TABLE` bertahan lintas statement dan lintas eksekusi pada tab yang sama baik di protokol Native maupun HTTP.
  - [ ] `CancelExecution` merespons dalam < 1 detik meskipun 4+ tab sedang menjalankan query lambat (`sleepEachRow`).

---

### CH-11 — Copy as SQL INSERT/UPDATE di DataGrid lupa meng-escape backslash (`\`) untuk ClickHouse dan memotong presisi sub-detik `DateTime64(3/6/9)`

- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**:
  - `frontend/src/components/grid/gridFormatters.ts:40-48, 74-83, 108-115, 744, 765, 777, 794`
  - `internal/driver/executor.go:213-215` (`normalizeScannedValue`)
  - `internal/driver/clickhouse/clickhouse.go:714-728` (`formatSQLVal`)
- **Masalah**:
  1. **Escape backslash terlewat pada Copy as INSERT dan Copy as UPDATE**: Di `gridFormatters.ts:744` (`sql_insert`), `765` (`sql_update` SET), `777` (`sql_update` WHERE PK), dan `794` (`sql_update` WHERE fallback), fungsi dipanggil sebagai `formatSqlLiteral(val, col.dataType)` **tanpa argumen ke-3 `driver`**! Akibatnya di `baris 44`, `(driver || '').toLowerCase() === 'clickhouse'` selalu `false`, dan string yang mengandung `\` (contoh: path Windows `'C:\data\'` atau string JSON `'{"a":"b\"c"}'`) di-escape hanya dengan menggandakan `'` tanpa menggandakan `\`. Di ClickHouse (di mana `\` adalah karakter escape aktif), `'C:\data\''` membuat `\'` meng-escape kutip penutup sehingga menghasilkan SQL rusak atau celah SQL injection saat hasil copy ditempel ke worksheet!
  2. **Nilai `Array`/`Map` di-copy sebagai string ber-kutip**: `formatSqlLiteral` (`baris 43-46`) mengubah array/objek menjadi `'["a","b"]'` (string literal), yang ditolak ClickHouse saat di-INSERT ke kolom `Array(String)`.
  3. **Presisi `DateTime64(9)` dipotong di backend & editor frontend**:
     - Di backend `executor.go:214` dan `clickhouse.go:726`, `time.Time` dengan `Nanosecond() != 0` diformat memakai `"2006-01-02 15:04:05.000000"` (6 digit mikrodetik), memotong 3 digit nanodetik pada `DateTime64(9)`.
     - Di frontend `gridFormatters.ts:78`, `DateTime64` dikembalikan sebagai input tipe `'datetime-local'`, lalu `formatToDateInputValue` (`baris 110`) memotong nilainya hingga detik (`YYYY-MM-DDTHH:mm:ss`), membuang seluruh milidetik/mikrodetik/nanodetik saat user mengedit sel!
- **Dampak**: Hasil Copy as SQL INSERT/UPDATE gagal dijalankan atau berbahaya pada teks ber-backslash/JSON dan kolom Array; nilai `DateTime64` kehilangan presisi milidetik/mikrodetik/nanodetik.
- **Cara reproduksi**:
  1. Pilih baris di DataGrid ClickHouse yang memiliki kolom `path = 'C:\temp\'` → klik kanan **Copy Special → SQL INSERT** → hasil berisi `'C:\temp\''` (kutip tidak tertutup!).
  2. Buat kolom `ts DateTime64(9)` berisi `'2026-11-27 10:20:30.123456789'` → tampil di grid hanya `.123456` (3 digit terakhir hilang), dan saat double-click edit sel berubah menjadi `2026-11-27T10:20:30`!
- **Langkah perbaikan**:
  1. Di `gridFormatters.ts:744, 765, 777, 794` (serta `920`), teruskan argumen `driver` ke semua panggilan `formatSqlLiteral(val, col.dataType, driver)`.
  2. Di `formatSqlLiteral` (`gridFormatters.ts:44-46`), gunakan `quoteMySqlString(str)` dari `sqlIdentifier.ts` untuk ClickHouse agar `\`, `'`, `\0`, `\n`, `\r` di-escape lengkap; untuk kolom ClickHouse bertipe `Array(...)` / `Tuple(...)`, format elemen secara rekursif sebagai `[...]` / `(...)` tanpa kutip pembungkus luar; dan untuk boolean ClickHouse gunakan `true`/`false` lowercase.
  3. Di `getColumnInputType` (`gridFormatters.ts:62-70`), tambahkan `upperRaw.startsWith('DATETIME64')` agar memakai `'text'` sehingga sub-detik dan timezone tidak terpotong oleh kontrol `datetime-local`.
  4. Di `executor.go:213-215` (cabang `clickhouse`, lihat `plan_shared.md`) dan `clickhouse.go:724-728`, gunakan layout `"2006-01-02 15:04:05.999999999"` bila `Nanosecond() != 0` (atau pad sesuai skala `DateTime64(p)`).
- **Test yang harus ditambah**:
  - Unit test Vitest (`frontend/src/components/grid/__tests__/gridFormattersClickHouse.test.ts`):
    - `formatSelectedCells` (`targetFormat: 'sql_insert'`, `driver: 'clickhouse'`) dengan nilai `'C:\\temp\\'` → menghasilkan `'C:\\\\temp\\\\'` (valid di ClickHouse).
    - `getColumnInputType('DateTime64(6, \'UTC\')')` → `'text'`; `getColumnInputType('LowCardinality(Nullable(Date32))')` → `'date'`.
  - Unit test Go di `clickhouse_test.go`: `formatSQLVal(time.Date(2026, 11, 27, 1, 2, 3, 123456789, time.UTC))` → `'2026-11-27 01:02:03.123456789'`.
- **Kriteria selesai**:
  - [ ] Copy as SQL INSERT dan SQL UPDATE di ClickHouse selalu meng-escape backslash dan karakter kontrol dengan benar.
  - [ ] Nilai `DateTime64(3/6/9)` mempertahankan presisi sub-detik penuh saat dibaca maupun diedit.

---

### CH-12 — Modal Permissions di `UserManager.tsx` diam-diam tidak menyimpan perubahan apa pun untuk ClickHouse dan mengirim password user sebagai teks biasa di SQL

- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**:
  - `frontend/src/components/users/UserManager.tsx:348-368, 655-677, 708-798, 825-907, 981-984, 1263-1356`
- **Masalah**:
  1. **Silent no-op saat menyimpan Permissions**: Pada tabel daftar user ClickHouse (`baris 1328-1336`), tombol **Permissions** ditampilkan dan aktif. Ketika diklik:
     - `handleOpenPermissionModal` (`baris 795-797`) tidak mengambil grant user ClickHouse (`SHOW GRANTS FOR \`user\``), sehingga seluruh checkbox kosong dan menampilkan opsi privilege PostgreSQL (`SUPERUSER`, `CREATEDB`, `CREATEROLE`).
     - Saat user menekan tombol **Save Permissions**, `handleConfirmSavePermissions` (`baris 836-901`) hanya menangani `isMySQLLike` dan `postgres`, melewati ClickHouse tanpa menjalankan satu pun query SQL, menutup modal tanpa pesan error, dan membiarkan user mengira hak akses sudah berubah!
  2. **Tampilan status user ClickHouse keliru**: `loadUsers` (`baris 355-366`) mengambil `SELECT name, auth_type FROM system.users`, membuang `auth_type` dari tampilan tabel (kolom `Plugin` hanya dirender untuk `isMySQLLike` di `baris 1206, 1304`!), dan memberi semua akun ClickHouse badge `LOGIN` bergaya PostgreSQL (`baris 364, 1283-1286`).
  3. **Password dikirim sebagai literal plaintext di SQL**: `baris 657` dan `983` mengirim `IDENTIFIED BY '<password>'` dari frontend melalui `ExecuteQuery`. Pada konfigurasi ClickHouse tertentu, statement DDL dapat tercatat di log audit/server atau melintas dalam teks biasa bila koneksi non-TLS dipakai. ClickHouse mendukung `IDENTIFIED WITH sha256_hash BY '<hex_hash>' SALT '<hex_salt>'` di mana hashing SHA-256 + salt acak 32 byte dilakukan lokal sebelum dikirim ke server!
- **Dampak**: Perubahan izin akses user ClickHouse gagal diterapkan secara diam-diam (risiko salah konfigurasi hak akses keamanan), dan password akun baru/ubah password terkirim dalam bentuk plaintext di teks SQL.
- **Cara reproduksi**:
  1. Buka **Manage Users & Permissions** pada koneksi ClickHouse → klik **Permissions** pada user `readonly_user` → centang/ubah privilege → klik **Save** → modal tertutup tanpa error → jalankan `SHOW GRANTS FOR readonly_user;` di console → **tidak ada yang berubah**!
- **Langkah perbaikan**:
  1. Di `UserManager.tsx`:
     - Pada `loadUsers` (`baris 348-368`), query `SELECT name, toString(auth_type), storage, default_roles_all FROM system.users ORDER BY name;`. Tampilkan tipe autentikasi (`sha256_password`, `no_password`, `double_sha1_password`, dll.) dan storage (`local_directory` vs `users.xml` — akun dari `users.xml` bersifat read-only dan tidak bisa di-`ALTER`/`DROP` lewat SQL; nonaktifkan tombol Edit/Delete dengan tooltip penjelas!).
     - Pada `handleOpenPermissionModal`, tambahkan cabang `connection.driver === 'clickhouse'` yang menjalankan `SHOW GRANTS FOR ${quoteSqlIdentifier('clickhouse', u.username)};`, menampilkan daftar `rawGrants`, serta menyediakan pilihan scope (`*.*`, `<db>.*`, `<db>.<table>`) dan daftar privilege asli ClickHouse (`SELECT`, `INSERT`, `ALTER`, `CREATE`, `DROP`, `TRUNCATE`, `OPTIMIZE`, `SHOW`, `KILL QUERY`, `ACCESS MANAGEMENT`, `SYSTEM`, `dictGet`, `ALL`).
     - Pada `handleConfirmSavePermissions`, tambahkan cabang `connection.driver === 'clickhouse'` yang menjalankan `REVOKE ALL ON ${scopeSql} FROM ${qUser};` lalu (bila ada privilege terpilih) `GRANT ${privsSql} ON ${scopeSql} TO ${qUser}${withGrantOption ? ' WITH GRANT OPTION' : ''};` dan menampilkan `alertSuccess`.
  2. Tambahkan helper di backend (mis. `SchemaService.SetClickHouseUserPassword` atau opsi di service user) yang membangkitkan 32-byte salt kriptografis (`crypto/rand`), menghitung `sha256(password + salt)`, dan menjalankan `CREATE USER` / `ALTER USER \`u\` IDENTIFIED WITH sha256_hash BY '<hexHash>' SALT '<hexSalt>'` tanpa pernah menyertakan password asli di dalam string SQL.
- **Test yang harus ditambah**:
  - Integration test `TestClickHouseSetUserPasswordHashed`: membuat user uji lewat helper `sha256_hash` + `SALT`, lalu membuka koneksi baru dengan username & password asli tersebut → `Ping` berhasil, dan query DDL yang dijalankan tidak mengandung substring password asli.
  - Unit test Vitest untuk builder SQL grant ClickHouse: scope `analytics.*`, privilege `['SELECT', 'INSERT']`, `withGrantOption: false` → menghasilkan `REVOKE ALL ON \`analytics\`.* FROM \`alice\`; GRANT SELECT, INSERT ON \`analytics\`.* TO \`alice\`;`.
- **Kriteria selesai**:
  - [ ] Modal Permissions memuat `SHOW GRANTS` aktif user ClickHouse dan benar-benar menerapkan `GRANT`/`REVOKE` saat disimpan.
  - [ ] User yang berasal dari `users.xml` (readonly storage) ditandai jelas dan tidak memunculkan tombol edit yang pasti gagal.
  - [ ] Pembuatan/penggantian password memakai `sha256_hash` + `SALT` tanpa password plaintext di SQL.

---

### CH-13 — `GetTableStructure` & `SchemaDiff` menelan error tabel tidak ada, kehilangan `engine_full`/`MATERIALIZED`/`ALIAS`/`CODEC`, dan salah memotong `TableTTL` bila ada column TTL

- **Kategori / Prio / Effort**: BUG / P2 / S
- **Lokasi**:
  - `internal/driver/clickhouse/clickhouse.go:363-573` (`GetTableStructure`, `extractClickHouseTableClauses`, `generateClickHouseDDL`)
  - `internal/services/schema_diff_service.go:371-373, 475-489, 520-522, 972-974`
- **Masalah**:
  1. **Error ditelan di `GetTableStructure`**: Baris `433` memakai `_ = db.QueryRowContext(...).Scan(...)`. Jika tabel tidak ditemukan atau akses ditolak, fungsi tetap mengembalikan `TableStructure` kosong tanpa kolom dengan `DDL = "CREATE TABLE \`t\` (\n) ENGINE = MergeTree()\nORDER BY tuple();"` dan `err == nil`! Selain itu `rows.Err()` tidak diperiksa pada `ListDatabases` (`baris 191`), `ListObjects` (`baris 290, 305`), maupun `GetTableStructure` (`baris 429, 475, 493, 517`).
  2. **`engine_full` tidak diambil & `generateClickHouseDDL` salah merender `MATERIALIZED`/`ALIAS`/`CODEC`**: `system.tables.engine` hanya berisi `"ReplacingMergeTree"`, sedangkan argumen versi `ReplacingMergeTree(updated_at)` atau path ZooKeeper `ReplicatedMergeTree(...)` berada di kolom `engine_full`. Selain itu `generateClickHouseDDL` (`baris 550-557`) selalu menulis `DEFAULT ` walaupun `col.DefaultKind` adalah `MATERIALIZED` atau `ALIAS`, serta membuang `col.Codec`.
  3. **`extractClickHouseTableClauses` salah memotong bila ada column-level TTL**: Baris `529` memakai `strings.Index(upper, " TTL ")` pertama dari awal DDL. Jika sebuah kolom memiliki `TTL ts + INTERVAL 30 DAY` di dalam daftar kolom `(...)`, fungsi mengambil seluruh sisa daftar kolom + `ENGINE = MergeTree() ORDER BY ...` sebagai `TableTTL`!
  4. **`SchemaDiff` membuang `DEFAULT`/`MATERIALIZED`/`CODEC`/`COMMENT` pada migrasi ClickHouse**: Di `schema_diff_service.go:372` (`ADD COLUMN`) dan `973` (`MODIFY COLUMN`), statement hanya menyertakan nama dan `DataType`. Untuk skipping index yang berubah (`baris 521`), kode hanya menulis komentar `-- Index differs` padahal ClickHouse mendukung `ALTER TABLE t DROP INDEX idx; ALTER TABLE t ADD INDEX idx ...;`.
- **Dampak**: Inspeksi tabel yang sudah terhapus menampilkan DDL palsu tanpa error, `TableTTL` rusak bila tabel memiliki TTL kolom, dan skrip migrasi Schema Diff menghilangkan default serta kompresi codec kolom.
- **Cara reproduksi**:
  1. Panggil `GetTableStructure(ctx, "default", "default", "tabel_tidak_ada")` → mengembalikan `err == nil` dengan DDL `CREATE TABLE ... () ENGINE = MergeTree()`.
  2. Uji `extractClickHouseTableClauses("CREATE TABLE default.t (\n `ts` DateTime,\n `msg` String TTL ts + INTERVAL 1 DAY\n) ENGINE = MergeTree ORDER BY ts SETTINGS index_granularity = 8192")` → `ttl` berisi `"ts + INTERVAL 1 DAY\n) ENGINE = MergeTree ORDER BY ts"` (salah!).
- **Langkah perbaikan**:
  1. Di `GetTableStructure` (`clickhouse.go:432-446`), baca juga `engine_full` dari `system.tables` dan periksa error `QueryRowContext`: bila `errors.Is(err, sql.ErrNoRows)`, kembalikan `fmt.Errorf("table %s.%s not found", database, table)`; bila error lain, kembalikan `err`. Periksa `rows.Err()` di semua query `system.*`.
  2. Di `extractClickHouseTableClauses`, temukan terlebih dahulu kurung penutup `)` yang menutup daftar definisi kolom `CREATE TABLE ... ( ... )` (dengan menghitung kedalaman kurung di luar literal `'...'` dan identifier `` `...` ``), lalu cari ` TTL ` dan ` SETTINGS ` **hanya pada bagian klausa tabel setelah `)` tersebut**.
  3. Perbarui `generateClickHouseDDL` dan `schema_diff_service.go` (`ADD COLUMN`, `MODIFY COLUMN`, dan `DROP INDEX` + `ADD INDEX`) agar menyertakan `DefaultKind` (`DEFAULT`/`MATERIALIZED`/`ALIAS`/`EPHEMERAL`), `Codec`, `Comment`, serta `engine_full`.
- **Test yang harus ditambah**:
  - Unit test di `clickhouse_test.go`:
    - `TestExtractClickHouseTableClausesWithColumnTTL`: DDL dengan column `TTL` di dalam `(...)` dan tanpa table `TTL` → `ttl == ""`, `settings == "index_granularity = 8192"`; DDL dengan keduanya → `ttl` hanya berisi table-level TTL.
    - `TestGenerateClickHouseDDL_MaterializedAndCodec`: kolom dengan `DefaultKind: "MATERIALIZED"`, `DefaultValue: "toDate(ts)"`, `Codec: "CODEC(ZSTD(3))"` → DDL memuat `MATERIALIZED toDate(ts) CODEC(ZSTD(3))`.
- **Kriteria selesai**:
  - [ ] `GetTableStructure` mengembalikan error bila tabel tidak ditemukan.
  - [ ] `extractClickHouseTableClauses` akurat meskipun ada column-level TTL atau string yang memuat kata `TTL`/`SETTINGS`.
  - [ ] Schema Diff menghasilkan `ADD COLUMN` / `MODIFY COLUMN` lengkap dengan default, codec, dan comment, serta `DROP INDEX` + `ADD INDEX` untuk skipping index yang berubah.

---

### CH-14 — Kebocoran perilaku/label OLTP: klik `Edit Database` memunculkan pesan SQLite, label `Restore Database ()` kosong, `backupToolLabel` menyesatkan, dan `BeginTx` kode mati mengimplementasikan `TxDriver`

- **Kategori / Prio / Effort**: HAPUS / P2 / S
- **Lokasi**:
  - `frontend/src/utils/driverCapabilities.ts:154, 159`
  - `frontend/src/components/layout/DatabaseExplorer.tsx:1049-1050, 1074-1075, 2236-2238, 6403-6417, 6480, 6497`
  - `internal/driver/clickhouse/clickhouse.go:697-699` (`BeginTx`)
- **Masalah**:
  1. Menu klik kanan database ClickHouse menampilkan **"Edit Database (Alter/Properties)..."** (`DatabaseExplorer.tsx:6403-6417`). Ketika diklik, `handleEditDatabase` (`baris 2236-2238`) jatuh ke cabang `else` milik SQLite dan menampilkan alert: **"SQLite databases are local files and do not support database modification queries."** dengan judul **"SQLite Information"**!
  2. Menu klik kanan database ClickHouse menampilkan **"Backup Database (clickhouse)..."** (`baris 6480`) dan **"Restore Database ()..."** (`baris 6497`, kurung kosong karena `getRestoreCliTool` mengembalikan `''` di `baris 1075`!). Di `driverCapabilities.ts:159`, `backupToolLabel` bernilai `'SQL / Native'`, menyesatkan karena format biner `Native` ClickHouse belum didukung di fitur backup tersebut.
  3. Di backend, `ClickHouseDriver.BeginTx` (`clickhouse.go:697-699`) selalu mengembalikan error, tetapi keberadaannya membuat `*ClickHouseDriver` memenuhi interface `driver.TxDriver` (`driver.go:279`) sehingga type assertion `_, ok := drv.(driver.TxDriver)` menganggap ClickHouse mendukung transaksi eksplisit.
- **Dampak**: Pesan error menyebut "SQLite" saat user memakai ClickHouse, teks menu UI tampak rusak `Restore Database ()...`, dan kontrak tipe Go `TxDriver` tidak akurat.
- **Cara reproduksi**:
  1. Klik kanan database `default` pada koneksi ClickHouse di Database Explorer → perhatikan teks `Restore Database ()...` → klik **Edit Database (Alter/Properties)...** → muncul dialog berjudul **SQLite Information**.
- **Langkah perbaikan**:
  1. Di `driverCapabilities.ts:154, 159`: ubah `supportsDatabaseAlter: false` dan `backupToolLabel: 'Portable SQL'`.
  2. Di `DatabaseExplorer.tsx:6403-6405`, gunakan `getDriverCapabilities(contextMenu.connection.driver).supportsDatabaseAlter` (dan perbaiki pesan fallback `baris 2237` agar menyebut driver sebenarnya, bukan hardcoded SQLite).
  3. Di `DatabaseExplorer.tsx:1049-1050, 1074-1075`, kembalikan `'Portable SQL'` untuk `case 'clickhouse'` pada `getBackupCliTool` dan `getRestoreCliTool`.
  4. Hapus method `BeginTx` dari `internal/driver/clickhouse/clickhouse.go:697-699`.
- **Test yang harus ditambah**:
  - Unit test di `clickhouse_test.go`: `TestClickHouseDoesNotImplementTxDriver` — pastikan `var d any = &ClickHouseDriver{}; _, ok := d.(driver.TxDriver)` bernilai `false`.
- **Kriteria selesai**:
  - [ ] Tidak ada pesan "SQLite" atau label `Restore Database ()...` pada menu koneksi ClickHouse.
  - [ ] `*ClickHouseDriver` tidak lagi mengimplementasikan `driver.TxDriver`, `go build ./...` dan `go test ./...` lulus.

---

### CH-15 — Partition & Parts Manager (`system.parts`, rasio kompresi kolom, aksi `DROP`/`DETACH`/`ATTACH`/`OPTIMIZE PARTITION`) belum ada

- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Lokasi**:
  - `internal/driver/clickhouse/clickhouse.go:495-518` (`GetTableStructure`)
  - `internal/services/` (method baru pada `SchemaService`), `frontend/src/components/layout/DatabaseExplorer.tsx`
- **Masalah**: Di ClickHouse, manajemen siklus hidup data dan optimasi storage dilakukan pada level **Partition** dan **Parts** (`system.parts` & `system.parts_columns`), bukan baris individual. Saat ini `clickhouse.go:495-518` mengambil daftar `system.parts` per-part (`LIMIT 200`) ke `TableStructure.Partitions`, tetapi tidak mengagregasi per `partition_id`, tidak mengambil rasio kompresi (`data_compressed_bytes` vs `data_uncompressed_bytes`), dan tidak ada satu pun tampilan atau aksi manajemen partisi di frontend.
- **Dampak**: DBA dan data engineer harus menulis SQL manual berulang kali untuk mengecek jumlah part aktif per partisi, melihat kolom mana yang paling boros disk, menggabungkan part (`OPTIMIZE`), atau melepas/menghapus partisi lama (`DETACH`/`DROP PARTITION`).
- **Cara reproduksi**: Klik kanan tabel `MergeTree` berpartisi di Database Explorer → tidak ada menu inspeksi Parts/Partitions, ukuran kompresi kolom, maupun menu maintenance `OPTIMIZE TABLE`.
- **Langkah perbaikan**:
  1. Tambahkan method di `ClickHouseDriver` dan ekspos melalui `SchemaService`:
     - `GetClickHousePartitions(ctx, database, table string) ([]ClickHousePartitionSummary, error)`:
       ```sql
       SELECT
         partition,
         partition_id,
         count() AS active_parts,
         sum(rows) AS total_rows,
         sum(bytes_on_disk) AS bytes_on_disk,
         sum(data_compressed_bytes) AS compressed_bytes,
         sum(data_uncompressed_bytes) AS uncompressed_bytes,
         min(min_time) AS min_time,
         max(max_time) AS max_time
       FROM system.parts
       WHERE database = ? AND table = ? AND active = 1
       GROUP BY partition, partition_id
       ORDER BY partition_id DESC;
       ```
       Sertakan juga daftar detached parts dari `system.detached_parts`.
     - `GetClickHouseColumnCompression(ctx, database, table string)`: agregasi `system.parts_columns` (`column`, `any(type)`, `sum(column_data_compressed_bytes)`, `sum(column_data_uncompressed_bytes)`, rasio kompresi).
  2. Buat modal `ClickHousePartitionsModal.tsx` yang dibuka dari menu klik kanan tabel ClickHouse (**Manage Partitions & Storage...**):
     - Tab **Partitions**: tabel partisi beserta tombol aksi (disembunyikan saat `isReadOnly`): `OPTIMIZE PARTITION ID '<id>' FINAL`, `DETACH PARTITION ID '<id>'`, `ATTACH PARTITION ID '<id>'` (dari tab Detached), dan `DROP PARTITION ID '<id>'` (wajib dialog konfirmasi bahaya; gunakan `ID '<partition_id>'` dengan escape kutip tunggal agar bekerja seragam untuk semua tipe ekspresi partisi baik tuple, string, maupun integer!).
     - Tab **Column Storage & Compression**: visualisasi ukuran disk & rasio kompresi per kolom untuk membantu tuning `CODEC`.
     - Tambahkan juga aksi cepat **Optimize Table (`OPTIMIZE TABLE ...`)** di menu klik kanan tabel MergeTree.
- **Test yang harus ditambah**:
  - Integration test `TestClickHousePartitionsSummaryAndLifecycle`: buat tabel `MergeTree PARTITION BY toYYYYMM(d) ORDER BY id`, masukkan data 2 bulan berbeda → `GetClickHousePartitions` mengembalikan 2 partisi dengan `total_rows` akurat; jalankan `DETACH PARTITION ID` → muncul di detached; `ATTACH PARTITION ID` → kembali aktif.
- **Kriteria selesai**:
  - [ ] Modal Partitions & Storage menampilkan ringkasan partisi aktif, detached parts, dan rasio kompresi per kolom.
  - [ ] Aksi `OPTIMIZE`, `DETACH`, `ATTACH`, dan `DROP PARTITION ID` berjalan aman dan ditolak pada koneksi read-only.

---

### CH-16 — Inspeksi `system.mutations` (+ Kill Mutation), `system.merges`, dan `system.replicas` di Activity Monitor belum ada

- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Lokasi**: `frontend/src/components/monitor/ActivityMonitor.tsx:56-57, 101-103, 296-320`
- **Masalah**: Berbeda dengan PostgreSQL (5 tab diagnostik) dan MySQL/MariaDB (7 tab diagnostik) di `ActivityMonitor.tsx`, ClickHouse saat ini hanya menampilkan satu query `system.processes`. Padahal di ClickHouse, beban I/O dan insiden produksi paling kritis terjadi di background: **mutasi asinkron yang gagal/macet (`system.mutations`)**, **background merges besar (`system.merges`)**, dan **lag/error replikasi (`system.replicas`)**.
- **Dampak**: Ketika `ALTER TABLE ... UPDATE/DELETE` macet karena error ekspresi (mis. pembagian nol atau kegagalan konversi tipe pada salah satu part), mutasi akan terus mengulang dan memblokir antrean mutasi tabel tersebut tanpa bisa dilihat atau dibatalkan (`KILL MUTATION`) dari DHub.
- **Cara reproduksi**: Buka **Server Activity / Process Monitor** pada koneksi ClickHouse → hanya daftar `system.processes` yang tampil; mutasi aktif/gagal di `system.mutations` tidak terlihat.
- **Langkah perbaikan**:
  1. Tambahkan state `chTab: 'queries' | 'mutations' | 'merges' | 'replicas'` di `ActivityMonitor.tsx` khusus `drv === 'clickhouse'`:
     - **`queries`**: `SELECT query_id, user, toString(address), current_database, 'Query', round(elapsed, 2), concat('rows:', formatReadableQuantity(read_rows), ' mem:', formatReadableSize(memory_usage), ' peak:', formatReadableSize(peak_memory_usage)), query FROM system.processes WHERE query_id != currentQueryID() ORDER BY elapsed DESC;` (tombol Kill: `KILL QUERY WHERE query_id = '...'`).
     - **`mutations`**: `SELECT concat(database, '.', table, ':', mutation_id) AS id, database, table, create_time, parts_to_do, CASE WHEN is_done = 1 THEN 'DONE' WHEN latest_fail_reason != '' THEN concat('FAILED: ', latest_fail_reason) ELSE 'RUNNING' END AS state, command FROM system.mutations ORDER BY is_done ASC, create_time DESC LIMIT 200;`. Sediakan tombol **Kill Mutation** untuk baris dengan `is_done = 0` (disembunyikan saat `isReadOnly`) yang menjalankan `KILL MUTATION WHERE database = '...' AND table = '...' AND mutation_id = '...';`.
     - **`merges`**: `SELECT result_part_name AS id, database, table, round(elapsed, 1) AS sec, concat(toString(round(progress * 100, 1)), '%') AS progress, concat('parts:', toString(num_parts), ' size:', formatReadableSize(total_size_bytes_compressed), ' mem:', formatReadableSize(memory_usage)) AS state, merge_type FROM system.merges ORDER BY elapsed DESC;`.
     - **`replicas`**: `SELECT concat(database, '.', table) AS id, replica_name, CASE WHEN is_readonly = 1 THEN 'READONLY' WHEN is_session_expired = 1 THEN 'EXPIRED' ELSE 'OK' END AS state, queue_size, absolute_delay, total_replicas, active_replicas, zookeeper_exception FROM system.replicas ORDER BY is_readonly DESC, absolute_delay DESC LIMIT 200;`.
- **Test yang harus ditambah**:
  - Integration/manual test: buat mutasi lambat atau mutasi gagal di ClickHouse, buka Activity Monitor tab **Mutations** → baris tampil beserta status/alasan gagal, dan klik **Kill Mutation** membatalkan mutasi tersebut.
- **Kriteria selesai**:
  - [ ] Keempat tab (`Queries`, `Mutations`, `Active Merges`, `Replicas`) tampil dan dapat di-refresh di Activity Monitor ClickHouse.
  - [ ] Tombol `Kill Mutation` bekerja untuk mutasi yang belum selesai (`is_done = 0`) dan tersembunyi pada koneksi read-only.

---

### CH-17 — Pilihan Engine MergeTree family, `PARTITION BY`, `PRIMARY KEY` terpisah dari `ORDER BY`, `TTL`, `CODEC`, Skipping Indexes, Projections, dan `ON CLUSTER` di `CreateTableModal`

- **Kategori / Prio / Effort**: FITUR / P2 / L
- **Lokasi**: `frontend/src/components/modals/CreateTableModal.tsx:308-329, 1288-1329, 1805-1839, 1998-2030`
- **Masalah**:
  1. `CLICKHOUSE_TYPE_GROUPS` (`baris 308-329`) belum mencantumkan tipe penting ClickHouse: `Int128`, `Int256`, `UInt128`, `UInt256`, `BFloat16`, `Decimal32`, `Decimal64`, `Decimal128`, `Decimal256`, `Enum8`, `Enum16`, `IPv4`, `IPv6`, `Map(String, String)`, `Tuple(...)`, `Array(Float32)`.
  2. Generator `CREATE TABLE` (`baris 1838`) mengunci mati `ENGINE = MergeTree()` tanpa pilihan `ReplacingMergeTree`, `SummingMergeTree`, `AggregatingMergeTree`, `CollapsingMergeTree`, `VersionedCollapsingMergeTree`, `ReplicatedMergeTree`, `Memory`, atau `TinyLog`.
  3. Tidak ada input untuk `PARTITION BY`, `PRIMARY KEY` (bila subset dari `ORDER BY`), `SAMPLE BY`, `TTL`, `SETTINGS`, column `CODEC(...)`, Data Skipping Indexes (`INDEX name expr TYPE minmax|set(N)|bloom_filter|tokenbf_v1|ngrambf_v1 GRANULARITY g`), `PROJECTION`, maupun klausa `ON CLUSTER <cluster_name>` untuk deployment terdistribusi.
  4. Kapabilitas `supportsSkippingIndexes: true` dan `supportsProjections: true` di `driverCapabilities.ts:137-138` saat ini tidak dibaca oleh komponen mana pun.
- **Dampak**: User ClickHouse tidak bisa merancang skema tabel analitik produksi (yang hampir selalu memerlukan `PARTITION BY`, `ReplacingMergeTree`, `CODEC`, atau `ON CLUSTER`) melalui Table Designer.
- **Cara reproduksi**: Buka **New Table** pada koneksi ClickHouse → tidak ada dropdown Engine ClickHouse, tidak ada field `PARTITION BY` / `TTL` / `CODEC` / `ON CLUSTER`, dan tab Indexes menampilkan `UNIQUE` + `BTREE`/`HASH` milik RDBMS OLTP.
- **Langkah perbaikan**:
  1. Lengkapi `CLICKHOUSE_TYPE_GROUPS` dengan seluruh tipe numerik lebar, `Decimal*`, `IPv4`/`IPv6`, `Enum8`/`Enum16`, `Map`, `Tuple`, dan `Array(Float32)`.
  2. Tambahkan bagian **ClickHouse Engine & Clauses** di `CreateTableModal.tsx` saat `driver === 'clickhouse'`:
     - Pemilih Engine (`MergeTree`, `ReplacingMergeTree`, `SummingMergeTree`, `AggregatingMergeTree`, `CollapsingMergeTree`, `VersionedCollapsingMergeTree`, `ReplicatedMergeTree`, `TinyLog`, `StripeLog`, `Memory`) beserta parameter opsional engine (mis. kolom versi `ver` untuk `ReplacingMergeTree(ver)` atau kolom `sign` untuk `CollapsingMergeTree(sign)`).
     - Input `ORDER BY` (otomatis terisi dari kolom bercentang Sorting/PK, namun bisa diedit menjadi ekspresi seperti `(tenant_id, toStartOfHour(ts))`), `PARTITION BY` (mis. `toYYYYMM(ts)`), `PRIMARY KEY` opsional, `TTL` tabel, dan `SETTINGS`.
     - Input opsional `ON CLUSTER` (diisi dari dropdown hasil `SELECT DISTINCT cluster FROM system.clusters` bila ada).
     - Input `CODEC` dan `DefaultKind` (`DEFAULT` / `MATERIALIZED` / `ALIAS`) pada detail kolom.
  3. Ganti tab Indexes untuk ClickHouse (menggunakan `caps.supportsSkippingIndexes` & `caps.supportsProjections`) menjadi editor **Data Skipping Indexes** (`name`, `expression`, `type`: `minmax`, `set(100)`, `bloom_filter(0.01)`, `tokenbf_v1(32768, 3, 0)`, `ngrambf_v1(4, 32768, 3, 0)`, `vector_similarity('hnsw', 'cosineDistance')`, dan `granularity`) serta **Projections** (`ADD PROJECTION name (SELECT ... ORDER BY ...)`), baik pada mode CREATE maupun ALTER (`ADD INDEX` / `DROP INDEX`, `ADD PROJECTION` / `DROP PROJECTION`).
- **Test yang harus ditambah**:
  - Unit test Vitest di `clickhouseTableModal.test.ts`:
    - Generator CREATE dengan `ReplacingMergeTree(updated_at)`, `PARTITION BY toYYYYMM(ts)`, `ORDER BY (org_id, id)`, `ON CLUSTER 'prod_cluster'`, satu skipping index `minmax`, dan satu projection → menghasilkan DDL ClickHouse yang sintaksisnya valid.
    - Generator ALTER menambah dan menghapus skipping index serta projection → menghasilkan `ALTER TABLE ... ON CLUSTER 'prod_cluster' ADD INDEX ...` dan `DROP PROJECTION ...`.
- **Kriteria selesai**:
  - [ ] Seluruh klausa inti `MergeTree` (`ENGINE`, `ON CLUSTER`, `PARTITION BY`, `ORDER BY`, `PRIMARY KEY`, `TTL`, `SETTINGS`, column `CODEC`, Skipping Indexes, Projections) dapat dibuat dan diedit dari `CreateTableModal`.
  - [ ] Opsi indeks OLTP (`UNIQUE`, `BTREE`, `HASH`) tidak lagi ditampilkan untuk ClickHouse.

---

### CH-18 — Batch import kolom biner cepat via `PrepareBatch` (mencegah `TOO_MANY_PARTS`) dan export/import format native ClickHouse (`Parquet`, `CSVWithNames`, `JSONEachRow`)

- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Lokasi**:
  - `internal/services/export_service.go:380-418, 944-1067` (`ExportToFile`, `ImportFileToTable`)
  - `internal/driver/clickhouse/clickhouse.go:829-869` (`ApplyChanges`)
- **Masalah**:
  1. **Import CSV/JSON/JSONL lambat dan memicu `TOO_MANY_PARTS`**: Di `export_service.go:976, 1058`, `ImportFileToTable` memotong file menjadi batch kecil **250 baris** lalu memanggil `drv.ApplyChanges`, yang mengeksekusi `db.ExecContext(ctx, "INSERT INTO ... VALUES (?, ?), ...", vals...)`. Di `clickhouse-go`:
     - `ExecContext` dengan placeholder `?` membangun satu string teks SQL raksasa di memori untuk setiap batch (`bind.go:257`), tidak memakai enkoding kolom biner.
     - Mengirim ratusan `INSERT` kecil masing-masing 250 baris ke tabel `MergeTree` membuat 1 data part baru di disk untuk **setiap** batch; setelah ~300 batch (~75.000 baris — ukuran yang sangat kecil untuk ClickHouse!), server menolak insert berikutnya dengan error klasik `Code: 252. DB::Exception: Too many parts (300) in all partitions in total`!
  2. **Belum ada fast path `PrepareBatch` maupun ekspor/impor `Parquet`**: Berbeda dengan PostgreSQL yang sudah memiliki jalur cepat `CopyFromRows` / `CopyToWriter` di `export_service.go:381, 1005`, ClickHouse belum memanfaatkan `PrepareBatch` biner `clickhouse-go` (yang mengirim blok 50.000+ baris per part secara sangat efisien) maupun format analitik standar `Parquet`.
- **Dampak**: Mengimpor file CSV/JSONL berisi 100.000 baris ke tabel MergeTree gagal di tengah jalan dengan `TOO_MANY_PARTS` dan memakan waktu serta RAM jauh lebih besar dari semestinya.
- **Cara reproduksi**: Buat tabel `MergeTree` baru, jalankan **Import Data (CSV)** dengan file 100.000 baris → setelah sekitar 300 batch × 250 baris, import gagal dengan `DB::Exception: Too many parts (300)`.
- **Langkah perbaikan**:
  1. Tambahkan method `InsertBatchRows(ctx context.Context, database, table string, columns []string, rows [][]any) (int64, error)` di `internal/driver/clickhouse/clickhouse.go`:
     - Ambil tipe kolom target dari `system.columns` untuk mengonversi string CSV/JSON ke tipe Go yang diharapkan kolom `clickhouse-go` (`int64`/`uint64`/`float64`/`bool`/`decimal.Decimal`/`*big.Int`/`uuid.UUID`/`net.IP`/`time.Time`/slice/map).
     - Gunakan transaksi batch `sql.DB` milik `clickhouse-go` (`tx, _ := db.BeginTx(ctx, nil); stmt, _ := tx.PrepareContext(ctx, "INSERT INTO <db>.<table> (<cols>)")` → loop `stmt.ExecContext(ctx, row...)` → `tx.Commit()`, yang di balik layar memakai `stdBatch` / `PrepareBatch` protokol kolom biner di `clickhouse_std.go:311-368`!).
  2. Di `export_service.go:976-1067`:
     - Untuk `ClickHouseDriver`, naikkan ukuran batch menjadi `50_000` baris (agar hanya membuat sedikit data parts besar sesuai best practice ClickHouse — 10.000 s/d 100.000 baris per insert!) dan panggil `chDrv.InsertBatchRows`.
  3. Tambahkan dukungan opsi format **`parquet`** pada `ExportToFile` (dan `ImportFileToTable` bila file `.parquet` dipilih) khusus ClickHouse dengan men-stream output `SELECT ... FORMAT Parquet` / input `INSERT INTO ... FORMAT Parquet` melalui koneksi HTTP/driver ClickHouse.
- **Test yang harus ditambah**:
  - Integration test `TestClickHouseInsertBatchRows100k`: import 100.000 baris ke tabel `MergeTree` melalui `InsertBatchRows` (2 batch × 50.000 baris) → sukses tanpa `TOO_MANY_PARTS`, `SELECT count()` == `100000`, jumlah active parts di `system.parts` ≤ 2.
- **Kriteria selesai**:
  - [ ] Import CSV/JSONL ≥ 100.000 baris ke tabel `MergeTree` berjalan mulus tanpa memicu `TOO_MANY_PARTS`.
  - [ ] Ekspor tabel/query ClickHouse ke file `.parquet` tersedia dan menghasilkan file Parquet yang valid.

---

### CH-19 — Menu `EXPLAIN` lengkap (`indexes = 1`, `ESTIMATE`, `PIPELINE`, `AST`, `SYNTAX`), penangkapan server logs (`WithLogs`), dan inspeksi `system.query_log` per `query_id`

- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Lokasi**:
  - `frontend/src/components/editor/SqlWorksheet.tsx:1871-1873` (`handleExplain`)
  - `internal/driver/clickhouse/clickhouse.go:602-657` (`Execute`)
- **Masalah**:
  1. Di `SqlWorksheet.tsx:1871-1873`, tombol Explain pada ClickHouse hanya menjalankan `EXPLAIN <stmt>` atau `EXPLAIN PIPELINE <stmt>`. Padahal fitur paling dicari saat mengoptimasi query ClickHouse adalah **`EXPLAIN indexes = 1 <stmt>`** (menunjukkan pemangkasan partisi & granule oleh `Partition Key`, `PrimaryKey`, dan `Skip` index) serta **`EXPLAIN ESTIMATE <stmt>`** (menghitung perkiraan `marks`, `parts`, dan `rows` yang akan dibaca tanpa mengeksekusi query berat).
  2. Di `clickhouse.go:603-656`, driver sudah memasang `chdriver.WithQueryID("dhub-" + ...)` dan `WithProgress`, namun belum memasang `chdriver.WithLogs` (untuk menangkap pesan peringatan/log eksekusi server ke `StatementResult.Warnings`) maupun `chdriver.WithProfileInfo`, dan belum menyediakan cara melihat metrik aktual (`memory_usage`, `ProfileEvents`, `query_duration_ms`) dari `system.query_log` untuk `query_id` tersebut.
- **Dampak**: User kehilangan visibilitas index granule skipping dan estimasi biaya baca query sebelum menjalankan query besar di ClickHouse, serta tidak melihat warning/server logs.
- **Cara reproduksi**: Klik dropdown **Explain** di SQL Worksheet ClickHouse → hanya tersedia `Explain` dan `Explain Analyze` (yang menjalankan `EXPLAIN PIPELINE` tanpa menyertakan `indexes = 1` maupun `EXPLAIN ESTIMATE`).
- **Langkah perbaikan**:
  1. Di `clickhouse.go:623-656` (`Execute`):
     - Pasang `chdriver.WithLogs(func(l *chdriver.Log) { ... })` (batasi mis. 100 entri log per eksekusi) dan masukkan hasilnya ke `res.Results[len(res.Results)-1].Warnings` dengan format `[<Level>] <Source>: <Text>`.
  2. Di `SqlWorksheet.tsx`:
     - Untuk `drv === 'clickhouse'`, perluas dropdown tombol Explain menjadi:
       - **Explain Plan + Indexes (`indexes = 1`)** → `EXPLAIN indexes = 1, actions = 1 `
       - **Explain Estimate (Dry-run Rows/Parts)** → `EXPLAIN ESTIMATE `
       - **Explain Pipeline** → `EXPLAIN PIPELINE `
       - **Explain Syntax (Normalized SQL)** → `EXPLAIN SYNTAX `
       - **Explain AST** → `EXPLAIN AST `
     - Pastikan `IsReadOnlySafeQueryForDialect` dan `IsQueryReturningRows` mengenali kelima varian `EXPLAIN` tersebut tanpa dibungkus `wrapSelectForPaging` (sudah aman karena diawali `EXPLAIN`, bukan `SELECT`).
  3. Di bar statistik hasil query ClickHouse (saat `res.stats` tampil), tambahkan tombol kecil **"Query Log Profile"** yang membuka detail `SELECT query_duration_ms, read_rows, formatReadableSize(read_bytes), formatReadableSize(memory_usage), ProfileEvents FROM system.query_log WHERE query_id = 'dhub-<executionId>' AND type = 'QueryFinish' ORDER BY event_time_microseconds DESC LIMIT 1` (dengan `SYSTEM FLUSH LOGS` hanya bila bukan read-only, atau retry singkat).
- **Test yang harus ditambah**:
  - Integration test `TestClickHouseExplainVariants`: jalankan `EXPLAIN indexes = 1 SELECT * FROM t WHERE id = 1` dan `EXPLAIN ESTIMATE SELECT * FROM t` melalui `drv.Execute` → mengembalikan baris hasil rencana/estimasi tanpa error.
- **Kriteria selesai**:
  - [ ] Kelima mode `EXPLAIN` ClickHouse tersedia dari dropdown Explain di SQL Worksheet.
  - [ ] Log/warning server ClickHouse tertangkap di tab Warnings/Output hasil eksekusi.

---

### CH-20 — Race condition eviksi LRU di `dbFor` menutup pool aktif & `DROP DATABASE` tidak menutup pool database terkait

- **Kategori / Prio / Effort**: BUG / P3 / S
- **Lokasi**:
  - `internal/driver/clickhouse/clickhouse.go:90-138` (`dbFor`)
  - `internal/services/query_service.go:213-233`
- **Masalah**:
  1. Di `dbFor` (`clickhouse.go:120-134`), saat jumlah database tambahan di `c.pools` mencapai `maxExtraPools` (8), pool paling lama dengan `oldPool.Stats().InUse == 0` langsung ditutup dengan `oldPool.Close()`. Jika goroutine A baru saja menerima pointer `oldPool` dari `dbFor` tepat sebelum goroutine B mengambil lock `c.mu` dan mengeviksinya (sebelum A sempat memanggil `oldPool.Conn(ctx)`), A akan gagal dengan `sql: database is closed`.
  2. Berbeda dengan PostgreSQL (`postgres.go:243` + `query_service.go:216`), `ClickHouseDriver` tidak memiliki `CloseDatabasePool(database string)`. Saat database dihapus (`DROP DATABASE analytics`), pool miliknya tetap mendekam di `c.pools`.
- **Dampak**: Error sporadis `sql: database is closed` saat user/ekstensi membuka > 8 database ClickHouse secara bersamaan, serta pool yatim setelah `DROP DATABASE`.
- **Cara reproduksi**: Panggil `dbFor` secara konkuren dari 20 goroutine terhadap 12 nama database berbeda sambil melakukan `Conn(ctx)` → terjadi error `sql: database is closed`.
- **Langkah perbaikan**:
  1. Tambahkan `func (c *ClickHouseDriver) CloseDatabasePool(database string)` di `clickhouse.go` yang menghapus `database` dari `c.pools` & `c.poolOrder` (serta `tabPools` dari CH-10), lalu menutup pool secara tertunda (`time.AfterFunc(30*time.Second, func() { _ = p.Close() })`, batalkan timer saat `Close()` utama dipanggil). Gunakan penutupan tertunda yang sama saat eviksi LRU di `dbFor`.
  2. Panggil `CloseDatabasePool` saat `DROP DATABASE` berhasil dieksekusi pada ClickHouse.
- **Test yang harus ditambah**:
  - `TestClickHouseDbForConcurrentEviction` (`go test -race ./internal/driver/clickhouse/...`): 20 goroutine memanggil `dbFor` untuk 12 nama database secara acak sebanyak 200 iterasi → tidak ada race dan tidak ada pool yang nil/tertutup seketika; `CloseDatabasePool("db1")` menghapus `"db1"` dari `c.pools`.
- **Kriteria selesai**:
  - [ ] `go test -race ./internal/driver/clickhouse/...` lulus bersih.
  - [ ] Pool database yang di-drop dibersihkan dari cache `c.pools`.

---

### CH-21 — Kapabilitas `supportsFinalModifier` tidak terpakai: tidak ada toggle `FINAL` di DataGrid untuk tabel `ReplacingMergeTree` / `CollapsingMergeTree`

- **Kategori / Prio / Effort**: BUG / P3 / S
- **Lokasi**:
  - `frontend/src/utils/driverCapabilities.ts:147-148` (`supportsFinalModifier: true`)
  - `frontend/src/App.tsx:1612-1663` (`loadTableData`)
- **Masalah**: `driverCapabilities.ts:147` menetapkan `supportsFinalModifier: true`, tetapi flag ini belum dipakai di mana pun. Pada tabel ClickHouse ber-engine `ReplacingMergeTree`, `CollapsingMergeTree`, `VersionedCollapsingMergeTree`, `SummingMergeTree`, atau `AggregatingMergeTree`, deduplikasi/penggabungan baris hanya terjadi saat background merge berlangsung. Tanpa modifier `FINAL`, `App.tsx:1662` menjalankan `SELECT * FROM db.tbl`, menampilkan baris duplikat/batal yang belum di-merge sehingga membingungkan pengguna.
- **Dampak**: User melihat data duplikat/usang di DataGrid pada tabel `ReplacingMergeTree` tanpa cara mudah menyalakan `FINAL` selain beralih ke SQL Worksheet.
- **Cara reproduksi**: Buat tabel `CREATE TABLE u (id UInt64, name String) ENGINE = ReplacingMergeTree ORDER BY id;`, jalankan dua insert terpisah `INSERT INTO u VALUES (1, 'lama');` dan `INSERT INTO u VALUES (1, 'baru');`, lalu buka tabel `u` di DataGrid → kedua baris muncul dan tidak ada tombol `FINAL`.
- **Langkah perbaikan**:
  1. Simpan `engine` dari `GetTableStructure` pada state `tableDataByTab[tab.id]` di `App.tsx`.
  2. Bila `getDriverCapabilities(effectiveDriver).supportsFinalModifier` bernilai `true` dan `engine` mengandung salah satu dari `ReplacingMergeTree`, `CollapsingMergeTree`, `SummingMergeTree`, atau `AggregatingMergeTree`, tampilkan tombol toggle **`FINAL`** di toolbar atas tab tabel (`App.tsx:3500`, default mati agar tabel besar tetap cepat).
  3. Saat toggle **`FINAL`** dinyalakan user, ubah query di `App.tsx:1662` menjadi `SELECT ${selectProjection} FROM ${fullTablePath} FINAL${combinedWhere}${orderByClause};`.
- **Test yang harus ditambah**:
  - Unit test kecil untuk helper pembentuk SQL browse tabel: saat `useFinal === true` dan `driver === 'clickhouse'` → menghasilkan ``SELECT * FROM `default`.`u` FINAL WHERE (`id` = 1) ORDER BY `id` ASC;``.
- **Kriteria selesai**:
  - [ ] Toggle `FINAL` muncul pada tabel MergeTree deduplikasi/agregasi dan menghasilkan klausa `FINAL` di posisi sintaks yang benar (sebelum `WHERE`).

---

### CH-22 — Badge relasi `TargetTable` Materialized View dan panel status/reload Dictionary (`system.dictionaries`, `SYSTEM RELOAD DICTIONARY`) belum ada

- **Kategori / Prio / Effort**: FITUR / P3 / M
- **Lokasi**:
  - `internal/driver/clickhouse/clickhouse.go:231, 286` (`ListObjects`, mengisi `TargetTable`)
  - `frontend/src/components/layout/DatabaseExplorer.tsx:4955-4997`
- **Masalah**:
  1. `clickhouse.go:231, 286` sudah mengambil `arrayStringConcat(dependencies_table, ', ')` ke field `ObjectSummary.TargetTable`, tetapi frontend tidak pernah merendernya. Di ClickHouse, hubungan `Source Table → Materialized View → Target Table` sangat penting dipahami saat melihat skema.
  2. Setelah Dictionary ditampilkan di Explorer (CH-09), user juga membutuhkan visibilitas kesehatan dictionary dari `system.dictionaries` (`status` seperti `LOADED` vs `FAILED`, `element_count`, `bytes_allocated`, `last_exception`) dan aksi cepat `SYSTEM RELOAD DICTIONARY`.
- **Dampak**: Alur pipeline Materialized View tersembunyi dan Dictionary yang gagal muat (`FAILED`) tidak terlihat dari Explorer.
- **Cara reproduksi**: Buat tabel sumber `raw_events`, tabel tujuan `hourly_stats`, dan `CREATE MATERIALIZED VIEW mv_hourly TO hourly_stats AS ...` → di Explorer tidak ada indikasi relasi antara ketiganya.
- **Langkah perbaikan**:
  1. Di `clickhouse.go:224-235`, selain `dependencies_table` (MV yang dipicu oleh tabel sumber), baca juga target tabel dari `create_table_query` pada `MaterializedView` (`TO db.tbl`) agar node MV menampilkan `→ <target>` dan node tabel sumber menampilkan tooltip `Triggers MV: <deps>`.
  2. Di `DatabaseExplorer.tsx:4980-4995`, render badge kecil `→ {obj.targetTable}` di sebelah kanan nama Materialized View ClickHouse.
  3. Pada menu klik kanan Dictionary ClickHouse (dari CH-09), tambahkan **Dictionary Status & Info...** (membaca `SELECT status, origin, type, element_count, formatReadableSize(bytes_allocated), loading_duration, last_exception FROM system.dictionaries WHERE database = ? AND name = ?`) dan **Reload Dictionary** (`SYSTEM RELOAD DICTIONARY \`db\`.\`dict\`;`, disembunyikan saat `isReadOnly`).
- **Test yang harus ditambah**:
  - Unit test `TestExtractClickHouseMVTarget`: `CREATE MATERIALIZED VIEW default.mv TO default.agg (...) AS SELECT ...` → `"default.agg"`.
- **Kriteria selesai**:
  - [ ] Materialized View dengan klausa `TO` menampilkan target tabelnya di Explorer.
  - [ ] Dictionary memiliki aksi `Reload Dictionary` dan info status muat dari `system.dictionaries`.

---

### CH-23 — Hutang teknis duplikasi helper (`qualifiedName` vs `qualifiedCHName`, penyusunan `WHERE` 4x di `GenerateDMLPreview` & `ApplyChanges`)

- **Kategori / Prio / Effort**: TEKNIS / P3 / S
- **Lokasi**: `internal/driver/clickhouse/clickhouse.go:170-175, 761-817, 871-930`
- **Masalah**:
  1. Terdapat dua fungsi kualifikasi nama tabel dengan aturan berbeda di satu file yang sama: `qualifiedName(schema, table)` (`baris 170`, menghilangkan prefix database bila `schema == "default"`) dan `qualifiedCHName(database, schema, table, defaultDB)` (`baris 761`, selalu menyertakan `` `default`.`table` ``).
  2. Logika iterasi `sortedKeys(ch.PrimaryKey)` untuk menyusun klausa `WHERE` (`IS NULL` vs `= ...`) diduplikasi 4 kali: di `GenerateDMLPreview` (`update` baris 791-797, `delete` baris 805-811) dan `ApplyChanges` (`update` baris 885-892, `delete` baris 909-916).
- **Dampak**: Perubahan aturan quoting/kualifikasi atau casting tipe PK (lihat CH-03) rawan tidak sinkron antara preview SQL yang dilihat user dan statement aktual yang dieksekusi `ApplyChanges`.
- **Cara reproduksi**: Inspeksi `clickhouse.go:170-175` vs `761-764` dan `780-930`.
- **Langkah perbaikan**:
  1. Hapus `qualifiedName` dan gunakan satu fungsi konsisten `qualifiedCHTable(database, schema, table, defaultDB string) string` (selalu menyertakan `` `<db>`.`<table>` `` agar aman walaupun koneksi pool berada di database lain). Perbarui `TestQualifiedName` di `clickhouse_test.go`.
  2. Ekstrak helper tunggal `buildClickHouseWhereClause(pk map[string]any, colTypes map[string]string, parameterized bool) (whereSQL string, args []any, err error)` yang dipakai bersama oleh `GenerateDMLPreview` dan `ApplyChanges`.
- **Test yang harus ditambah**:
  - Unit test `TestBuildClickHouseWhereClause`: menguji kombinasi PK tunggal, komposit, nilai `nil` (`IS NULL`), dan kesetaraan struktur antara mode preview (`parameterized=false`) dan eksekusi (`parameterized=true`).
- **Kriteria selesai**:
  - [ ] Tidak ada duplikasi pembentuk nama tabel maupun klausa `WHERE` di `clickhouse.go`.
  - [ ] `go test ./internal/driver/clickhouse/...` dan `go vet ./internal/driver/clickhouse/...` lulus bersih.

---

### CH-24 — Tidak ada integration test driver ClickHouse (Native vs HTTP, tipe kompleks, mutasi, cancel, backup/restore)

- **Kategori / Prio / Effort**: TEKNIS / P3 / M
- **Lokasi**: `internal/driver/clickhouse/clickhouse_test.go` (hanya 4 unit test murni)
- **Masalah**: Paket `internal/driver/clickhouse` belum memiliki satu pun integration test terhadap server ClickHouse hidup. Seluruh jalur kritis — perbedaan protokol Native TCP (`9000`) vs HTTP (`8123`), pembacaan 20+ tipe data khas ClickHouse, `ApplyChanges` batch insert & guard mutasi, `CancelExecution` (`KILL QUERY`), `readonly=2`, dan round-trip backup/restore — belum teruji otomatis.
- **Dampak**: Regresi pada protokol HTTP vs Native atau pembaruan `clickhouse-go/v2` (seperti perubahan representasi `big.Int` dan `LowCardinality(Nullable)` di CH-02) lolos tanpa terdeteksi CI.
- **Cara reproduksi**: Jalankan `go test -v ./internal/driver/clickhouse/...` → hanya menguji fungsi string `quoteIdent`, `qualifiedName`, `generateClickHouseDDL`, dan `GenerateDMLPreview`.
- **Langkah perbaikan**:
  1. Buat file `internal/driver/clickhouse/integration_test.go` dengan build tag `//go:build integration`.
  2. Baca env `DHUB_CH_NATIVE_DSN` (mis. `clickhouse://default:@127.0.0.1:9000/default`) dan `DHUB_CH_HTTP_DSN` (mis. `http://default:@127.0.0.1:8123/default`); panggil `t.Skip` bila keduanya kosong. Jalankan seluruh suite sebagai subtest `t.Run("native", ...)` dan `t.Run("http", ...)`.
  3. Buat database sementara unik `dhub_test_<unixNano>` per test dan hapus dengan `DROP DATABASE IF EXISTS ...` di `t.Cleanup`.
  4. Cakup minimal 6 skenario:
     - Matriks tipe data (`Int64` > 2^53, `UInt64` > 2^63, `Int128`, `UInt256`, `Decimal128(38, 6)`, `DateTime64(9, 'UTC')`, `Date32`, `FixedString(8)`, `LowCardinality(Nullable(String))`, `LowCardinality(Nullable(Int32))`, `Enum8`, `UUID`, `IPv4`, `IPv6`, `Array(Int64)`, `Map(String, Int128)`, `Tuple(a String, b UInt64)`), pastikan hasil `Execute` lolos `json.Marshal` tanpa `{}` atau pointer hex.
     - `ListDatabases`, `ListObjects` (Tabel, View, Materialized View + `.inner` `IsInternal == true`, Dictionary, SQL Function), dan `GetTableStructure` (termasuk error tabel tidak ada).
     - `ApplyChanges` (batch insert, update/delete baris unik, penolakan saat `WHERE` cocok > 1 baris).
     - `CancelExecution` pada `SELECT count() FROM numbers(10000000000) WHERE sleepEachRow(0.1) == 0`.
     - Koneksi `readOnly=true`: `SELECT ... SETTINGS max_threads = 1` sukses; `INSERT` dan `CREATE TABLE` ditolak server.
     - Round-trip `DumpSQL` & restore ke database kedua.
- **Test yang harus ditambah**: Seluruh suite di `internal/driver/clickhouse/integration_test.go` seperti dirinci di atas.
- **Kriteria selesai**:
  - [ ] `DHUB_CH_NATIVE_DSN=... DHUB_CH_HTTP_DSN=... go test -tags integration -race -v ./internal/driver/clickhouse/...` lulus pada ClickHouse 24.x/25.x baik lewat protokol Native maupun HTTP.

---

## 3. Fitur yang belum ada

| ID | Fitur | Alasan |
| :--- | :--- | :--- |
| CH-15 | Partition & Parts Manager + statistik kompresi kolom (`system.parts`, `system.parts_columns`) | Operasi harian utama di ClickHouse adalah mengelola partisi (`DROP`/`DETACH`/`ATTACH`/`OPTIMIZE PARTITION`) dan mengaudit kompresi kolom, bukan `UPDATE`/`VACUUM` baris seperti OLTP |
| CH-16 | Tab `Mutations`, `Active Merges`, dan `Replicas` di Activity Monitor (+ `KILL MUTATION`) | Mutasi asinkron yang gagal dan antrean merge/replikasi adalah sumber gangguan nomor satu di cluster ClickHouse |
| CH-17 | Dukungan penuh DDL MergeTree di Table Designer (pilihan Engine, `PARTITION BY`, `ORDER BY` vs `PRIMARY KEY`, `TTL`, `CODEC`, Skipping Indexes, Projections, `ON CLUSTER`) | Tanpa klausa-klausa ini, `CreateTableModal` hanya bisa membuat tabel mainan `MergeTree()` dasar |
| CH-18 | Fast batch import biner via `PrepareBatch` & ekspor/impor `Parquet` | Menghindari error `TOO_MANY_PARTS` saat import CSV/JSONL dan mendukung format pertukaran data standar ekosistem OLAP |
| CH-19 | Varian `EXPLAIN` ClickHouse (`indexes = 1`, `ESTIMATE`, `PIPELINE`, `SYNTAX`, `AST`), server logs (`WithLogs`), dan profil `system.query_log` | Dibutuhkan untuk memverifikasi granule/partition pruning sebelum dan sesudah menjalankan query analitik besar |
| CH-22 | Visualisasi target Materialized View (`TO <table>`) & panel status/reload Dictionary (`system.dictionaries`) | Materialized View dan Dictionary adalah komponen inti ETL real-time dan lookup dimensi di ClickHouse |

Fitur tambahan opsional (belum dijadikan ID terpisah, dapat dipertimbangkan pada iterasi berikutnya):
- Autentikasi JWT ClickHouse Cloud (`Options.GetJWT` di `clickhouse-go/v2` `clickhouse_options.go:193`).
- Dukungan backup server-side ClickHouse (`BACKUP DATABASE db TO Disk(...)` / `S3(...)` dan `RESTORE`) sebagai pendamping dump SQL portabel.

---

## 4. Fitur yang sebaiknya tidak ada (HAPUS)

| ID | Apa yang dihapus / diubah | Alasan dan risiko bila dibiarkan | Cara menghapus / mengganti dengan aman |
| :--- | :--- | :--- | :--- |
| CH-03 (bagian) | Eksekusi langsung `Ctrl+S` tanpa konfirmasi & edit sel bebas pada `sorting_key` tidak unik / engine non-mutable | Di MergeTree, `sorting_key` bukan constraint unik. Mengedit 1 baris di grid dapat menimpa jutaan baris secara permanen tanpa transaksi rollback | Nonaktifkan edit pada engine `!supportsMutations`, tolak di `ApplyChanges` bila preflight `count() > 1`, dan selalu tampilkan `DmlPreviewModal` (beserta jumlah baris terdampak) sebelum menjalankan mutasi `UPDATE`/`DELETE` |
| CH-08 (bagian) | Kontrol khusus PostgreSQL `pgvector` (`PgVectorIndexModal`, `Recall Benchmark`, `2-Stage binary_quantize`, `Hybrid ts_rank_cd`) yang tampil di `VectorSearchPanel` saat koneksi ClickHouse | Seluruh tombol tersebut mengeksekusi sintaks khusus PostgreSQL/ekstensi `vector` yang pasti gagal di ClickHouse | Sembunyikan fitur khusus `pgvector` saat `driver === 'clickhouse'` dan gunakan fungsi jarak native ClickHouse (`cosineDistance`, `L2Distance`, `L1Distance`, `dotProduct`) |
| CH-09 (bagian) | Menampilkan shadow table `.inner.` dan `.inner_id.` secara langsung di daftar `tables` Explorer & mengikutkannya di Backup | Tabel internal milik Materialized View bukan tabel user; menghapus/mengubahnya merusak MV dan menggagalkan restore backup | Sembunyikan objek dengan `isInternal === true` secara default di Explorer dan kecualikan dari `DumpSQL` |
| CH-14 | Menu `Edit Database (Alter/Properties)...` di Explorer, kurung kosong `Restore Database ()...`, label `'SQL / Native'`, opsi indeks `UNIQUE`/`BTREE`/`HASH` di Designer, serta method `ClickHouseDriver.BeginTx` | Memunculkan popup "SQLite Information" pada koneksi ClickHouse, menampilkan label UI yang patah/menyesatkan, dan membuat assertion `driver.TxDriver` salah | Matikan `supportsDatabaseAlter` untuk ClickHouse, ganti label tool ke `'Portable SQL'`, ganti tab indeks ke Skipping Indexes (CH-17), dan hapus method `BeginTx` dari `ClickHouseDriver` |

---

## 5. Urutan pengerjaan

**Fase 1 — Fondasi Koneksi, Keamanan Read-Only, dan Kebenaran Tipe Data (P0 Backend)**
- Kerjakan berurutan oleh satu pelaksana karena ketiganya menyentuh cara pembukaan koneksi dan pembacaan baris:
  1. **CH-05** + **CH-01** (`session_manager.go`, `clickhouse.go` `openPool`/`dbFor`, `ConnectionDialog.tsx`, plus koordinasi `splitter.go` dengan `plan_shared.md`).
  2. **CH-02** (normalisasi `big.Int`, pointer `LowCardinality(Nullable(T))`, elemen `Array`/`Map`/`Tuple`, dan `FixedString` di `executor.go` + `clickhouse.go`; koordinasi `executor.go` dengan `plan_shared.md`).
  3. Mulai kerangka **CH-24** (`integration_test.go`) lebih awal agar seluruh perbaikan Fase 2–4 langsung diuji pada protokol Native dan HTTP.

**Fase 2 — Keamanan Mutasi Grid, Table Designer, dan Backup/Restore (P0 Data Integrity)**
- Dapat dibagi paralel antara backend dan frontend setelah Fase 1 selesai:
  - Backend: **CH-03** (`ApplyChanges` preflight guard, typed parameter cast, `SupportsMutations`, lightweight delete; sekalian rapikan duplikasi **CH-23** karena menyentuh baris `ApplyChanges` yang sama) dan **CH-06** (`internal/driver/clickhouse/dump.go` baru + `schema_backup_service.go`).
  - Frontend: **CH-04** (`CreateTableModal.tsx` parser tipe case-sensitive & guard `Nullable` pada tipe komposit).

**Fase 3 — Perbaikan Fitur Inti yang Rusak (P1)**
- Backend: **CH-07** (`executor.go` `appendLimitClickHouse`, koordinasi `plan_shared.md`) dan **CH-10** (`TabSessionDriver` + `session_id` HTTP + pool kontrol `CancelExecution`, sekalian **CH-20** di `dbFor`).
- Frontend (dapat paralel per file):
  - **CH-08** (`VectorSearchPanel.tsx` + `App.tsx`).
  - **CH-09** + **CH-14** (`DatabaseExplorer.tsx`, `RenameTableModal.tsx`, `driverCapabilities.ts` — kerjakan satu orang karena banyak menyentuh `DatabaseExplorer.tsx`).
  - **CH-11** (`gridFormatters.ts`).
  - **CH-12** (`UserManager.tsx` + helper hash password di service).

**Fase 4 — Kelengkapan Metadata & Fitur Klien ClickHouse (P2)**
- **CH-13** (`GetTableStructure` + `schema_diff_service.go`).
- **CH-15** (Partition & Parts Manager — backend + modal baru).
- **CH-16** (`ActivityMonitor.tsx` tab `Mutations`, `Merges`, `Replicas`).
- **CH-17** (`CreateTableModal.tsx` — kerjakan **setelah** CH-04 selesai karena menyentuh fungsi yang sama).
- **CH-18** (`InsertBatchRows` via `PrepareBatch` + ekspor `Parquet` di `clickhouse.go` & `export_service.go`).
- **CH-19** (`SqlWorksheet.tsx` menu `EXPLAIN` + `WithLogs` di `clickhouse.go`).

**Fase 5 — Penyempurnaan & Pengujian Akhir (P3)**
- **CH-21** (toggle `FINAL` di `App.tsx`), **CH-22** (badge `TargetTable` MV & status/reload Dictionary di `DatabaseExplorer.tsx`), dan penyelesaian penuh **CH-24**.

File yang rawan konflik merge bila dikerjakan paralel:
- `internal/driver/clickhouse/clickhouse.go` → disentuh oleh CH-01, CH-03, CH-05, CH-10, CH-11, CH-13, CH-14, CH-18, CH-19, CH-20, CH-23. Pisahkan fitur baru yang besar ke file tersendiri di paket yang sama (`dump.go`, `partitions.go`, `batch.go`, `normalize.go`).
- `internal/driver/executor.go` & `internal/driver/splitter.go` → kode bersama (CH-01, CH-02, CH-07, CH-11); wajib sinkron dengan `plan_shared.md`.
- `frontend/src/components/layout/DatabaseExplorer.tsx` → disentuh oleh CH-09, CH-14, CH-15, CH-22; kerjakan berurutan.
- `frontend/src/components/modals/CreateTableModal.tsx` → disentuh oleh CH-04, CH-14, CH-17; kerjakan CH-04 lebih dulu baru CH-17.

---

## 6. Catatan untuk pelaksana

**Menjalankan test**
- Unit test & vet (tanpa Docker):
  ```bash
  /home/tss/sdk/go1.25.0/bin/go test -v -race ./internal/driver/clickhouse/... ./internal/manager/...
  /home/tss/sdk/go1.25.0/bin/go vet ./internal/driver/clickhouse/... ./internal/manager/... ./internal/services/...
  ```
- Integration test (setelah CH-24 dibuat):
  ```bash
  DHUB_CH_NATIVE_DSN='clickhouse://default:clickhouse@127.0.0.1:9000/default' \
  DHUB_CH_HTTP_DSN='http://default:clickhouse@127.0.0.1:8123/default' \
  /home/tss/sdk/go1.25.0/bin/go test -tags integration -race -v ./internal/driver/clickhouse/...
  ```
- Frontend test & typecheck:
  ```bash
  cd frontend && npx tsc --noEmit && npx vitest run
  ```

**Menyiapkan ClickHouse lokal (Docker)**
- Menjalankan container ClickHouse tunggal dengan port Native (`9000`) dan HTTP (`8123`) aktif:
  ```bash
  docker run -d --name dhub-ch \
    -p 9000:9000 -p 8123:8123 \
    -e CLICKHOUSE_USER=default \
    -e CLICKHOUSE_PASSWORD=clickhouse \
    -e CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT=1 \
    clickhouse/clickhouse-server:24.8
  ```
  *(Catatan penting: `CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT=1` wajib diset agar user `default` memiliki izin SQL Access Control untuk menguji `CREATE USER`, `ALTER USER`, `GRANT`, dan `REVOKE` pada CH-12!)*

**Jebakan umum ClickHouse & `clickhouse-go/v2`**
- **Tipe data ClickHouse bersifat case-sensitive**: `UInt64`, `String`, `FixedString(16)`, `DateTime64(3)`, `LowCardinality(String)`, `Nullable(Int32)`. Jangan pernah memanggil `strings.ToUpper` atau `.toUpperCase()` pada nama tipe ClickHouse.
- **`Nullable` tidak boleh membungkus tipe komposit**: `Array`, `Map`, `Tuple`, `Nested`, `JSON`, `Dynamic`, `Variant`, dan tipe Geo akan selalu error di ClickHouse bila dibungkus `Nullable(...)`. Untuk kolom array kosong, nilai default alaminya sudah `[]`.
- **`LowCardinality` harus berada di luar `Nullable`**: urutan yang sah di ClickHouse adalah `LowCardinality(Nullable(String))`, **bukan** `Nullable(LowCardinality(String))`!
- **`stdDriver.ExecContext` selalu mengembalikan `RowsAffected == 0`** (`clickhouse_std.go:283`): jangan pernah mengandalkan `res.RowsAffected()` untuk mengecek apakah baris di ClickHouse benar-benar ter-update atau ter-delete.
- **Perbedaan placeholder `?` vs `PrepareBatch`**: `db.ExecContext(ctx, "INSERT ... VALUES (?)", x)` melakukan interpolasi string SQL di sisi klien (`bind.go`), sedangkan `tx.PrepareContext(ctx, "INSERT INTO tbl (col)")` mengirim blok kolom biner Native. Untuk bulk insert/import, selalu gunakan jalur batch biner (CH-18).
- **Jangan pakai `net/url.Parse` untuk DSN ClickHouse di Go 1.26+**: `net/url.Parse` menolak DSN multi-host `clickhouse://h1:9000,h2:9000/db`; selalu gunakan `chdriver.ParseDSN` atau `github.com/ClickHouse/clickhouse-go/v2/lib/churl.Parse`.
- **Hal yang sudah benar dan jangan dirusak**:
  - `Int64` dan `UInt64` di luar rentang aman integer JavaScript (`±9007199254740991`) pada kolom skalar sudah dikonversi ke `string` di `executor.go:224-252`.
  - `Decimal32`/`64`/`128`/`256` dan `UUID` pada kolom skalar sudah kembali sebagai `string` presisi penuh melalui `driver.Valuer` di `clickhouse_std.go:441-447`.
  - `Execute` sudah menyematkan `query_id = "dhub-" + ExecutionID` (`clickhouse.go:603-609`) dan metrik progres baca/tulis lewat `chdriver.WithProgress` (`clickhouse.go:624-656`).
