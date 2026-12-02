# Rencana Perbaikan Driver SQLite — DHub

Tanggal review: 2026-11-27. Commit basis: f61b076.

## 0. Cakupan

| Area | File | Catatan |
| :--- | :--- | :--- |
| Backend driver | `internal/driver/sqlite/sqlite.go` (620 baris) | Seluruh file direview |
| Test driver | `internal/driver/sqlite/sqlite_test.go` (327 baris) | 6 test |
| Pembuatan driver | `internal/manager/session_manager.go:301-310` (`createDriver`, `case "sqlite"`) | |
| Service (cabang SQLite) | `internal/services/backup_tools.go` (79-80, 411-431, 653, 701-1040, 1049-1130), `internal/services/schema_backup_service.go:870-922, 1400-1403`, `internal/services/schema_ddl_service.go:392-394`, `internal/services/export_service.go:290`, `internal/services/query_service.go:298-345, 541-559` | |
| Kode bersama (hanya cabang `sqlite`) | `internal/driver/executor.go:151-153` (`normalizeScannedValue`), `internal/driver/splitter.go:1067-1073` (`IsReadOnlySafeQueryForDialect`) | Akar masalah lain di kode bersama → plan_shared.md |
| Frontend | `frontend/src/utils/driverCapabilities.ts:204-210, 355-362`, `components/modals/ConnectionDialog.tsx`, `components/modals/CreateTableModal.tsx`, `components/layout/DatabaseExplorer.tsx`, `components/modals/RenameTableModal.tsx`, `App.tsx:817-875, 1144-1212`, `components/grid/DataGrid.tsx` | |
| Library | `modernc.org/sqlite v1.62.0` (go.mod:18), engine SQLite 3.54.1 (`SELECT sqlite_version()`) | Mendukung `RegisterAuthorizer`, `RegisterConnectionHook`, `NewBackup`, `PRAGMA table_list` |

Hasil verifikasi:
- `go test ./internal/driver/sqlite/...` → **lulus** (`ok dhub/internal/driver/sqlite 0.128s`).
- `go vet ./internal/driver/... ./internal/manager/...` → **bersih** (exit 0).
- Reproduksi dilakukan di salinan repo `/tmp/slrev` (bukan di repo) dengan test eksperimen. Semua klaim bertanda "Terverifikasi" di bawah sudah dijalankan.

## 1. Ringkasan temuan

| ID | Judul | Kategori | Prio | Effort |
| :--- | :--- | :--- | :--- | :--- |
| SL-01 | Mode read-only bisa dibobol (`mode=ro` diabaikan, `PRAGMA query_only(OFF)` lolos) | BUG | P0 | M |
| SL-02 | Edit grid pada tabel di database ATTACH ditulis ke tabel `main` | BUG | P0 | S |
| SL-03 | Edit sel BLOB menyimpan teks `'0x…'`; BLOB di kolom tanpa tipe dikirim sebagai byte mentah | BUG | P0 | M |
| SL-04 | Backup native SQLite menghasilkan dump rusak / tidak bisa direstore | BUG | P0 | M |
| SL-05 | Path yang tidak ada diam-diam dibuat sebagai DB kosong (juga saat read-only) | BUG | P1 | S |
| SL-06 | Driver memaksa `journal_mode=WAL` permanen pada file user; pragma tidak konsisten | HAPUS | P1 | S |
| SL-07 | Parsing trigger salah (event, body, WHEN hilang) | BUG | P1 | S |
| SL-08 | Metadata foreign key hilang (kolom `to` NULL) dan FK komposit terpecah | BUG | P1 | S |
| SL-09 | Transaksi manual memblokir seluruh koneksi (explorer, tab lain timeout) | BUG | P1 | M |
| SL-10 | Truncate SQLite gagal di tengah jalan setelah data terhapus | BUG | P1 | S |
| SL-11 | ALTER TABLE dari CreateTableModal diam-diam mengabaikan perubahan | BUG | P1 | M |
| SL-12 | Urutan PK komposit salah; `IsAutoIncr` salah untuk WITHOUT ROWID / `INTEGER PRIMARY KEY DESC` | BUG | P2 | S |
| SL-13 | Error metadata ditelan (tabel tidak ada → struktur kosong tanpa error) | BUG | P2 | S |
| SL-14 | `ListObjects`: filter `LIKE 'sqlite_%'` salah; shadow table FTS ikut tampil | BUG | P2 | S |
| SL-15 | Explorer: trigger masuk folder "tables"; DB `temp`/ATTACH tidak tampil | BUG | P2 | M |
| SL-16 | Rename view memakai `ALTER TABLE` → selalu gagal | BUG | P2 | S |
| SL-17 | Buat file database SQLite baru dari UI | FITUR | P2 | S |
| SL-18 | Menu maintenance: VACUUM, VACUUM INTO, ANALYZE, optimize, integrity/foreign_key check, checkpoint | FITUR | P2 | M |
| SL-19 | ALTER TABLE lengkap via table rebuild (prosedur 12 langkah) | FITUR | P2 | L |
| SL-20 | Kelola database ATTACH (attach/detach dari UI) | FITUR | P2 | M |
| SL-21 | Edit tabel tanpa PK memakai `rowid` | FITUR | P2 | M |
| SL-22 | Viewer/editor BLOB (hex, import/export file) | FITUR | P2 | M |
| SL-23 | Metadata index tidak lengkap (index ekspresi, partial, DESC) | BUG | P3 | S |
| SL-24 | Preview DML salah format untuk `[]byte`/bool/time; pesan error insert keliru | BUG | P3 | S |
| SL-25 | Panel info database & editor pragma | FITUR | P3 | M |
| SL-26 | CreateTableModal: opsi STRICT/WITHOUT ROWID, NOT NULL PK non-integer, default ekspresi, savepoint | FITUR | P3 | S |
| SL-27 | Kode/teks khusus SQLite yang mati atau menyesatkan | HAPUS | P3 | S |
| SL-28 | Hutang teknis driver (duplikasi helper, test hilang/tidak relevan) | TEKNIS | P3 | S |
| SL-29 | SSH tunnel tetap dibuka untuk koneksi SQLite bila `sshEnabled` tersisa (perlu verifikasi) | BUG | P3 | S |

Jumlah: P0 = 4, P1 = 7, P2 = 11, P3 = 7.

## 2. Detail temuan

### SL-01 — Mode read-only bisa dibobol (`mode=ro` diabaikan, `PRAGMA query_only(OFF)` lolos)
- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - `internal/driver/sqlite/sqlite.go:40-49` (`NewSQLiteDriverWithOptions`)
  - `modernc.org/sqlite@v1.62.0/conn.go:79-90, 115-121` (`newConn`): untuk DSN yang **tidak** diawali `file:`, bagian `?…` dibuang sebelum `sqlite3_open_v2`, dan file selalu dibuka dengan `SQLITE_OPEN_READWRITE|SQLITE_OPEN_CREATE`.
  - Kode bersama: `internal/driver/splitter.go:1067-1073` (`IsReadOnlySafeQueryForDialect`) hanya menolak PRAGMA yang mengandung `=`.
- **Masalah**: DSN read-only dibuat `"/path/db.sqlite?mode=ro&_pragma=query_only(ON)&…"`. Karena tidak diawali `file:`, `mode=ro` tidak pernah sampai ke SQLite. Satu-satunya pelindung adalah `PRAGMA query_only=ON`, yang bisa dimatikan oleh user. Validator read-only aplikasi menganggap `PRAGMA query_only(OFF)` dan `PRAGMA user_version(5)` aman karena tidak ada tanda `=`.
- **Dampak**: Koneksi yang ditandai read-only (mis. produksi) bisa diubah: header file (`user_version`, `application_id`), `journal_mode`, bahkan `schema_version` (bisa merusak database). Setelah `query_only` mati, jalur lain yang tidak lewat validator (mis. fitur service yang lupa cek read-only) juga bisa menulis.
- **Cara reproduksi** (Terverifikasi):
  1. Buat koneksi SQLite ke file yang sudah ada, centang Read-only.
  2. Di editor jalankan `PRAGMA query_only(OFF);` → sukses.
  3. Jalankan `PRAGMA user_version(5);` → sukses. `PRAGMA user_version;` → `5`.
  4. Di level driver (tanpa validator), `INSERT INTO t VALUES(3,'c')` juga sukses setelah langkah 2.
- **Langkah perbaikan**:
  1. Di `sqlite.go` tambahkan helper pembuat URI:
     ```go
     // buildFileURI mengubah path biasa menjadi URI "file:" agar parameter mode=… dibaca SQLite.
     func buildFileURI(path string, params url.Values) (string, error) {
         abs, err := filepath.Abs(path)
         if err != nil { return "", err }
         p := filepath.ToSlash(abs)
         if runtime.GOOS == "windows" && !strings.HasPrefix(p, "/") {
             p = "/" + p // file:///C:/data/x.db
         }
         u := url.URL{Scheme: "file", Path: p, RawQuery: params.Encode()}
         return u.String(), nil
     }
     ```
     Path dengan spasi/`#`/`?` otomatis di-escape (terverifikasi: `x y#.db` → `file:///…/x%20y%23.db`).
  2. Bila input user sudah diawali `file:`, jangan dibungkus ulang. Cukup tambahkan `mode=ro` bila belum ada (logika `sep` yang sekarang boleh dipakai).
  3. Untuk read-only, buka DB lewat instance driver sendiri dengan authorizer (fitur modernc v1.62.0, `authorizer.go:140`):
     ```go
     type sqliteConnector struct{ d *sqlite.Driver; dsn string }
     func (c sqliteConnector) Connect(context.Context) (sqldriver.Conn, error) { return c.d.Open(c.dsn) }
     func (c sqliteConnector) Driver() sqldriver.Driver { return c.d }

     var readOnlyInfoPragmas = map[string]bool{
         "table_info": true, "table_xinfo": true, "table_list": true, "index_list": true,
         "index_info": true, "index_xinfo": true, "foreign_key_list": true,
         "foreign_key_check": true, "integrity_check": true, "quick_check": true,
     }

     func readOnlyAuthorizer(action sqlite.AuthorizerActionCode, a1, a2, db, tv string) sqlite.AuthorizerReturnCode {
         switch action {
         case sqlite.AuthSelect, sqlite.AuthRead, sqlite.AuthFunction,
             sqlite.AuthTransaction, sqlite.AuthSavepoint, sqlite.AuthRecursive:
             return sqlite.AuthorizerOK
         case sqlite.AuthPragma:
             name := strings.ToLower(a1)
             if a2 == "" { return sqlite.AuthorizerOK } // PRAGMA tanpa argumen = baca
             if readOnlyInfoPragmas[name] { return sqlite.AuthorizerOK }
             return sqlite.AuthorizerDeny
         }
         return sqlite.AuthorizerDeny
     }
     ```
     Lalu di `NewSQLiteDriverWithOptions` untuk `readOnly`:
     ```go
     d := &sqlite.Driver{}
     d.RegisterConnectionHook(func(c sqlite.ExecQuerierContext, _ string) error {
         return c.(sqlite.AuthorizerRegisterer).RegisterAuthorizer(readOnlyAuthorizer)
     })
     db := sql.OpenDB(sqliteConnector{d: d, dsn: dsn}) // dsn = buildFileURI(path, mode=ro + busy_timeout)
     ```
     Prototipe ini sudah diuji di `/tmp`: SELECT, `PRAGMA table_info(t)`, `PRAGMA user_version`, BEGIN/ROLLBACK lolos; `PRAGMA query_only(OFF)`, `PRAGMA user_version(5)`, INSERT, ATTACH, `VACUUM INTO` ditolak dengan `authorization denied (23)`.
  4. Tetap pertahankan `_pragma=query_only(ON)` sebagai lapisan kedua.
  5. Kode bersama: validator harus menolak PRAGMA dengan argumen dalam kurung untuk pragma yang mengubah state. Akar masalah di kode bersama, lihat plan_shared.md (cukup rujuk; jangan ubah splitter dari tugas ini kecuali koordinasi).
- **Test yang harus ditambah** (`sqlite_test.go`):
  - `TestReadOnlyRejectsWrites`: buat file via driver rw, `CREATE TABLE t(id INTEGER PRIMARY KEY); INSERT INTO t VALUES(1)`, tutup. Buka read-only. Untuk tiap SQL berikut `Execute` harus mengembalikan error: `PRAGMA query_only(OFF)`, `PRAGMA user_version(5)`, `PRAGMA journal_mode(DELETE)`, `INSERT INTO t VALUES(2)`, `ATTACH '<tmp>/n.db' AS n`, `VACUUM INTO '<tmp>/v.db'`. Setelah itu buka rw lagi: `PRAGMA user_version` = 0, `SELECT count(*) FROM t` = 1, file `n.db` dan `v.db` tidak ada.
  - `TestReadOnlyAllowsMetadata`: pada koneksi read-only `ListDatabases`, `ListObjects`, `GetTableStructure("main","main","t")`, `ServerInfo`, `SELECT * FROM t` berhasil.
  - `TestBuildFileURI`: input `/tmp/a b#.db` → `file:///tmp/a%20b%23.db?…`; input `file:x.db?cache=shared` tidak dibungkus ulang.
- **Kriteria selesai**:
  - [ ] DSN read-only selalu berbentuk `file:` dengan `mode=ro`.
  - [ ] Authorizer terpasang pada setiap koneksi read-only (cek via test, bukan asumsi).
  - [ ] Dua test di atas lulus; test lama tetap lulus.

### SL-02 — Edit grid pada tabel di database ATTACH ditulis ke tabel `main`
- **Kategori / Prio / Effort**: BUG / P0 / S
- **Lokasi**:
  - `internal/driver/sqlite/sqlite.go:425` (`GenerateDMLPreview`) dan `:485` (`ApplyChanges`): `qTable := quoteIdent(table)`; parameter `database`/`schema` diabaikan.
  - `internal/driver/sqlite/sqlite.go:82-90` (`resolveSQLiteDB`): `database` selalu menang atas `schema`.
  - `frontend/src/App.tsx:1163-1175`: untuk query `SELECT * FROM aux.parent`, kualifier `aux` dimasukkan ke `schema`, sedangkan `db` tetap `main` (hanya MySQL yang mengisi keduanya).
- **Masalah**: Database yang di-ATTACH tetap hidup karena pool hanya punya satu koneksi (`SetMaxOpenConns(1)`), sehingga user bisa query `aux.parent` lalu mengedit hasilnya di grid. Struktur dibaca dari `main.parent` (karena `database="main"` menang), dan DML ditulis tanpa kualifier sehingga mengenai `main.parent`.
- **Dampak**: Kehilangan/korupsi data. Kasus umum: user ATTACH salinan backup dengan nama tabel yang sama untuk dibandingkan, lalu menghapus baris di salinan → baris di database utama yang terhapus.
- **Cara reproduksi** (Terverifikasi di level driver):
  ```sql
  ATTACH DATABASE '/tmp/b.db' AS aux;
  CREATE TABLE aux.parent(id INTEGER PRIMARY KEY, v TEXT);
  INSERT INTO aux.parent VALUES(1,'aux');
  INSERT INTO main.parent VALUES(1);
  ```
  `ApplyChanges(ctx, "aux", "aux", "parent", [{Type:"delete", PrimaryKey:{"id":1}}])` → sukses, lalu `main.parent` berisi 0 baris dan `aux.parent` tetap 1 baris.
- **Langkah perbaikan**:
  1. Ubah `resolveSQLiteDB` agar `schema` bukan-`main` menang (karena di SQL SQLite kualifier `x.tabel` adalah nama schema/DB attach):
     ```go
     func resolveSQLiteDB(database, schema string) string {
         sc, db := strings.TrimSpace(schema), strings.TrimSpace(database)
         if sc != "" && !strings.EqualFold(sc, "main") { return sc }
         if db != "" { return db }
         return "main"
     }
     ```
  2. Tambahkan helper `qualifiedTable(database, schema, table string) string { return quoteSQLiteIdent(resolveSQLiteDB(database, schema)) + "." + quoteSQLiteIdent(table) }`.
  3. Pakai helper itu di `GenerateDMLPreview` (baris 425) dan `ApplyChanges` (baris 485) menggantikan `quoteIdent(table)`.
  4. Di `App.tsx:1169-1176` ubah kondisi `if (isMy)` menjadi `if (isMy || driver === 'sqlite')` agar `db` dan `schema` sama-sama berisi kualifier untuk SQLite.
- **Test yang harus ditambah**:
  - `TestApplyChangesAttachedDatabase`: siapkan seperti reproduksi. Panggil `ApplyChanges("aux","aux","parent", delete id=1)` → `main.parent` count = 1, `aux.parent` count = 0. Ulangi dengan argumen `("main","aux",…)` → hasil sama.
  - `TestGenerateDMLPreviewQualified`: preview update di `("main","aux","parent")` → string berisi `UPDATE "aux"."parent" SET`.
  - `TestGetTableStructureAttached`: `GetTableStructure("main","aux","parent")` mengembalikan kolom `id, v` (milik aux).
- **Kriteria selesai**:
  - [ ] Semua DML driver memakai nama tabel berkualifikasi.
  - [ ] Test di atas lulus.
  - [ ] Edit hasil query `SELECT * FROM aux.parent` di UI mengubah `aux.parent` (uji manual).

### SL-03 — Edit sel BLOB menyimpan teks `'0x…'`; BLOB di kolom tanpa tipe dikirim sebagai byte mentah
- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - Kode bersama, cabang SQLite: `internal/driver/executor.go:151-153` (`normalizeScannedValue`): hanya kolom yang tipe deklarasinya persis `blob` yang diubah ke `"0x" + hex`.
  - `internal/driver/sqlite/sqlite.go:478-574` (`ApplyChanges`): nilai string dari grid langsung di-bind sebagai TEXT.
  - Frontend `components/grid/DataGrid.tsx`: tidak ada penanganan blob (grep `blob` kosong).
- **Masalah**:
  1. Grid menampilkan BLOB sebagai string `0x00ff10`. Saat user mengedit sel itu, `ApplyChanges` menyimpan string `'0x00ff11'` dengan storage class TEXT.
  2. Kolom tanpa tipe (`raw`), tipe lain (`BYTEA`, `BINARY`, `VARBINARY`) atau ekspresi (`SELECT x'00ff'`) berisi BLOB dikembalikan sebagai `string(b)` → byte tidak valid UTF-8 rusak saat dikirim lewat JSON.
  3. Tabel dengan PK BLOB tidak bisa diedit: `WHERE k = '0x0102'` tidak cocok dengan blob.
- **Dampak**: Data biner rusak diam-diam (tipe berubah dari BLOB ke TEXT). Gambar/berkas di DB tidak bisa dipakai lagi oleh aplikasi pemiliknya.
- **Cara reproduksi** (Terverifikasi):
  ```sql
  CREATE TABLE bl(id INTEGER PRIMARY KEY, data BLOB, raw);
  INSERT INTO bl VALUES(1, x'00ff10', x'c328');
  SELECT * FROM bl;            -- data = "0x00ff10", raw = byte mentah tidak valid
  ```
  `ApplyChanges("main","main","bl", update id=1 data="0x00ff11")` lalu `SELECT typeof(data), data FROM bl` → `text | 0x00ff11`.
- **Langkah perbaikan**:
  1. Baca: di `executor.go:151` ubah kondisi menjadi `if dialect == "sqlite" { return "0x" + hex.EncodeToString(b) }`. modernc mengembalikan `[]byte` hanya untuk storage class BLOB (TEXT dikembalikan sebagai `string`), jadi aman. Ini file bersama: koordinasikan, lihat plan_shared.md.
  2. Tulis: di `ApplyChanges`, sebelum loop, ambil tipe kolom sekali: `PRAGMA <db>.table_xinfo(<tabel>)` → `map[kolomLower]declType`.
  3. Tambahkan fungsi:
     ```go
     var hexBlobRe = regexp.MustCompile(`^0[xX]([0-9a-fA-F]{2})*$`)
     // sqliteBindValue mengubah "0x…" menjadi []byte untuk kolom berafinitas BLOB.
     func sqliteBindValue(declType string, v any) any {
         s, ok := v.(string)
         if !ok || !hexBlobRe.MatchString(s) { return v }
         t := strings.ToUpper(strings.TrimSpace(declType))
         if t == "" || strings.Contains(t, "BLOB") || strings.Contains(t, "BINARY") || t == "BYTEA" {
             b, _ := hex.DecodeString(s[2:])
             return b
         }
         return v
     }
     ```
     Pakai untuk nilai `Changes` dan `PrimaryKey`. Aturan afinitas BLOB SQLite: tipe kosong atau mengandung "BLOB".
  4. `GenerateDMLPreview`/`formatSQLVal`: format `[]byte` sebagai `X'…'` (lihat SL-24).
  5. Dokumentasikan di `docs/USER_GUIDE.md`: di kolom BLOB/tanpa tipe, teks `0x…` dianggap hex.
- **Test yang harus ditambah**:
  - `TestBlobReadIsHex`: data seperti reproduksi; `Execute("SELECT data, raw, x'00ff' AS lit FROM bl")` → `"0x00ff10"`, `"0xc328"`, `"0x00ff"`.
  - `TestApplyChangesBlobRoundTrip`: update `data="0x00ff11"` → `SELECT typeof(data), hex(data)` = `blob`, `00FF11`.
  - `TestApplyChangesBlobPrimaryKey`: `CREATE TABLE bk(k BLOB PRIMARY KEY, v); INSERT INTO bk VALUES(x'0102','a')`; update `PrimaryKey{"k":"0x0102"}`, `Changes{"v":"b"}` → affected 1.
  - `TestApplyChangesTextColumnKeeps0x`: kolom `TEXT` diisi `"0xff"` → `typeof` = `text`.
- **Kriteria selesai**:
  - [ ] Tidak ada BLOB yang terkirim sebagai byte mentah ke frontend.
  - [ ] Edit BLOB menyimpan storage class `blob`.
  - [ ] Empat test lulus.

### SL-04 — Backup native SQLite menghasilkan dump rusak / tidak bisa direstore
- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - `internal/services/schema_backup_service.go:870-922` (cabang `case "sqlite"` di backup): jalur native dipakai bila `sqlite3` adalah tool portable DHub atau tidak ditemukan.
  - `internal/services/backup_tools.go:701` (`backupDatabaseNativeSQL`): header `SET FOREIGN_KEY_CHECKS = 0` hanya untuk MySQL (`:802`), tidak ada `PRAGMA foreign_keys=OFF` untuk SQLite; data dibaca lewat `drv.Execute` (`:897`) sehingga melewati `normalizeScannedValue`; trigger ditulis ulang dari `Timing/Event/Statement` hasil parsing (`:998-1000`).
  - `internal/services/backup_tools.go:1049-1130` (`restoreDatabaseNativeSQL`): tiap statement autocommit, tanpa transaksi.
- **Masalah**:
  1. BLOB ditulis sebagai string `'0x…'` (akibat SL-03) → setelah restore menjadi TEXT.
  2. Trigger direkonstruksi dengan event yang salah dan tanpa klausa `WHEN`/`UPDATE OF` (akibat SL-07).
  3. Tabel diurutkan alfabetis (`ListObjects ... ORDER BY name`). Koneksi rw memakai `foreign_keys(ON)` (`sqlite.go:52`), jadi `INSERT` ke tabel anak sebelum induk gagal, dan `DROP TABLE IF EXISTS induk` gagal bila ada baris anak (terverifikasi: `FOREIGN KEY constraint failed (787)`).
  4. Virtual table FTS5 dan shadow table-nya (`ft_data`, `ft_idx`, …) semua di-dump sebagai tabel biasa → restore gagal karena shadow table sudah dibuat oleh `CREATE VIRTUAL TABLE`.
  5. `sqlite_sequence` tidak ikut (difilter `NOT LIKE 'sqlite_%'`), jadi counter AUTOINCREMENT hilang.
  6. Bila `conn.FilePath` kosong (path tersimpan di `Host`/`DatabaseName`, yang diterima oleh `createDriver` di `session_manager.go:303-309`), tidak ada cabang yang jalan dan backup "sukses" tanpa isi.
- **Dampak**: User mengira punya backup, ternyata data biner rusak, trigger berubah perilaku, atau restore gagal di tengah dengan DB setengah terisi.
- **Cara reproduksi**: buat DB dengan `parent/child` (FK), kolom BLOB, trigger `AFTER UPDATE ... WHEN`, tabel FTS5. Jalankan Backup (format SQL) tanpa `sqlite3` di PATH. Restore ke file baru → gagal pada FK atau shadow table; bila dipaksa lolos, `typeof(blob)` = `text`.
- **Langkah perbaikan**:
  1. Tambahkan di driver SQLite (file baru `internal/driver/sqlite/dump.go`):
     - `func (s *SQLiteDriver) BackupToFile(ctx context.Context, dbName, dst string) error` → `VACUUM <db> INTO ?` (snapshot konsisten, hasilnya file `.db`). Tolak bila `dst` sudah ada.
     - `func (s *SQLiteDriver) DumpSQL(ctx context.Context, dbName string, w io.Writer, tables []string, schemaOnly bool) error`:
       - Tulis `PRAGMA foreign_keys=OFF;\nBEGIN TRANSACTION;`.
       - Daftar objek dari `SELECT name, type FROM pragma_table_list WHERE schema=?`; lewati `type='shadow'` dan nama `sqlite_%` kecuali `sqlite_sequence`.
       - DDL: `sql` dari `sqlite_master` apa adanya (termasuk `CREATE VIRTUAL TABLE`).
       - Data: `SELECT quote(c1)||','||quote(c2)... FROM <db>.<tabel>`; fungsi `quote()` SQLite menghasilkan literal yang tepat (`X'..'`, integer 64-bit utuh, real presisi penuh, teks ter-escape). Jangan lewat `normalizeScannedValue`.
       - Setelah data: index, trigger, view dari `sqlite_master.sql` apa adanya (`type IN ('index','trigger','view') AND sql IS NOT NULL`).
       - `sqlite_sequence`: `DELETE FROM sqlite_sequence; INSERT INTO sqlite_sequence VALUES(...)` bila tabel itu ada.
       - Tutup dengan `COMMIT;`.
  2. Di `schema_backup_service.go:870`: untuk SQLite, bila `drv` mengimplementasikan `DumpSQL`, pakai itu sebagai jalur native (ganti panggilan `backupDatabaseNativeSQL`). Bila user memilih format "file database", pakai `BackupToFile`.
  3. Resolusi path: buat helper `manager.ResolveSQLitePath(cfg store.ConnectionConfig) string` (isi sama dengan `session_manager.go:303-309`) dan pakai di backup. Kembalikan error "SQLite file path is empty" bila kosong.
  4. Restore SQLite: jalankan dump di dalam satu transaksi (dump sudah berisi `BEGIN/COMMIT`; pastikan statement `BEGIN` tidak dipecah). Bila satu statement gagal, jalankan `ROLLBACK` sebelum mengembalikan error, karena koneksi tunggal akan tertinggal di dalam transaksi. Perubahan umum pada `restoreDatabaseNativeSQL` adalah kode bersama, lihat plan_shared.md.
- **Test yang harus ditambah** (`internal/driver/sqlite/dump_test.go`):
  - `TestDumpSQLRoundTrip`: sumber berisi `parent(id INTEGER PRIMARY KEY AUTOINCREMENT)`, `child(id, pid REFERENCES parent(id))`, `bl(data BLOB)` dengan `x'00ff'`, `big(id)` = `9007199254740993`, `r(x REAL)` = `0.1`, teks `'it''s\nline'`, trigger `AFTER UPDATE ON child WHEN new.pid > 0 BEGIN ... END`, `CREATE VIRTUAL TABLE ft USING fts5(body)` dengan 1 baris. `DumpSQL` → `Execute` ke DB baru. Expected: untuk setiap tabel `SELECT quote(*)…` sama persis; `sql` trigger identik; `PRAGMA integrity_check` = `ok`; `PRAGMA foreign_key_check` kosong; `SELECT seq FROM sqlite_sequence WHERE name='parent'` sama.
  - `TestBackupToFile`: `BackupToFile` lalu buka file hasil → jumlah baris sama; memanggil lagi ke path yang sama → error.
- **Kriteria selesai**:
  - [ ] Backup SQLite native tidak memakai `drv.Execute` untuk data.
  - [ ] Round-trip test lulus.
  - [ ] Backup dengan path kosong mengembalikan error, bukan sukses.

### SL-05 — Path yang tidak ada diam-diam dibuat sebagai DB kosong (juga saat read-only)
- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**: `internal/driver/sqlite/sqlite.go:32-37` (`os.MkdirAll`), `:57` (open selalu dengan `SQLITE_OPEN_CREATE`, lihat SL-01); `internal/manager/session_manager.go:303-310` (fallback ke `cfg.Host`, lalu `cfg.DatabaseName`).
- **Masalah**: Salah ketik path (`/data/app.db` → `/data/ap.db`) langsung membuat file kosong, tanpa error. Folder induk juga dibuat. Path `~/x.db` membuat folder literal `~` di direktori kerja proses. Koneksi read-only ke file yang tidak ada juga membuat file 0 byte (terverifikasi: `ro_missing.db` muncul). Fallback ke `DatabaseName` bisa membuat file bernama `main` di direktori kerja.
- **Dampak**: User melihat database "kosong" dan mengira datanya hilang; file sampah tersebar di disk.
- **Cara reproduksi** (Terverifikasi): `NewSQLiteDriver("/tmp/x/typo/x.db")` → `Ping` sukses, file dibuat. `NewSQLiteDriverWithOptions("<dir>/ro_missing.db", true)` → `Ping` sukses, file dibuat.
- **Langkah perbaikan**:
  1. Ganti signature menjadi struct opsi (pertahankan wrapper lama untuk test):
     ```go
     type Options struct {
         ReadOnly        bool
         CreateIfMissing bool // hanya true dari alur "New database file" (SL-17)
     }
     func Open(path string, opt Options) (*SQLiteDriver, error)
     ```
  2. Ekspansi `~` ke `os.UserHomeDir()`. Tolak path relatif dengan error jelas ("SQLite path must be absolute").
  3. Bila `!CreateIfMissing` dan bukan memori: `os.Stat(path)`; bila tidak ada → error `sqlite database file not found: <path>`. Pakai `mode=rw` (bukan `rwc`) pada URI agar SQLite juga tidak membuat file.
  4. Hapus `os.MkdirAll` kecuali `CreateIfMissing`.
  5. `session_manager.go:303-310`: hapus fallback ke `cfg.DatabaseName`; panggil `sqlite.Open(path, sqlite.Options{ReadOnly: cfg.IsReadOnly})`.
- **Test yang harus ditambah**:
  - `TestOpenMissingFileFails`: path tidak ada, `Options{}` → error berisi `not found`; file tetap tidak ada. Sama untuk `ReadOnly: true`.
  - `TestOpenCreateIfMissing`: `Options{CreateIfMissing: true}` → file dibuat.
  - `TestOpenExpandsHome`: path `~/…` di-resolve ke home (pakai `t.Setenv("HOME", tmp)`).
- **Kriteria selesai**:
  - [ ] Tidak ada file/folder dibuat saat membuka koneksi biasa.
  - [ ] Test lulus; `newTestDriver` di test lama diubah memakai `CreateIfMissing: true`.

### SL-06 — Driver memaksa `journal_mode=WAL` permanen pada file user; pragma tidak konsisten
- **Kategori / Prio / Effort**: HAPUS / P1 / S
- **Lokasi**: `internal/driver/sqlite/sqlite.go:50-56` (`NewSQLiteDriverWithOptions`).
- **Masalah**: Untuk path tanpa `?`, DSN menambahkan `journal_mode(WAL)` dan `synchronous(NORMAL)`. `journal_mode=WAL` **tersimpan permanen di file**. Membuka DB milik aplikasi lain di DHub mengubah mode journal file tersebut dan membuat `-wal`/`-shm` (terverifikasi: `a.db-wal`, `a.db-shm` muncul). Mode WAL tidak bekerja di network filesystem dan media read-only. Selain itu: path dengan `?` hanya mendapat `busy_timeout` (tanpa `foreign_keys`, terverifikasi `PRAGMA foreign_keys` = 0, `journal_mode` = `delete`), dan `:memory:` tidak mendapat pragma apa pun.
- **Dampak**: Klien DB mengubah format file user tanpa izin. Aplikasi lama yang membaca file (atau yang menyalin hanya `.db` tanpa `-wal`) bisa kehilangan transaksi terbaru.
- **Cara reproduksi** (Terverifikasi): buat DB dengan `sqlite3` (mode delete), buka di DHub, tutup. `sqlite3 file.db 'PRAGMA journal_mode'` → `wal`.
- **Langkah perbaikan**:
  1. Hapus `_pragma=journal_mode(WAL)` dan `_pragma=synchronous(NORMAL)` dari DSN default.
  2. Selalu tambahkan `busy_timeout(10000)` dan `foreign_keys(ON)` untuk koneksi rw, termasuk path yang punya `?` dan `:memory:` (cek `strings.Contains(dsn, "foreign_keys")` dulu agar pilihan user tidak ditimpa).
  3. Opsional (P3): opsi koneksi `journalMode` di `optionsJson` (default: biarkan apa adanya).
  4. Catat di USER_GUIDE: file yang sudah terlanjur jadi WAL bisa dikembalikan dengan `PRAGMA journal_mode=DELETE`.
- **Test yang harus ditambah**:
  - `TestOpenDoesNotChangeJournalMode`: buat file dengan `PRAGMA journal_mode=DELETE`, buka via driver, jalankan SELECT, tutup → `PRAGMA journal_mode` = `delete`, tidak ada file `-wal`.
  - `TestForeignKeysOnForAllDSNForms`: path biasa, path dengan `?_pragma=cache_size(1000)`, dan `:memory:` → `PRAGMA foreign_keys` = 1.
- **Kriteria selesai**:
  - [ ] Driver tidak menulis journal mode.
  - [ ] Pragma koneksi konsisten untuk semua bentuk DSN.

### SL-07 — Parsing trigger salah (event, body, WHEN hilang)
- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**: `internal/driver/sqlite/sqlite.go:576-602` (`parseSQLiteTriggerSQL`), dipakai di `:275-289` (`GetTableStructure`). Konsumen: `CreateTableModal.tsx:1354-1385` (ALTER trigger), `backup_tools.go:998-1000` (backup).
- **Masalah**:
  - Event dicari dengan `strings.Contains` pada seluruh SQL, urutan INSERT → UPDATE → DELETE. Trigger `AFTER UPDATE ON child BEGIN INSERT INTO log …` terbaca `INSERT`.
  - Body diambil dari kemunculan pertama `BEGIN`, termasuk di dalam nama (`trg_begin_x` → body `begin_x BEFORE DELETE ON …`).
  - Klausa `WHEN …`, `UPDATE OF kol`, `TEMP` dan nama tabel tidak disimpan. Kata kunci di awal baris/tab (bukan spasi) tidak dikenali.
- **Dampak**: Struktur tabel menampilkan event salah. Bila user mengedit body trigger di CreateTableModal, trigger dibuat ulang sebagai event yang salah tanpa `WHEN` → perilaku DB berubah. Backup native menulis trigger yang salah (SL-04).
- **Cara reproduksi** (Terverifikasi):
  - `CREATE TRIGGER trg_u AFTER UPDATE ON child BEGIN INSERT INTO log VALUES('x'); END;` → `Event: INSERT`.
  - `CREATE TRIGGER trg_begin_x BEFORE DELETE ON trg_t WHEN old.a > 1 BEGIN …; END` → `Event: INSERT`, `Statement: "begin_x BEFORE DELETE ON …"`.
- **Langkah perbaikan**:
  1. Tulis ulang `parseSQLiteTriggerSQL` sebagai tokenizer sederhana (lewati string `'…'`, identifier `"…"`, `` `…` ``, `[…]`, komentar `--` dan `/* */`), dengan urutan grammar SQLite:
     `CREATE [TEMP|TEMPORARY] TRIGGER [IF NOT EXISTS] [schema.]name [BEFORE|AFTER|INSTEAD OF] (DELETE|INSERT|UPDATE [OF cols]) ON table [FOR EACH ROW] [WHEN expr] BEGIN … END`.
  2. Kembalikan `timing` (default `BEFORE` sesuai dokumentasi SQLite bila tidak ada), `event` (`UPDATE` atau `UPDATE OF a, b`), `when` (teks ekspresi), `body` (mulai token `BEGIN` yang ditemukan **setelah** header).
  3. Tambahkan field opsional `Definition string json:"definition,omitempty"` dan `Condition string json:"condition,omitempty"` di `driver.TriggerMeta` (`internal/driver/driver.go:105`). Ini struct bersama; tambahan field opsional aman, beri tahu pemilik plan_shared.md. Isi `Definition` dengan SQL asli.
  4. Frontend `CreateTableModal.tsx` (`generateTriggerDDL`, baris 566-574): untuk SQLite, sertakan `WHEN` bila ada; bila hanya body yang berubah, ganti bagian body di `definition` asli.
- **Test yang harus ditambah** (`TestParseSQLiteTriggerSQL`, tabel kasus):
  | Input | Timing | Event | Body diawali |
  | :--- | :--- | :--- | :--- |
  | `CREATE TRIGGER t AFTER UPDATE ON c BEGIN INSERT INTO l VALUES(1); END` | AFTER | UPDATE | `BEGIN INSERT` |
  | `CREATE TRIGGER trg_begin_x BEFORE DELETE ON t WHEN old.a > 1 BEGIN SELECT 1; END` | BEFORE | DELETE (when `old.a > 1`) | `BEGIN SELECT` |
  | `CREATE TRIGGER "x y" INSTEAD OF INSERT ON v BEGIN SELECT 1; END` | INSTEAD OF | INSERT | `BEGIN` |
  | `CREATE TEMP TRIGGER IF NOT EXISTS t UPDATE OF a,b ON c BEGIN SELECT 1; END` | BEFORE | UPDATE OF a,b | `BEGIN` |
  | `CREATE TRIGGER t\nAFTER\tINSERT ON c BEGIN SELECT 1; END` | AFTER | INSERT | `BEGIN` |
- **Kriteria selesai**:
  - [ ] Semua kasus tabel lulus.
  - [ ] `GetTableStructure` mengisi `Definition`.

### SL-08 — Metadata foreign key hilang (kolom `to` NULL) dan FK komposit terpecah
- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**: `internal/driver/sqlite/sqlite.go:202-220` (`GetTableStructure`, bagian FK).
- **Masalah**:
  - `toCol` di-scan ke `string`. Untuk `REFERENCES parent` tanpa kolom, kolom `to` bernilai NULL (terverifikasi), `Scan` gagal dan FK dibuang diam-diam (`err == nil` dicek, else diabaikan).
  - FK komposit `FOREIGN KEY(x,y) REFERENCES p2(a,b)` menjadi dua FK terpisah `fk_c2_x` dan `fk_c2_y` (terverifikasi). `Columns`/`RefColumns` tidak diisi.
  - Nama constraint dikarang (`fk_<tabel>_<kolom>`); nama asli dari DDL (`CONSTRAINT nama`) tidak dipakai.
- **Dampak**: ER diagram, schema diff, dan editor tabel tidak melihat FK; FK komposit salah dimodelkan; schema diff bisa menghasilkan DDL salah.
- **Cara reproduksi** (Terverifikasi): `CREATE TABLE child(id INTEGER PRIMARY KEY, pid INTEGER REFERENCES parent);` → `ForeignKeys=[]`.
- **Langkah perbaikan**:
  1. Scan `to` ke `sql.NullString`. Bila NULL, isi dengan kolom PK tabel induk (`PRAGMA <db>.table_info(<refTable>)` urut `pk`).
  2. Kelompokkan baris berdasarkan `id`; isi `Columns` dan `RefColumns` urut `seq`; `ColumnName`/`RefColumn` = elemen pertama (kompatibel dengan pemanggil lama).
  3. Ambil nama asli: parse DDL untuk `CONSTRAINT <nama> FOREIGN KEY` sesuai urutan; bila tidak ketemu baru pakai nama karangan.
  4. Isi `RefSchema` = `targetDB` (sudah).
- **Test yang harus ditambah**:
  - `TestForeignKeyImplicitParentColumn`: kasus reproduksi → 1 FK, `RefTable=parent`, `RefColumn=id`.
  - `TestForeignKeyComposite`: `c2` → 1 FK, `Columns=[x y]`, `RefColumns=[a b]`.
  - `TestForeignKeyNamedConstraint`: `CONSTRAINT fk_owner FOREIGN KEY(o) REFERENCES u(id)` → `ConstraintName="fk_owner"`.
- **Kriteria selesai**: [ ] tiga test lulus; [ ] `TestGetTableStructureIndexesAndForeignKeys` lama tetap lulus.

### SL-09 — Transaksi manual memblokir seluruh koneksi (explorer, tab lain timeout)
- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**: `internal/driver/sqlite/sqlite.go:62-64` (`SetMaxOpenConns(1)`), `:406-408` (`BeginTx`); `internal/services/query_service.go:328-336` (`BeginTransaction`).
- **Masalah**: Pool hanya satu koneksi. `BeginTx` memegang koneksi itu sampai commit/rollback. Semua operasi lain (refresh explorer, `GetTableStructure`, query di tab lain, autocomplete) menunggu sampai context habis.
- **Dampak**: Saat user membuka transaksi manual di satu tab, aplikasi terasa hang; operasi lain gagal dengan `context deadline exceeded`.
- **Cara reproduksi** (Terverifikasi): `tx, _ := d.BeginTx(ctx, "main")`, lalu `ListObjects` dengan timeout 500 ms → `context deadline exceeded`.
- **Langkah perbaikan**:
  1. Tambahkan pool kedua `metaDB *sql.DB` di `SQLiteDriver` khusus metadata: DSN yang sama + `mode=ro` + `query_only(ON)` + authorizer SL-01, `SetMaxOpenConns(2)`. Hanya untuk file (bukan `:memory:`).
  2. `ListDatabases`, `ListSchemas`, `ListObjects`, `GetTableStructure`, `ServerInfo` memakai `metaDB`.
  3. Catatan: objek di DB ATTACH dan tabel `temp` hanya terlihat di koneksi utama. Bila `database`/`schema` bukan `main`, pakai `s.db` dengan `ctx` timeout pendek (2 detik) dan error jelas "connection busy: a transaction is open in another tab".
  4. `Execute` di tab lain saat transaksi terbuka: kembalikan error cepat (cek dengan `s.db.Stats().InUse == 1` tidak cukup andal; lebih baik `QueryService` mengecek `activeTx` per koneksi SQLite dan menolak). Perubahan di `query_service.go` adalah kode bersama, lihat plan_shared.md.
- **Test yang harus ditambah**:
  - `TestMetadataDuringOpenTx`: `BeginTx`, lalu `ListObjects` dan `GetTableStructure` dengan timeout 500 ms → sukses; `tx.Rollback()`.
  - `TestMetadataSeesCommittedOnly`: dalam tx `CREATE TABLE z(a)`, `ListObjects` (meta) tidak melihat `z`; setelah commit melihat `z`.
- **Kriteria selesai**: [ ] explorer tetap responsif saat transaksi manual terbuka; [ ] test lulus.

### SL-10 — Truncate SQLite gagal di tengah jalan setelah data terhapus
- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**: `frontend/src/components/layout/DatabaseExplorer.tsx:2479-2480` (`handleTruncateTable`), `frontend/src/App.tsx:860-862` (`handleTruncateTableFromTab`).
- **Masalah**: SQL yang dikirim: `DELETE FROM "t"; DELETE FROM sqlite_sequence WHERE name = 't';`. Tabel `sqlite_sequence` hanya ada bila database punya tabel `AUTOINCREMENT`. Statement pertama sudah commit (autocommit), statement kedua gagal `no such table: sqlite_sequence` (terverifikasi). Di `DatabaseExplorer.tsx` nama tabel juga tidak di-escape (`"${obj.name}"` dan `'${obj.name}'`), jadi nama dengan `"` atau `'` merusak SQL. Nama DB attach diabaikan.
- **Dampak**: User melihat error padahal data sudah terhapus; tabel dengan tanda kutip di nama tidak bisa di-truncate.
- **Cara reproduksi** (Terverifikasi): DB tanpa tabel AUTOINCREMENT, klik kanan tabel → Truncate → error, `SELECT count(*)` = 0.
- **Langkah perbaikan**:
  1. Buat helper di `frontend/src/utils/sqliteSql.ts`. Helper menerima flag apakah `sqlite_sequence` ada, karena `DELETE FROM sqlite_sequence` gagal saat compile bila tabelnya tidak ada (klausa `WHERE EXISTS` tidak menolong):
     ```ts
     const qi = (s: string) => `"${s.replace(/"/g, '""')}"`;
     const ql = (s: string) => `'${s.replace(/'/g, "''")}'`;
     export function sqliteTruncateSql(db: string, table: string, hasSequence: boolean): string {
       const prefix = db && db !== 'main' ? `${qi(db)}.` : '';
       const parts = ['BEGIN;', `DELETE FROM ${prefix}${qi(table)};`];
       if (hasSequence) parts.push(`DELETE FROM ${prefix}sqlite_sequence WHERE name = ${ql(table)};`);
       parts.push('COMMIT;');
       return parts.join(' ');
     }
     ```
  2. Sebelum membangun SQL, jalankan `QueryService.ExecuteQuery` dengan `SELECT 1 FROM <prefix>sqlite_master WHERE type='table' AND name='sqlite_sequence'` untuk mengisi `hasSequence`.
  3. Pakai helper ini di kedua lokasi (`DatabaseExplorer.tsx:2479-2480` dan `App.tsx:860-862`).
  4. Bila hasil `ExecuteQuery` berisi error, kirim `ROLLBACK;` segera. Pool SQLite hanya punya satu koneksi, jadi transaksi yang tertinggal terbuka akan ikut menahan semua query berikutnya.
- **Test yang harus ditambah**: unit test frontend (vitest bila ada; bila tidak, test Go yang menjalankan SQL hasil helper secara manual): DB tanpa AUTOINCREMENT → tidak ada error; DB dengan AUTOINCREMENT → `sqlite_sequence` untuk tabel itu terhapus; tabel bernama `it's "x"` → sukses.
- **Kriteria selesai**: [ ] truncate tidak pernah error setelah sebagian data terhapus; [ ] nama di-escape.

### SL-11 — ALTER TABLE dari CreateTableModal diam-diam mengabaikan perubahan
- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**: `frontend/src/components/modals/CreateTableModal.tsx:1329-1397` (`generateAlterSql`, cabang `else` = SQLite).
- **Masalah**:
  - Kolom yang dihapus tidak menghasilkan statement (padahal SQLite ≥ 3.35 mendukung `ALTER TABLE … DROP COLUMN`).
  - Perubahan tipe, NOT NULL, default, PK, CHECK tidak menghasilkan apa-apa dan tidak ada peringatan.
  - Kolom baru: default user diabaikan; NOT NULL/PK memakai `NOT NULL DEFAULT ""` (`:1338`). Untuk kolom INTEGER hasilnya teks kosong (terverifikasi `typeof(n)` = `text`).
  - Index: index yang dihapus tidak di-`DROP`; index yang diubah (nama sama) tidak diubah karena `CREATE INDEX IF NOT EXISTS` (`:1351`).
  - Urutan salah: index/trigger baru dibuat `ON "<nama baru>"` (`:1351`, trigger) sebelum `RENAME TO` (`:1396`) → gagal bila tabel juga di-rename.
  - FK hanya menjadi komentar (`:1392`).
- **Dampak**: User menekan Save, statement sukses, tapi skema tidak sesuai yang ditampilkan. Ini hasil salah tanpa error.
- **Cara reproduksi**: buka Edit Table pada tabel SQLite, hapus satu kolom dan ubah tipe kolom lain → preview SQL kosong/tidak berisi perubahan itu.
- **Langkah perbaikan** (perbaikan jangka pendek; perbaikan lengkap di SL-19):
  1. Tambahkan `DROP COLUMN` untuk kolom yang hilang: `ALTER TABLE "<t>" DROP COLUMN "<c>";` (escape `"`).
  2. Kolom baru: pakai `col.defaultValue` dengan aturan yang sama seperti CREATE (baris 1857-1866). Bila NOT NULL tanpa default, tampilkan error validasi di modal ("SQLite requires a default value for a NOT NULL column added with ALTER TABLE"). Tolak PK pada kolom baru dengan pesan jelas.
  3. Index: `DROP INDEX IF EXISTS` untuk index asli yang hilang atau berubah kolom/unique, lalu `CREATE INDEX` tanpa `IF NOT EXISTS`.
  4. Pindahkan `RENAME TO` ke awal daftar statement dan pakai nama baru setelahnya, atau buat index/trigger setelah rename.
  5. Untuk perubahan yang butuh rebuild (tipe, NOT NULL, default kolom lama, PK, CHECK, FK): jangan diam. Tambahkan baris peringatan di preview dan nonaktifkan tombol Save sampai SL-19 tersedia, atau arahkan ke SL-19.
- **Test yang harus ditambah**: unit test untuk `generateAlterSql` (ekspor fungsinya bila belum): (a) hapus kolom `b` → output berisi `ALTER TABLE "t" DROP COLUMN "b";`; (b) ubah tipe → output berisi peringatan dan flag `requiresRebuild=true`; (c) rename tabel + index baru → `RENAME TO` muncul sebelum `CREATE INDEX`; (d) kolom baru `INTEGER NOT NULL` default `0` → `ADD COLUMN "n" INTEGER NOT NULL DEFAULT 0`.
- **Kriteria selesai**: [ ] tidak ada perubahan yang hilang tanpa peringatan; [ ] test lulus.

### SL-12 — Urutan PK komposit salah; `IsAutoIncr` salah untuk WITHOUT ROWID / `INTEGER PRIMARY KEY DESC`
- **Kategori / Prio / Effort**: BUG / P2 / S
- **Lokasi**: `internal/driver/sqlite/sqlite.go:178-181` dan `:224-231` (`GetTableStructure`).
- **Masalah**:
  - `PrimaryKeys` diisi menurut urutan kolom (`cid`), bukan nilai `pk` (posisi di PK). `CREATE TABLE cpk(b TEXT, a TEXT, PRIMARY KEY(a,b))` → `[b a]` (terverifikasi), seharusnya `[a b]`.
  - Kolom `INTEGER PRIMARY KEY` di tabel `WITHOUT ROWID` atau `INTEGER PRIMARY KEY DESC` bukan alias rowid, tapi ditandai `IsAutoIncr=true` (terverifikasi). Insert dari grid yang mengosongkan kolom itu gagal `NOT NULL constraint failed`.
- **Langkah perbaikan**:
  1. Simpan pasangan `(pk, name)`, urutkan menurut `pk`, baru isi `PrimaryKeys`.
  2. Kolom adalah alias rowid bila: satu kolom PK, tipe deklarasi persis `INTEGER` (case-insensitive), **dan** `PRAGMA index_list` tidak punya index dengan `origin='pk'`. (Terverifikasi: tabel `a(id INTEGER PRIMARY KEY)` tidak punya index pk; tabel `DESC` dan `WITHOUT ROWID` punya `sqlite_autoindex_*_1` origin `pk`.) Pindahkan blok 2b setelah index dibaca.
- **Test**: `TestPrimaryKeyOrder` (`cpk` → `[a b]`); `TestAutoIncrDetection`: `a` → true, `b(id INTEGER PRIMARY KEY DESC)` → false, `c(id INTEGER PRIMARY KEY) WITHOUT ROWID` → false, `w(id INT PRIMARY KEY)` → false.
- **Kriteria selesai**: [ ] kedua test lulus.

### SL-13 — Error metadata ditelan (tabel tidak ada → struktur kosong tanpa error)
- **Kategori / Prio / Effort**: BUG / P2 / S
- **Lokasi**: `sqlite.go:97-100` (`ListDatabases` mengembalikan `["main"], nil` saat error), `:104-110` dan `:131-143` (tidak ada `rows.Err()`), `:133-135`, `:171-173`, `:208`, `:245`, `:257`, `:279` (error `Scan` di-`continue`), `:202-203`, `:234-235`, `:275` (error query FK/index/trigger diabaikan), `:293` (error DDL diabaikan).
- **Masalah**: `GetTableStructure("main","main","nope")` → `err=nil`, 0 kolom (terverifikasi). Ctx yang dibatalkan juga menghasilkan data parsial tanpa error.
- **Dampak**: UI menampilkan tabel kosong, bukan "tabel tidak ditemukan"; error disk/locking tersembunyi.
- **Langkah perbaikan**:
  1. Setelah loop kolom: `if err := rows.Err(); err != nil { return nil, err }`; bila 0 kolom → `return nil, fmt.Errorf("table %q not found in %q", table, targetDB)`.
  2. Ganti `continue` pada `Scan` menjadi `return nil, fmt.Errorf("scan …: %w", err)`.
  3. Untuk FK/index/trigger/DDL: kembalikan error kecuali `ctx.Err()==nil` dan error-nya "no such" (tabel virtual tertentu tidak mendukung pragma tertentu).
  4. `ListDatabases`: kembalikan error asli.
- **Test**: `TestGetTableStructureMissingTable` → error berisi `not found`. `TestListObjectsCancelledContext`: ctx sudah dibatalkan → error `context canceled`.
- **Kriteria selesai**: [ ] tidak ada `continue` pada error scan; [ ] test lulus.

### SL-14 — `ListObjects`: filter `LIKE 'sqlite_%'` salah; shadow table FTS ikut tampil
- **Kategori / Prio / Effort**: BUG / P2 / S
- **Lokasi**: `sqlite.go:123` (`ListObjects`).
- **Masalah**: Di `LIKE`, `_` adalah wildcard satu karakter, jadi tabel user `sqlite1data` ikut tersembunyi (terverifikasi). Shadow table FTS5 (`ft_config`, `ft_content`, `ft_data`, `ft_docsize`, `ft_idx`) tampil sebagai tabel biasa (terverifikasi); virtual table tidak dibedakan. Index tidak didaftar (boleh, tapi lihat SL-15).
- **Langkah perbaikan**:
  1. Ganti query dengan `pragma_table_list` (tersedia, SQLite 3.54.1):
     ```sql
     SELECT name, type FROM pragma_table_list WHERE schema = ? AND type IN ('table','view','virtual')
       AND name NOT LIKE 'sqlite\_%' ESCAPE '\'
     UNION ALL
     SELECT name, 'trigger' FROM <db>.sqlite_master WHERE type='trigger'
     ORDER BY name
     ```
  2. Petakan `virtual` → `Type:"table"` dengan penanda (mis. `Comment:"virtual"` atau field baru bila ada di `ObjectSummary`; cek struct di `driver.go:83`).
  3. Tambahkan `rows.Err()`.
- **Test**: `TestListObjectsFilters`: tabel `sqlite1data` tampil; FTS5 `ft` tampil sekali; `ft_data` dan `sqlite_sequence` tidak tampil.
- **Kriteria selesai**: [ ] test lulus.

### SL-15 — Explorer: trigger masuk folder "tables"; DB `temp`/ATTACH tidak tampil
- **Kategori / Prio / Effort**: BUG / P2 / M
- **Lokasi**: `frontend/src/components/layout/DatabaseExplorer.tsx:3400-3466` (render khusus SQLite, `schemaKey = ${c.id}:main:main`), `:3427-3431` (klik memanggil `handleTableClick` untuk semua objek).
- **Masalah**:
  - Semua objek (tabel, view, trigger) ditaruh di bawah label `tables (N)`; klik trigger membuka tab data tabel dengan nama trigger. SQLite mengizinkan trigger bernama sama dengan tabel (terverifikasi: tabel `audit` dan trigger `audit` bisa ada bersamaan), sehingga klik trigger bisa membuka tabel lain. `key={obj.name}` juga duplikat pada kasus ini.
  - Hanya `main` yang ditampilkan; `temp` dan DB ATTACH yang dikembalikan `ListDatabases` (terverifikasi `[main temp]`, `[main aux]`) tidak terlihat.
- **Langkah perbaikan**:
  1. Kelompokkan objek: `tables`, `views`, `triggers` (folder terpisah). Klik trigger membuka DDL trigger (pakai handler trigger yang sudah ada untuk context menu `type === 'trigger'`).
  2. `key` = `${obj.type}:${obj.name}`.
  3. Bila `ListDatabases` mengembalikan lebih dari `main`, tampilkan node per database (`main`, `temp`, `aux`) dan teruskan nama DB ke `handleTableClick(c.id, db, db, name)` dan context menu. Bergantung pada SL-02.
- **Test**: uji manual + (bila ada test komponen) render dengan objek `[{audit,table},{audit,trigger},{v,view}]` → tiga folder, klik trigger tidak memanggil `handleTableClick`.
- **Kriteria selesai**: [ ] trigger tidak bisa dibuka sebagai tabel; [ ] DB attach tampil dan bisa dibuka.

### SL-16 — Rename view memakai `ALTER TABLE` → selalu gagal
- **Kategori / Prio / Effort**: BUG / P2 / S
- **Lokasi**: `frontend/src/components/modals/RenameTableModal.tsx:100-104`.
- **Masalah**: Untuk SQLite semua objek di-rename dengan `ALTER TABLE … RENAME TO`. Untuk view, SQLite menolak: `view v may not be altered` (terverifikasi).
- **Langkah perbaikan**: bila `driver === 'sqlite' && objectType === 'view'`, kembalikan `unsupportedReason: 'SQLite cannot rename a view. Drop and recreate it with the new name.'` atau buat SQL `DROP VIEW "old"; CREATE VIEW "new" AS <select dari DDL>` (ambil DDL lewat `SchemaService`). Escape `"` pada nama.
- **Test**: unit test fungsi pembuat SQL rename: objectType `view` → `unsupportedReason` terisi (atau SQL drop+create).
- **Kriteria selesai**: [ ] rename view tidak lagi menghasilkan error mentah.

### SL-17 — Buat file database SQLite baru dari UI
- **Kategori / Prio / Effort**: FITUR / P2 / S
- **Lokasi**: `ConnectionDialog.tsx:307-327` (`handleBrowseSqlite` hanya `Dialogs.OpenFile`), `DatabaseExplorer.tsx:1792-1798` (alert "add a new connection").
- **Alasan**: Semua klien SQLite (DB Browser, DBeaver, TablePlus) punya "New Database". Saat ini pembuatan file terjadi tidak sengaja (SL-05).
- **Langkah**:
  1. Tambahkan tombol "New…" di samping "Browse…" memakai `Dialogs.SaveFile` (Wails v3) dengan filter `.db/.sqlite/.sqlite3`.
  2. Tambahkan method backend `ConnectionService.CreateSQLiteFile(path string) error` yang memanggil `sqlite.Open(path, Options{CreateIfMissing: true})`, menjalankan `PRAGMA user_version` (memaksa file terbentuk), lalu `Close`. Tolak bila file sudah ada.
  3. Ganti alert di `handleOpenCreateDatabase` dengan membuka ConnectionDialog dalam mode "new SQLite file".
- **Test**: `TestCreateSQLiteFile`: path baru → file ada, ukuran > 0 setelah `CREATE TABLE`; path yang sudah ada → error.
- **Kriteria selesai**: [ ] user bisa membuat file baru tanpa mengetik path manual.

### SL-18 — Menu maintenance: VACUUM, VACUUM INTO, ANALYZE, optimize, integrity/foreign_key check, checkpoint
- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Lokasi**: `frontend/src/utils/driverCapabilities.ts:204-210` (`supportsVacuumAnalyze` = false untuk SQLite, padahal didukung); context menu koneksi di `DatabaseExplorer.tsx:5840-5853` hanya punya "New Table…".
- **Langkah**:
  1. Backend: tambahkan di `SQLiteDriver` method `Maintenance(ctx, db, op string) (*driver.QueryResult, error)` dengan whitelist `op`: `vacuum` → `VACUUM <db>`, `analyze` → `ANALYZE <db>`, `optimize` → `PRAGMA <db>.optimize`, `integrity_check` → `PRAGMA <db>.integrity_check`, `quick_check`, `foreign_key_check` → `PRAGMA <db>.foreign_key_check`, `wal_checkpoint` → `PRAGMA <db>.wal_checkpoint(TRUNCATE)`, `reindex` → `REINDEX`. `<db>` di-quote dengan `quoteSQLiteIdent`.
  2. Tolak op tulis (`vacuum`, `analyze`, `optimize`, `wal_checkpoint`, `reindex`) bila koneksi read-only (cek di service, juga ditolak authorizer SL-01).
  3. `VACUUM INTO` = "Save a compacted copy…" memakai `BackupToFile` (SL-04).
  4. Frontend: set `supportsVacuumAnalyze: true` untuk SQLite dan tambahkan submenu "Maintenance" di context menu koneksi. Hasil cek integrity ditampilkan di tab hasil.
- **Test**: `TestMaintenanceOps`: setiap op di whitelist sukses pada DB contoh; `integrity_check` mengembalikan `ok`; op tak dikenal → error; op tulis pada read-only → error.
- **Kriteria selesai**: [ ] semua op tersedia dari UI.

### SL-19 — ALTER TABLE lengkap via table rebuild (prosedur 12 langkah)
- **Kategori / Prio / Effort**: FITUR / P2 / L
- **Alasan**: SQLite tidak mendukung ubah tipe/NOT NULL/default/PK/CHECK/FK lewat ALTER. DB Browser for SQLite dan DBeaver melakukan rebuild otomatis. Tanpa ini, editor tabel hanya setengah berfungsi (SL-11).
- **Langkah** (ikuti https://www.sqlite.org/lang_altertable.html#otheralter):
  1. Backend `SQLiteDriver.RebuildTable(ctx, db, table string, newCreateSQL string, columnMap map[string]string) error`:
     1. `PRAGMA foreign_keys=OFF` (di luar transaksi; simpan nilai lama).
     2. `BEGIN IMMEDIATE`.
     3. Simpan `sql` index, trigger, dan view yang terkait tabel dari `sqlite_master`.
     4. `CREATE TABLE "<db>"."_dhub_new_<t>" …` dari `newCreateSQL`.
     5. `INSERT INTO new (kolom baru…) SELECT (ekspresi/kolom lama…) FROM old` sesuai `columnMap`.
     6. `DROP TABLE old`; `ALTER TABLE new RENAME TO old`.
     7. Buat ulang index dan trigger (abaikan yang merujuk kolom terhapus, laporkan ke user).
     8. `PRAGMA foreign_key_check("<t>")` → bila ada baris, `ROLLBACK` dan kembalikan error berisi daftar pelanggaran.
     9. `COMMIT`; kembalikan `foreign_keys` ke nilai lama.
  2. Frontend: CreateTableModal menghasilkan `newCreateSQL` (pakai generator CREATE yang sudah ada, baris 1839-1880) dan `columnMap`; preview menampilkan seluruh langkah.
- **Test**: `TestRebuildTableChangeType` (kolom TEXT → INTEGER, data tetap), `TestRebuildTableKeepsIndexesTriggers`, `TestRebuildTableFKViolationRollsBack` (hasil: error, tabel lama utuh).
- **Kriteria selesai**: [ ] semua perubahan di editor tabel SQLite bisa diterapkan; [ ] rollback bila gagal.

### SL-20 — Kelola database ATTACH (attach/detach dari UI)
- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Alasan**: ATTACH adalah cara standar SQLite membandingkan/menyalin antar file. Saat ini hanya bisa lewat SQL manual dan hilang bila koneksi dibuka ulang.
- **Langkah**: (1) simpan daftar attach di `optionsJson` koneksi (`[{alias, path, readOnly}]`); (2) jalankan `ATTACH DATABASE ? AS "<alias>"` (path sebagai parameter, alias divalidasi `^[A-Za-z_][A-Za-z0-9_]*$`) setelah open di `Open`; untuk attach read-only pakai URI `file:…?mode=ro`; (3) context menu "Attach database…" / "Detach"; (4) tree menampilkan node per DB (SL-15). Bergantung SL-02, SL-15.
- **Test**: `TestAttachFromOptions`: opsi berisi satu attach → `ListDatabases` = `[main aux]`; alias tidak valid → error.
- **Kriteria selesai**: [ ] attach bertahan setelah reconnect.

### SL-21 — Edit tabel tanpa PK memakai `rowid`
- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Lokasi**: `DataGrid.tsx:372, 2786, 2876` (editing dimatikan bila tidak ada PK); `App.tsx:1180-1185`.
- **Alasan**: Tabel rowid tanpa PK sangat umum di SQLite. `SELECT rowid, * FROM nopk` bekerja (terverifikasi), dan DB Browser memakai rowid untuk edit.
- **Langkah**: (1) di `GetTableStructure` tambahkan info `HasRowid` (dari `pragma_table_list.wr = 0` dan type `table`); (2) saat membuka tab tabel SQLite tanpa PK, query data memakai `SELECT rowid AS "__dhub_rowid", *`; (3) kunci baris = `__dhub_rowid`; (4) `ApplyChanges` menerima `PrimaryKey{"__dhub_rowid": n}` dan menerjemahkannya ke `WHERE rowid = ?`; (5) kolom `__dhub_rowid` disembunyikan di grid. Perhatian: tabel dengan kolom bernama `rowid` sendiri → pakai `_rowid_` atau `oid`; bila ketiganya dipakai, nonaktifkan edit.
- **Test**: `TestApplyChangesByRowid`: tabel `nopk(a,b)` dengan dua baris identik; update baris rowid=2 → hanya baris 2 berubah.
- **Kriteria selesai**: [ ] tabel tanpa PK bisa diedit dengan aman.

### SL-22 — Viewer/editor BLOB (hex, import/export file)
- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Alasan**: SQLite sering menyimpan gambar/berkas sebagai BLOB. Setelah SL-03, BLOB tampil sebagai hex tapi tidak ada cara nyaman melihat/mengganti isinya.
- **Langkah**: (1) di DataGrid, sel dengan nilai diawali `0x` pada kolom berafinitas BLOB menampilkan ukuran (`BLOB 1.2 KB`) bukan hex panjang; (2) panel detail: hex dump, preview gambar (deteksi magic number PNG/JPEG/GIF), tombol "Export to file…" dan "Import from file…"; (3) backend `QueryService.ExportCellBlob/ImportCellBlob` membaca/menulis via parameter `[]byte` dengan kunci PK. Bergantung SL-03.
- **Test**: round-trip import file 1 MB → `length(data)` = 1048576 dan `hex` sama.
- **Kriteria selesai**: [ ] BLOB bisa dilihat dan diganti dari UI.

### SL-23 — Metadata index tidak lengkap (index ekspresi, partial, DESC)
- **Kategori / Prio / Effort**: BUG / P3 / S
- **Lokasi**: `sqlite.go:234-272`.
- **Masalah**: Index ekspresi `CREATE INDEX ix_expr ON child(pid+1)` → `Columns: []` (terverifikasi). Flag `partial` dibaca tapi tidak disimpan; klausa `WHERE` dan urutan DESC hilang; `Type/Method` "BTREE" tidak bermakna di SQLite.
- **Langkah**: pakai `PRAGMA index_xinfo` (kolom `desc`, `cid=-2` = ekspresi, `key=1` saja); isi `Descending`; isi `Definition` dari `sqlite_master.sql` untuk index non-auto; untuk ekspresi isi `Expression` dari definisi; kosongkan `Type/Method`.
- **Test**: index ekspresi → `Definition` berisi `pid+1`; `CREATE INDEX i ON t(a DESC)` → `Descending=[true]`; partial index → `Definition` berisi `WHERE`.
- **Kriteria selesai**: [ ] test lulus.

### SL-24 — Preview DML salah format untuk `[]byte`/bool/time; pesan error insert keliru
- **Kategori / Prio / Effort**: BUG / P3 / S
- **Lokasi**: `sqlite.go:609-619` (`formatSQLVal`), `:506-508` (`ApplyChanges`, cabang insert).
- **Masalah**: Preview `[]byte{1,2}` menjadi `[1 2]` dan `true` menjadi `true` (terverifikasi: `INSERT INTO "parent" ("b", "c") VALUES ([1 2], true);`). Cabang insert melaporkan `"delete affected %d rows"`.
- **Langkah**: `formatSQLVal`: `[]byte` → `X'<HEX>'`; `bool` → `1`/`0`; `time.Time` → `'2006-01-02 15:04:05'`; `float64` → `strconv.FormatFloat(v,'g',-1,64)`. Ganti pesan insert menjadi `"insert affected %d rows (expected 1)"`.
- **Test**: tabel kasus `formatSQLVal`: `[]byte{0xAB}` → `X'AB'`; `true` → `1`; `float64(0.1)` → `0.1`; string `it's` → `'it''s'`.
- **Kriteria selesai**: [ ] test lulus.

### SL-25 — Panel info database & editor pragma
- **Kategori / Prio / Effort**: FITUR / P3 / M
- **Alasan**: DB Browser menampilkan "Edit Pragmas". Berguna untuk memeriksa `journal_mode`, `user_version`, `page_size`, `page_count`, `freelist_count`, `encoding`, `auto_vacuum`, `foreign_keys`, ukuran file.
- **Langkah**: method `SQLiteDriver.DatabaseInfo(ctx, db)` (baca saja); edit hanya untuk `user_version`, `application_id`, `journal_mode`, `auto_vacuum` (butuh VACUUM), dengan whitelist dan nilai yang divalidasi; ditolak di read-only.
- **Test**: `TestDatabaseInfo` mengembalikan `page_size > 0` dan `encoding = UTF-8`.
- **Kriteria selesai**: [ ] panel tampil di context menu koneksi.

### SL-26 — CreateTableModal: opsi STRICT/WITHOUT ROWID, NOT NULL PK non-integer, default ekspresi, savepoint
- **Kategori / Prio / Effort**: FITUR / P3 / S
- **Lokasi**: `CreateTableModal.tsx:1839-1880` (CREATE SQLite), `driverCapabilities.ts:204-210`.
- **Isi**:
  - Checkbox `STRICT` dan `WITHOUT ROWID` (tambahkan di akhir `CREATE TABLE … ) STRICT, WITHOUT ROWID`).
  - PK tunggal non-INTEGER: tambahkan `NOT NULL` (quirk SQLite: PK non-integer boleh NULL).
  - Default ekspresi: bila nilai diawali `(` atau berupa fungsi (`CURRENT_DATE`, `CURRENT_TIME`), tulis apa adanya; string biasa harus di-escape `'` → `''` (sekarang `datetime('now')` menghasilkan SQL rusak).
  - `supportsSavepoints: true` untuk SQLite (SQLite mendukung `SAVEPOINT`), sehingga tombol savepoint di `SqlWorksheet.tsx:2280` tampil.
- **Test**: unit test generator CREATE: PK TEXT → `"id" TEXT PRIMARY KEY NOT NULL`; default `(datetime('now'))` → `DEFAULT (datetime('now'))`; default `O'Brien` → `DEFAULT 'O''Brien'`.
- **Kriteria selesai**: [ ] SQL hasil generator valid di SQLite.

### SL-27 — Kode/teks khusus SQLite yang mati atau menyesatkan
- **Kategori / Prio / Effort**: HAPUS / P3 / S
- **Lokasi**:
  - `frontend/src/components/users/UserManager.tsx:201, 1092-1105` dan `components/monitor/ActivityMonitor.tsx:41, 376-382`: cabang pesan SQLite, padahal menu "Manage Users" dan "Activity Monitor" sudah disembunyikan untuk SQLite di `DatabaseExplorer.tsx:5948-5982`. Perlu verifikasi apakah ada jalur lain (command palette/shortcut) yang membuka komponen ini untuk SQLite: `grep -rn "UserManager\|ActivityMonitor" frontend/src` dan cek kondisinya.
  - `DatabaseExplorer.tsx:1792-1798` (alert create database), `:2236-2238` (alert alter database), `:2242-2244` (alert delete database): bila menunya tidak tampil untuk SQLite, alert ini kode mati; bila tampil, sembunyikan menunya dan ganti "Create Database" dengan SL-17.
  - `internal/driver/sqlite/sqlite.go:117-119` (`ListSchemas` mengembalikan nama database sebagai "schema"): SQLite tidak punya schema terpisah. Pertahankan untuk kompatibilitas antarmuka, tapi dokumentasikan di komentar bahwa schema = nama DB attach.
- **Risiko bila dibiarkan**: kecil; menambah beban baca dan peluang inkonsistensi.
- **Cara aman**: hapus cabang hanya setelah grep memastikan tidak ada pemanggil; ganti dengan guard umum berbasis `getDriverCapabilities`.
- **Kriteria selesai**: [ ] tidak ada cabang SQLite yang tidak terjangkau.

### SL-28 — Hutang teknis driver (duplikasi helper, test hilang/tidak relevan)
- **Kategori / Prio / Effort**: TEKNIS / P3 / S
- **Lokasi**: `sqlite.go:92-94` (`quoteSQLiteIdent`) dan `:419-421` (`quoteIdent`) identik; `GenerateDMLPreview` dan `ApplyChanges` (`:423-574`) menduplikasi pembuatan WHERE; `sqlite_test.go:290-326` menguji `driver.TabSessionManager` yang tidak dipakai driver SQLite (driver tidak mengimplementasikan `TabSessionDriver`).
- **Langkah**: (1) hapus `quoteIdent`, pakai `quoteSQLiteIdent`; (2) ekstrak `buildWhere(pk map[string]any, bind bool) (string, []any)`; (3) pindahkan bagian TabSessionManager di test ke paket `driver` (atau hapus bila sudah ada test serupa di sana); (4) tambahkan test untuk `extractSQLiteCheckConstraints` dengan `CHECK` di dalam string/komentar dan kolom bernama `"check"`.
- **Kriteria selesai**: [ ] `go vet` bersih; [ ] tidak ada helper duplikat.

### SL-29 — SSH tunnel tetap dibuka untuk koneksi SQLite bila `sshEnabled` tersisa (perlu verifikasi)
- **Kategori / Prio / Effort**: BUG / P3 / S
- **Lokasi**: `internal/manager/session_manager.go:254` (`connect`: `if cfg.SSHEnabled {` tanpa cek driver); `ConnectionDialog.tsx:385` mengirim `sshEnabled` apa adanya walau tab SSH disembunyikan untuk SQLite (`:574`).
- **Masalah**: Bila user mengganti driver koneksi dari Postgres (SSH aktif) ke SQLite, `sshEnabled` bisa tetap `true`, sehingga `connect` mencoba membuka tunnel dan gagal "ssh tunnel failed". Perlu verifikasi: cek apakah handler ganti driver di `ConnectionDialog.tsx` (sekitar baris 225) memanggil `setSshEnabled(false)` untuk SQLite.
- **Langkah**: di `connect`, `if cfg.SSHEnabled && cfg.Driver != "sqlite" {…}`; di `buildConnectionPayload` kirim `sshEnabled: driver === 'sqlite' ? false : sshEnabled`. (Pola serupa sudah ada di `schema_backup_service.go:54`.)
- **Test**: test manager: config SQLite dengan `SSHEnabled: true` dan file valid → koneksi sukses tanpa tunnel.
- **Kriteria selesai**: [ ] SQLite tidak pernah membuka tunnel.

## 3. Fitur yang belum ada

| ID | Fitur | Alasan |
| :--- | :--- | :--- |
| SL-17 | Buat file DB baru | Fitur dasar semua klien SQLite; menggantikan pembuatan file tidak sengaja (SL-05) |
| SL-18 | Maintenance (VACUUM, VACUUM INTO, ANALYZE, optimize, integrity/foreign_key check, checkpoint, REINDEX) | Operasi rutin file DB; flag `supportsVacuumAnalyze` masih false |
| SL-19 | ALTER via rebuild | Satu-satunya cara mengubah tipe/constraint di SQLite |
| SL-20 | Kelola ATTACH | Cara standar kerja lintas file |
| SL-21 | Edit via rowid | Tabel tanpa PK umum di SQLite |
| SL-22 | BLOB viewer/editor | BLOB umum di SQLite |
| SL-25 | Info DB & pragma | Diagnostik file |
| SL-26 | STRICT/WITHOUT ROWID, savepoint | Fitur SQLite modern |
| (dalam SL-04) | Backup file konsisten via `VACUUM INTO` / Backup API modernc (`conn.NewBackup`) | Tidak bergantung pada `sqlite3` CLI |

## 4. Fitur yang sebaiknya tidak ada (HAPUS)

- **SL-06 — `journal_mode(WAL)` dan `synchronous(NORMAL)` dipaksa di DSN.** Alasan: mengubah file user secara permanen. Risiko bila dibiarkan: file berubah format diam-diam, masalah di network share/media read-only, aplikasi lain yang menyalin `.db` tanpa `-wal` kehilangan data. Cara aman: hapus dari DSN; tidak perlu migrasi; beri catatan di USER_GUIDE cara mengembalikan.
- **Bagian dari SL-05 — `os.MkdirAll` otomatis dan fallback path ke `DatabaseName`.** Alasan: membuat folder/file sampah. Cara aman: hanya buat file lewat alur eksplisit SL-17.
- **SL-27 — cabang SQLite yang tidak terjangkau** (UserManager, ActivityMonitor, alert create/alter/delete database). Cara aman: grep pemanggil dulu, baru hapus.

## 5. Urutan pengerjaan

- **Fase 1 — P0 keamanan & data (berurutan)**
  1. SL-05 + SL-06 (ubah cara open; dasar untuk SL-01). File: `sqlite.go` (`NewSQLiteDriverWithOptions`), `session_manager.go:302-310`.
  2. SL-01 (URI `file:` + authorizer). Bergantung pada langkah 1. Koordinasi bagian validator dengan plan_shared.md.
  3. SL-02 (kualifikasi tabel). File: `sqlite.go`, `App.tsx:1169-1176`.
  4. SL-03 (BLOB). File: `executor.go:151` (bersama!), `sqlite.go` (`ApplyChanges`).
  5. SL-04 (dump/backup). Bergantung SL-03 (tidak wajib bila memakai `quote()`) dan SL-07 (tidak wajib bila trigger ditulis verbatim). File: `dump.go` baru, `schema_backup_service.go:870-922`.
- **Fase 2 — P1 hasil salah**
  - SL-07, SL-08, SL-12, SL-13 (semua di `GetTableStructure`; kerjakan satu orang agar tidak konflik).
  - SL-09 (pool metadata; setelah Fase 1 karena memakai DSN/authorizer baru).
  - SL-10, SL-11 (frontend; bisa paralel dengan backend).
- **Fase 3 — P2**: SL-14, SL-15 (setelah SL-02), SL-16, lalu fitur SL-17 (setelah SL-05), SL-18, SL-20 (setelah SL-15), SL-21, SL-22 (setelah SL-03), SL-19 (paling besar, terakhir).
- **Fase 4 — P3**: SL-23, SL-24, SL-25, SL-26, SL-27, SL-28, SL-29.

File rawan konflik bila dikerjakan paralel:
- `internal/driver/sqlite/sqlite.go` → hampir semua item backend. Bagi per fungsi: (a) open/DSN: SL-01/05/06/09; (b) `GetTableStructure`: SL-07/08/12/13/23; (c) DML: SL-02/03/21/24.
- `internal/driver/executor.go` dan `splitter.go` → juga disentuh plan_shared.md (SL-01, SL-03).
- `internal/driver/driver.go` (`TriggerMeta`) → SL-07, juga plan_shared.md.
- `frontend/src/components/layout/DatabaseExplorer.tsx` → SL-10, SL-15, SL-17, SL-18, SL-20, SL-27; file 8.498 baris, kerjakan berurutan.
- `frontend/src/components/modals/CreateTableModal.tsx` → SL-07 (frontend), SL-11, SL-19, SL-26.

## 6. Catatan untuk pelaksana

- **Menjalankan test**: `cd /home/tss/project/dhub && go test ./internal/driver/sqlite/... -v` dan `go vet ./internal/driver/... ./internal/manager/...`. Tidak butuh docker; SQLite berjalan in-process (modernc, pure Go).
- **Menyiapkan DB lokal**: pakai `t.TempDir()` di test. Untuk uji manual: `sqlite3 /tmp/demo.db 'CREATE TABLE t(id INTEGER PRIMARY KEY, v TEXT);'` (bila `sqlite3` tidak ada, buat lewat DHub setelah SL-17 atau lewat test Go).
- **Jebakan umum**:
  - Untuk DSN tanpa prefix `file:`, modernc membuang semua parameter `?…` kecuali `_pragma`/`_txlock`/`vfs`/dll. yang ia baca sendiri. Parameter SQLite seperti `mode=ro`, `cache=shared`, `immutable=1` **hanya** berlaku dengan prefix `file:` (`conn.go:79-90`).
  - Pool satu koneksi berarti `ATTACH`, tabel `temp`, dan `PRAGMA` per-koneksi bertahan di seluruh sesi. Jangan menaikkan `MaxOpenConns` untuk pool utama tanpa memikirkan ini (lihat SL-09).
  - `database/sql` menutup `rows` otomatis saat `Next()` mengembalikan false. Bila loop dihentikan lebih awal tanpa `Close()`, satu-satunya koneksi tertahan dan query berikutnya deadlock.
  - Afinitas tipe: nilai dari grid datang sebagai string atau `float64` (JSON). Kolom INTEGER mengonversi `'5'` menjadi 5, tetapi kolom tanpa tipe menyimpan apa adanya (`float64(3)` tersimpan sebagai `real`, terverifikasi). Uji kolom tanpa tipe secara khusus.
  - Integer > 2^53 dikirim ke frontend sebagai string (`executor.go:222-231`); saat dipakai sebagai PK, perbandingan string vs INTEGER tetap cocok karena afinitas (terverifikasi), tetapi tidak untuk kolom tanpa tipe.
  - `foreign_keys` tidak berlaku di dalam transaksi yang sudah berjalan; set sebelum `BEGIN` (penting untuk SL-04 dan SL-19).
  - Trigger dan tabel boleh bernama sama di SQLite. Jangan pakai nama saja sebagai kunci unik objek.
  - Windows: URI file harus `file:///C:/…` (slash di depan drive). Uji `buildFileURI` dengan path Windows lewat fungsi murni (tanpa `filepath.Abs`) atau build tag.
