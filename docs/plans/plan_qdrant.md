# Plan Perbaikan & Pengembangan Driver Qdrant

> **Dokumen ini mengikuti konvensi [FORMAT.md](./FORMAT.md).**
> Prefiks ID item: **`QD-`**.
> Masalah lintas-driver (parser/splitter HTTP+SQL bersama, `session_manager`, `export_service`, dan kapabilitas UI bersama) dicatat ringkas di sini dan dirujuk ke [plan_shared.md](./plan_shared.md).

---

## 0. Cakupan

Audit ini mencakup implementasi driver Qdrant end-to-end pada backend Go dan integrasi frontend-nya:

- Backend driver: `internal/driver/qdrant/qdrant.go` (2.394 baris) dan unit test `internal/driver/qdrant/qdrant_test.go`.
- Koneksi, TLS, & SSH tunnel: `internal/manager/session_manager.go` (`buildHTTPDriverTLSConfig`, `resolveHTTPBaseURL`, `connect`, `createDriver` untuk `case "qdrant"`), serta `frontend/src/components/modals/ConnectionDialog.tsx`.
- Parser, splitter, & guard read-only: `internal/driver/splitter.go` (`SplitHTTPOrSQLStatements`, `isReadOnlyHTTPCommand`, `IsReadOnlySafeQueryForDialect`, `ValidateReadOnlyScript`), `internal/driver/splitter_qdrant_test.go`, serta `internal/services/query_service.go`.
- Snapshot & Import/Export: `internal/services/schema_service.go` (`DownloadQdrantSnapshot`, `UploadQdrantSnapshot`), `internal/services/export_service.go` (`flattenQdrantPointRecord`, `ImportFileToTable`), dan `internal/services/qdrant_services_test.go`.
- Frontend & modal khusus Qdrant: `frontend/src/utils/driverCapabilities.ts`, `frontend/src/utils/gridFormatters.ts`, `frontend/src/components/grid/VectorSearchPanel.tsx`, `frontend/src/components/layout/DatabaseExplorer.tsx`, `frontend/src/components/modals/QdrantPointModal.tsx`, `QdrantCollectionModal.tsx`, `QdrantBatchOpsModal.tsx`, `QdrantCloneModal.tsx`, `QdrantCreateCollectionModal.tsx`, `QdrantInfoModal.tsx`, dan `QdrantFacetModal.tsx`.

---

## 1. Ringkasan Eksekutif

Driver Qdrant di DHub sudah cukup kaya fitur: mendukung REST API langsung (`GET`/`POST`/`PUT`/`DELETE`/`PATCH`), pseudo-SQL (`SELECT`, `INSERT`, `UPDATE`, `DELETE`, `TRUNCATE`, `CREATE/DROP COLLECTION`), cursor scroll cache untuk pagination, inline grid editing via `ApplyChanges`, snapshot download/upload, serta 7 modal UI khusus Qdrant dan mode pencarian lanjutan (`recommend`, `discover`, `sparse`, `hybrid`, `matrix`, `formula`, `groupby`) di `VectorSearchPanel.tsx`.

Namun audit menemukan beberapa celah kritis:

1. **Integritas data & presisi uint64 ID (P0)**: jalur fallback in-memory sort di `QdrantDriver.Execute` (`qdrant.go:1891`) memakai `json.Unmarshal` tanpa `UseNumber()`, sehingga point ID `uint64` > `2^53` terkorupsi menjadi `float64` notasi ilmiah; hal serupa terjadi di `parseIdList`/`parseIdOrVec` pada `VectorSearchPanel.tsx:732,761`. Selain itu `QdrantPointModal.tsx:295-324` memakai `PUT /collections/{name}/points/payload` (overwrite penuh) saat edit point, yang berisiko menghapus payload field lain bila fetch awal gagal atau terlambat.
2. **Keamanan, guard `isReadOnly`, & proteksi OOM (P0–P1)**: `QdrantDriver.doRequest` (`qdrant.go:115`) memanggil `io.ReadAll(resp.Body)` tanpa batas ukuran, sedangkan in-memory sort (`qdrant.go:1877`) mengambil `limit + offset + 1` titik dalam satu request. Di UI, `QdrantCollectionModal.tsx`, `QdrantCreateCollectionModal.tsx`, `QdrantInfoModal.tsx`, dan `DatabaseExplorer.tsx` tidak menyembunyikan tombol mutasi saat koneksi berstatus `isReadOnly`.
3. **Ketidakkonsistenan nested payload & sampling skema (P1)**: `GetTableStructure` (`qdrant.go:451-547`) hanya mengambil sampel 20 point dan tidak meratakan nested object (`a.b`), padahal `lookupPayloadPath` (`qdrant.go:855-878`) mendukung path bertitik `a.b`, sedangkan `ApplyChanges` (`qdrant.go:2290-2372`) menulis key bertitik secara literal `"a.b"` alih-alih nested object.
4. **Celah koneksi TLS Qdrant Cloud & UX yang tidak semestinya (P1–P2)**: `ConnectionDialog.tsx:292-296` me-reset `sslMode` ke `'disable'` secara default untuk driver HTTP/non-SQL sehingga host Qdrant Cloud tanpa awalan `https://` berisiko terhubung via `http://` polos. Beberapa fitur pseudo-SQL DML (`TRUNCATE`/`DELETE FROM`) dan konsep database/schema `"default"` membingungkan karena Qdrant bersifat collection-first dan REST-native.

---

## 2. Bug & Gap Teknis

### `QD-01` — Presisi point ID `uint64` > `2^53` rusak di jalur in-memory sort `Execute`
- **Kategori**: `BUG` | **Prioritas**: `P0` | **Usaha**: `S`
- **Lokasi**: `internal/driver/qdrant/qdrant.go:1891` (`QdrantDriver.Execute`)
- **Masalah**: Jalur cursor scroll normal sudah memakai `decodeJSONUseNumber` (`qdrant.go:628-632, 1716, 1757, 1808, 1842`), tetapi jalur fallback in-memory sort (`ORDER BY` pada field yang tidak terindeks atau offset besar) memanggil `json.Unmarshal(respBytes, &scrollResp)` secara langsung. Akibatnya point ID bertipe integer 64-bit di atas `2^53` berubah menjadi `float64`, kehilangan digit presisi saat ditampilkan di grid dan saat dikirim balik ke `ApplyChanges` (`update`/`delete` mengenai ID yang salah atau gagal `404`).
- **Perbaikan**: Ganti `json.Unmarshal(respBytes, &scrollResp)` dengan `decodeJSONUseNumber(respBytes, &scrollResp)` dan pastikan konversi `json.Number` di helper baris hasil menjaga representasi string/uint64 yang presisi.

### `QD-02` — `QdrantPointModal` memakai `PUT .../points/payload` yang menimpa seluruh payload saat edit
- **Kategori**: `BUG` | **Prioritas**: `P0` | **Usaha**: `S`
- **Lokasi**: `frontend/src/components/modals/QdrantPointModal.tsx:104-135, 295-324`
- **Masalah**: Saat mode edit, modal memanggil `GET /collections/{name}/points/{id}` di background untuk memuat payload penuh, lalu saat user menekan Save ia mengirim `PUT /collections/{name}/points/payload` yang mengganti *seluruh* payload point di Qdrant. Jika `GET` awal gagal, timeout, atau user menekan Save sebelum `GET` selesai, seluruh field payload yang tidak ikut termuat akan terhapus permanen.
- **Perbaikan**: Blokir tombol Save dan tampilkan indikator loading sampai `GET` point awal benar-benar sukses (atau tampilkan error state yang jelas bila gagal), dan gunakan `POST /collections/{name}/points/payload` (partial merge) ketika user hanya mengubah sebagian field atau saat `upsert` penuh tidak dibutuhkan.

### `QD-03` — `io.ReadAll(resp.Body)` tanpa batas ukuran berisiko OOM pada response besar
- **Kategori**: `BUG` | **Prioritas**: `P0` | **Usaha**: `S`
- **Lokasi**: `internal/driver/qdrant/qdrant.go:115` (`QdrantDriver.doRequest`)
- **Masalah**: `doRequest` membaca seluruh `resp.Body` dengan `io.ReadAll(resp.Body)` tanpa `io.LimitReader`. Request REST manual atau scroll point dengan payload/vector besar (misalnya `with_vector: true` dengan ribuan dimensi atau `limit` besar) dapat menghabiskan RAM aplikasi desktop secara tiba-tiba.
- **Perbaikan**: Bungkus `resp.Body` dengan `io.LimitReader(resp.Body, maxResponseBytes+1)` (misalnya 64 MiB untuk query JSON) dan kembalikan error yang informatif jika ukuran response melebihi batas, sembari mengecualikan jalur streaming `DownloadSnapshot` yang memang menulis langsung ke file.

### `QD-04` — In-memory sort `Execute` mengambil `limit + offset + 1` sekaligus & cache cursor di-wipe total saat > 64 entri
- **Kategori**: `BUG` | **Prioritas**: `P1` | **Usaha**: `M`
- **Lokasi**: `internal/driver/qdrant/qdrant.go:1352, 1877` (`QdrantDriver.Execute`, `cursorCache`)
- **Masalah**: Pertama, saat `ORDER BY` tidak memakai `order_by` Qdrant native, fallback `qdrant.go:1877` meminta `limit + offset + 1` point dalam satu HTTP POST scroll; jika `offset` besar (halaman jauh), Qdrant mengirim puluhan ribu vector/payload sekaligus. Kedua, `cursorCache` (`qdrant.go:1352`) menghapus *seluruh* cache ketika jumlah entri melebihi 64 alih-alih melakukan eviksi LRU/entri tertua, sehingga user yang membuka beberapa tab/koleksi bersamaan terus kehilangan posisi pagination.
- **Perbaikan**: Terapkan batas maksimum `offset + limit` pada in-memory sort (atau iterasi scroll bertahap dengan cap jumlah point yang jelas beserta peringatan di UI), dan ganti pembersihan total `cursorCache` dengan eviksi entri tertua (FIFO/LRU sederhana).

### `QD-05` — Ketidakcocokan nested payload (`a.b`) antara `GetTableStructure`, `lookupPayloadPath`, dan `ApplyChanges`
- **Kategori**: `BUG` | **Prioritas**: `P1` | **Usaha**: `M`
- **Lokasi**: `internal/driver/qdrant/qdrant.go:451-547` (`GetTableStructure`), `855-878` (`lookupPayloadPath`), `2290-2372` (`ApplyChanges`)
- **Masalah**: `lookupPayloadPath` mendukung pembacaan field bertingkat seperti `meta.author`, dan `payload_schema` di Qdrant juga sering mendaftarkan index bertitik `meta.author`. Namun `GetTableStructure` hanya menyampel 20 point di level top-level payload sehingga kolom nested dari data tidak terdeteksi bila belum diindeks. Sebaliknya, `ApplyChanges` (`qdrant.go:2290-2372`) menulis `payload[k] = val` secara langsung: jika user mengedit kolom `meta.author`, yang tertulis ke Qdrant adalah key literal `"meta.author"` di root, bukan objek bersarang `{"meta": {"author": ...}}`.
- **Perbaikan**: Samakan konvensi nested path di `GetTableStructure` (opsional flatten 1–2 level atau tandai field dari `payload_schema`), dan buat helper `setNestedPayloadPath(payload, key, val)` di `ApplyChanges` agar path bertitik memperbarui objek bersarang dengan benar (kecuali bila key literal bertitik memang sudah ada di payload asli).

### `QD-06` — `ListObjects` menelan error per-koleksi secara diam-diam
- **Kategori**: `BUG` | **Prioritas**: `P1` | **Usaha**: `S`
- **Lokasi**: `internal/driver/qdrant/qdrant.go:391-440` (`QdrantDriver.ListObjects`)
- **Masalah**: Worker pool `ListObjects` (hingga 8 goroutine) mengambil detail tiap koleksi dengan `GET /collections/{name}`, lalu mengabaikan `infoErr` dengan mengembalikan `RowEstimate: -1`. Jika terjadi error autentikasi parsial (RBAC per koleksi di Qdrant Cloud), timeout jaringan, atau koleksi baru saja terhapus, UI explorer tidak mendapat pesan kegagalan sama sekali.
- **Perbaikan**: Bedakan error `404` (koleksi dihapus di tengah iterasi -> skip) dengan error `401`/`403`/network/timeout (catat warning atau kembalikan error bila semua/sebagian gagal karena auth/jaringan), serta sertakan status error ringkas di metadata/log.

### `QD-07` — `VectorSearchPanel` merusak point ID `> 2^53` dan menelan error JSON `formula` secara diam-diam
- **Kategori**: `BUG` | **Prioritas**: `P1` | **Usaha**: `S`
- **Lokasi**: `frontend/src/components/grid/VectorSearchPanel.tsx:732, 761, 875-878`
- **Masalah**: Pada mode `recommend` dan `discover`, `parseIdList` (`732`) dan `parseIdOrVec` (`761`) mengonversi string angka `/^-?\d+$/` menggunakan `Number(s)`, yang merusak presisi integer Qdrant ID di atas `Number.MAX_SAFE_INTEGER` (`2^53 - 1`). Pada mode `formula` (`875-878`), `try { parsedFormula = JSON.parse(...) } catch {}` menelan syntax error JSON dan diam-diam mengirim `{"sum":["$score"]}` sehingga user mengira formulanya dijalankan padahal tidak.
- **Perbaikan**: Gunakan angka JS hanya jika `Number.isSafeInteger(Number(s))` (jika tidak, kirim atau validasi sebagai string/BigInt literal di JSON atau tampilkan peringatan, serta gunakan JSON raw/string bila perlu), dan pada mode `formula` tampilkan error validasi JSON di UI alih-alih fallback diam-diam.

### `QD-08` — Modal Qdrant dan `DatabaseExplorer` belum menegakkan mode `isReadOnly` di UI
- **Kategori**: `BUG` | **Prioritas**: `P1` | **Usaha**: `S`
- **Lokasi**: `frontend/src/components/modals/QdrantCollectionModal.tsx`, `QdrantCreateCollectionModal.tsx`, `QdrantInfoModal.tsx`, `frontend/src/components/layout/DatabaseExplorer.tsx:4900-4912`
- **Masalah**: Meski backend `ValidateReadOnlyScript` di `splitter.go` menolak request mutasi pada koneksi `isReadOnly`, `QdrantCollectionModal.tsx` (snapshot create, payload index create/delete, write-lock toggle), `QdrantInfoModal.tsx`, `QdrantCreateCollectionModal.tsx`, dan tombol `+` Create New Collection di `DatabaseExplorer.tsx:4900-4912` tetap aktif dan dapat diklik user pada koneksi read-only, baru gagal setelah request dikirim.
- **Perbaikan**: Teruskan prop `isReadOnly` ke semua modal Qdrant dan tombol explorer terkait untuk menonaktifkan aksi tulis beserta tooltip penjelas.

### `QD-09` — Koneksi Qdrant Cloud tanpa awalan `https://` berisiko turun ke `http://` polos karena default `sslMode = 'disable'`
- **Kategori**: `BUG` | **Prioritas**: `P1` | **Usaha**: `S`
- **Lokasi**: `frontend/src/components/modals/ConnectionDialog.tsx:292-296`, `internal/manager/session_manager.go:931-975` (`resolveHTTPBaseURL`, `buildHTTPDriverTLSConfig`)
- **Masalah**: `ConnectionDialog.tsx:292-296` mengatur `sslMode = 'disable'` secara default saat driver Qdrant dipilih. Jika user memasukkan host Qdrant Cloud seperti `xxx.us-east4-0.gcp.cloud.qdrant.io` tanpa mengetik `https://`, `resolveHTTPBaseURL` membentuk URL `http://...`, dan `buildHTTPDriverTLSConfig` mengembalikan `nil, nil` (plain HTTP tanpa TLS) sehingga API key terkirim tanpa enkripsi atau koneksi gagal. (Masalah konfigurasi HTTP/TLS bersama juga dirujuk ke [plan_shared.md](./plan_shared.md).)
- **Perbaikan**: Untuk driver `qdrant`, auto-aktifkan `sslMode` yang sesuai (atau deteksi host non-localhost / port `6333` pada domain `.cloud.qdrant.io` agar otomatis menyarankan/memakai `https://`), serta tampilkan toggle TLS yang jelas di `ConnectionDialog` khusus Qdrant.

### `QD-10` — `sqlSelectRegex` dan parser pseudo-SQL gagal pada query multiline atau literal yang berisi keyword SQL
- **Kategori**: `BUG` | **Prioritas**: `P2` | **Usaha**: `S`
- **Lokasi**: `internal/driver/qdrant/qdrant.go:836, 1002-1242` (`sqlSelectRegex`, `parseSimpleWhereToFilter`)
- **Masalah**: Parsing pseudo-SQL `SELECT` di `qdrant.go` memakai regex tunggal (`sqlSelectRegex`) dan pemecah klausa berbasis string. Query `SELECT` multiline, kondisi `WHERE` dengan string literal yang mengandung kata `ORDER BY` / `LIMIT` / `AND` / `OR`, atau klausa yang tidak didukung (`GROUP BY`, `JOIN`) menghasilkan kegagalan parsing atau pesan error generik yang tidak menunjuk letak kesalahannya.
- **Perbaikan**: Gunakan scanner token sederhana yang menghormati string literal bertanda kutip tunggal (`'...'`) sebelum memecah `WHERE`/`ORDER BY`/`LIMIT`, dan kembalikan error eksplisit bila user menulis `JOIN`/`GROUP BY`/`HAVING` yang tidak didukung Qdrant.

### `QD-11` — `QdrantPointModal` mengirim `vector: {}` kosong saat insert pada koleksi dengan konfigurasi vector tunggal/sparse
- **Kategori**: `BUG` | **Prioritas**: `P2` | **Usaha**: `S`
- **Lokasi**: `frontend/src/components/modals/QdrantPointModal.tsx:267-274`
- **Masalah**: Saat menambah point baru tanpa mengisi input vector, `QdrantPointModal.tsx:267-274` selalu mengisi `vector: {}`. Pada koleksi Qdrant yang memakai single unnamed dense vector (`[]float`) atau koleksi dengan strict vector validation, `vector: {}` ditolak server dengan HTTP `400 Bad Request`. Selain itu editor modal belum menyediakan input terstruktur untuk `sparse` vector (`{indices, values}`) maupun `multivector` (`[][]float`).
- **Perbaikan**: Kirim `vector` sesuai skema koleksi dari `GetTableStructure` (jika koleksi punya named vectors, kirim hanya nama yang diisi atau minta wajib isi untuk unnamed dense vector), dan sediakan tab/input JSON validasi untuk `sparse` dan `multivector`.

### `QD-12` — `GetTableStructure` mengabaikan parameter penting pada `payload_schema`
- **Kategori**: `BUG` | **Prioritas**: `P2` | **Usaha**: `S`
- **Lokasi**: `internal/driver/qdrant/qdrant.go:293-295, 451-547` (`GetTableStructure`)
- **Masalah**: Saat membaca `payload_schema` dari `GET /collections/{name}`, driver hanya menyimpan tipe data dasar dan kehilangan parameter index penting seperti `is_tenant`, `is_principal`, `on_disk`, dan konfigurasi `text` tokenizer (`word`, `prefix`, `multilingual`, `lowercase`). Akibatnya `QdrantCollectionModal` dan inspector skema tidak dapat menampilkan konfigurasi payload index yang sebenarnya.
- **Perbaikan**: Simpan detail parameter `payload_schema` di metadata kolom/index pada `TableStructure` atau kembalikan langsung di struct info koleksi agar UI dapat menampilkan badge `tenant`, `on_disk`, dan detail tokenizer.

### `QD-13` — `SplitHTTPOrSQLStatements` & `isReadOnlyHTTPCommand` perlu penguatan batas blok HTTP vs pseudo-SQL
- **Kategori**: `TEKNIS` | **Prioritas**: `P1` | **Usaha**: `M`
- **Lokasi**: `internal/driver/splitter.go:941-967, 1132-1220` (`isReadOnlyHTTPCommand`, `SplitHTTPOrSQLStatements`)
- **Masalah**: Kedua driver HTTP (`qdrant` dan `elasticsearch`) berbagi parser `SplitHTTPOrSQLStatements` dan `isReadOnlyHTTPCommand`. Perubahan pada kondisi body JSON multi-baris (misalnya baris di dalam JSON string yang diawali `GET /` atau `SELECT `) atau endpoint `POST` read-only vs mutasi berdampak langsung pada kedua driver.
- **Perbaikan**: Tangani sepenuhnya di [plan_shared.md](./plan_shared.md) dengan test matrix khusus Qdrant (`POST /collections/{name}/points` read-only vs `/points/delete` mutasi, serta JSON multiline).

---

## 3. Fitur yang Belum Ada

### `QD-14` — Manajemen Collection Aliases (`GET /aliases`, switch alias atomic)
- **Kategori**: `FITUR` | **Prioritas**: `P1` | **Usaha**: `M`
- **Lokasi**: `internal/driver/qdrant/qdrant.go`, `frontend/src/components/modals/QdrantCollectionModal.tsx`
- **Masalah**: Qdrant menggunakan aliases untuk zero-downtime reindexing / blue-green deployment (`POST /collections/aliases` dengan `create_alias`, `delete_alias`, `rename_alias`), tetapi DHub belum memiliki UI maupun tampilan daftar alias di Explorer/Collection Modal.
- **Perbaikan**: Tampilkan alias aktif per koleksi di `QdrantInfoModal` / `QdrantCollectionModal` dan sediakan aksi atomic `create`/`rename`/`delete` alias (dinonaktifkan saat `isReadOnly`).

### `QD-15` — Dukungan penuh Query API v1.10+ (`/points/query` & `/points/query/batch`) di editor & explain/profile
- **Kategori**: `FITUR` | **Prioritas**: `P2` | **Usaha**: `M`
- **Lokasi**: `internal/driver/qdrant/qdrant.go`, `frontend/src/components/grid/VectorSearchPanel.tsx`
- **Masalah**: `VectorSearchPanel.tsx` sudah merakit request `/points/query` (termasuk `recommend`, `discover`, `hybrid` RRF/DBSF, `formula`, `groupby`), tetapi belum ada helper/preview hasil `query_groups` yang rapi di Data Grid (hasil `groups[]` dari `/points/query/groups` tidak ter-flatten seperti `points[]`), dan belum ada mode `batch` query.
- **Perbaikan**: Tambahkan parser hasil `result.groups` di `QdrantDriver.Execute` agar setiap hit dalam group tampil dengan kolom `group_id` di grid, serta opsi inspect raw response JSON.

### `QD-16` — Cluster, Shard Keys, & Snapshot Management lebih lengkap (termasuk Cloud/S3 & recovery status)
- **Kategori**: `FITUR` | **Prioritas**: `P2` | **Usaha**: `M`
- **Lokasi**: `internal/driver/qdrant/qdrant.go`, `internal/services/schema_service.go`, `frontend/src/components/modals/QdrantCollectionModal.tsx`
- **Masalah**: Snapshot saat ini hanya mendukung snapshot lokal per koleksi (`DownloadQdrantSnapshot`, `UploadQdrantSnapshot`), belum mendukung full cluster snapshot (`/snapshots`), snapshot recovery dari URL, maupun inspeksi/pembuatan custom `shard_keys` (distributed deployment / multi-tenancy sharding).
- **Perbaikan**: Tambahkan tab Shard Keys & Full Snapshots di `QdrantInfoModal` / `QdrantCollectionModal` menggunakan endpoint resmi `/cluster`, `/collections/{name}/shards`, dan `/snapshots`.

### `QD-17` — Editor & visualizer `Sparse` vectors serta `Quantization` / `HNSW` tuning di UI Create/Update Collection
- **Kategori**: `FITUR` | **Prioritas**: `P2` | **Usaha**: `M`
- **Lokasi**: `frontend/src/components/modals/QdrantCreateCollectionModal.tsx`, `frontend/src/components/modals/QdrantCollectionModal.tsx`
- **Masalah**: `QdrantCreateCollectionModal.tsx` masih berfokus pada dense vector dasar, belum menyediakan opsi lengkap untuk `sparse_vectors` (`modifier: idf`), `quantization_config` (Scalar/Product/Binary quantization), `strict_mode_config`, atau update parameter `PATCH /collections/{name}` (misalnya mengubah `indexing_threshold` atau `hnsw_config`).
- **Perbaikan**: Tambahkan section opsional Advanced Config (Sparse, Quantization, HNSW, On-Disk) di `QdrantCreateCollectionModal` dan form `PATCH` konfigurasi di `QdrantCollectionModal`.

### `QD-18` — Export & Import Qdrant points yang mempertahankan vector & nested payload secara utuh
- **Kategori**: `FITUR` | **Prioritas**: `P2` | **Usaha**: `M`
- **Lokasi**: `internal/services/export_service.go` (`flattenQdrantPointRecord`, `ImportFileToTable`)
- **Masalah**: Saat export/import JSON/JSONL/CSV lewat `export_service.go`, struktur nested payload, named vectors, dan sparse vectors sering ter-flatten atau kehilangan tipe vector saat diimpor ulang.
- **Perbaikan**: Sediakan format export JSONL native Qdrant (`{id, vector, payload}`) serta mode import bulk `PUT /collections/{name}/points` yang memetakan `id`, `vector`, dan `payload` tanpa merusak struktur bersarang (dirujuk juga ke [plan_shared.md](./plan_shared.md)).

### `QD-19` — Cancel query aktif via `context.WithCancel` yang terhubung ke `QueryService.CancelQuery`
- **Kategori**: `FITUR` | **Prioritas**: `P1` | **Usaha**: `S`
- **Lokasi**: `internal/driver/qdrant/qdrant.go`, `internal/services/query_service.go`
- **Masalah**: Request HTTP Qdrant yang berat (misalnya scroll ratusan ribu point atau `exact: true` vector search besar) tidak langsung membatalkan HTTP client request jika `CancelQuery` dipanggil tidak meneruskan `ctx` ke semua tahap `Execute` (terutama loop scroll atau `ListObjects`).
- **Perbaikan**: Pastikan `ctx` dari `Execute(ctx, req)` diteruskan ke `http.NewRequestWithContext(ctx, ...)` di semua pemanggilan `doRequest`, `ListObjects`, dan `GetTableStructure`.

---

## 4. Fitur yang Sebaiknya Tidak Ada (`HAPUS`)

### `QD-20` — Hapus atau batasi pseudo-SQL DML destruktif (`TRUNCATE TABLE`, `DELETE FROM`, `DROP COLLECTION`) pada driver Qdrant
- **Kategori**: `HAPUS` | **Prioritas**: `P2` | **Usaha**: `S`
- **Lokasi**: `internal/driver/qdrant/qdrant.go` (handler pseudo-SQL DML di `Execute`), `internal/driver/splitter.go`
- **Masalah**: Qdrant bukan database relasional; mendukung sintaks SQL palsu seperti `TRUNCATE TABLE` atau `DELETE FROM ...` memberi ilusi semantik SQL (seperti transaksi/rollback/cascading) padahal di balik layar ia menjalankan `POST /points/delete` atau `DELETE /collections/...` secara langsung dan permanen. (Catatan: `DatabaseExplorer.tsx:2380, 2484` sudah mengirim endpoint REST native `DELETE /collections/...` dan `POST /collections/.../points/delete`.)
- **Perbaikan**: Pertahankan pseudo-SQL hanya sebagai lapisan baca opsional (`SELECT` untuk kemudahan grid/paging) atau beri peringatan/deprecate pseudo-DML dan arahkan semua operasi tulis/hapus ke REST API native Qdrant agar konsisten dengan dokumentasi resmi Qdrant.

### `QD-21` — Hilangkan tampilan/konsep `Database` & `Schema` `"default"` yang tidak relevan pada UI Qdrant
- **Kategori**: `HAPUS` | **Prioritas**: `P3` | **Usaha**: `S`
- **Lokasi**: `internal/driver/qdrant/qdrant.go` (`ListDatabases`, `ListSchemas`), `frontend/src/utils/driverCapabilities.ts`
- **Masalah**: Qdrant tidak memiliki konsep multi-database maupun schema; semuanya berada di level cluster -> collections. Menampilkan node/dropdown `default` di berbagai tempat UI menambah noise dan berpotensi memicu bug saat tab query atau modal meneruskan string `database`/`schema` ke helper yang menganggapnya sebagai nama namespace SQL.
- **Perbaikan**: Evaluasi perapian UI di `driverCapabilities.ts` agar hierarki explorer dan header tab Qdrant langsung menampilkan `Cluster -> Collections` tanpa dropdown schema/database palsu.

---

## 5. Urutan Pengerjaan (Roadmap)

| Fase | Item | Fokus Utama | Perkiraan Usaha |
| :--- | :--- | :--- | :--- |
| **Fase 1 — Keamanan & Integritas Data** | `QD-01`, `QD-02`, `QD-03`, `QD-07`, `QD-08`, `QD-09`, `QD-19` | Presisi `uint64` ID, partial payload save, limit `io.ReadAll`, guard `isReadOnly` UI, default TLS Qdrant Cloud, propagasi `ctx` | M |
| **Fase 2 — Kestabilan Query & Skema** | `QD-04`, `QD-05`, `QD-06`, `QD-10`, `QD-11`, `QD-12`, `QD-13` | Cursor cache LRU & batas in-memory sort, nested payload path, error `ListObjects`, parser `WHERE` aman kutip, detail `payload_schema` | L |
| **Fase 3 — Fitur Ekosistem Qdrant** | `QD-14`, `QD-15`, `QD-16`, `QD-17`, `QD-18` | Aliases, hasil `query/groups`, cluster/shard keys, sparse/quantization UI, export/import JSONL native | L |
| **Fase 4 — Pembersihan UX** | `QD-20`, `QD-21` | Deprecate pseudo-SQL DML, hilangkan noise `database`/`schema` `"default"` | S |

---

## 6. Catatan untuk Pelaksana

- **Unit test HTTP mock**: `internal/driver/qdrant/qdrant_test.go` sudah menggunakan `httptest.NewServer`; tambahkan test regresi untuk ID `uint64 > 2^53` (misal `9007199254740993`) di jalur in-memory sort `ORDER BY`, response melebihi batas `io.LimitReader`, dan nested payload `a.b` di `ApplyChanges`.
- **Sinkronisasi dengan `plan_shared.md`**: Pastikan perubahan pada `SplitHTTPOrSQLStatements`, `isReadOnlyHTTPCommand`, dan `buildHTTPDriverTLSConfig` diuji bersama driver `elasticsearch` agar tidak menimbulkan regresi silang.
- **Verifikasi frontend**: Setelah mengubah `VectorSearchPanel.tsx` dan modal Qdrant, pastikan tipe ID `string | number` tetap konsisten dengan `gridFormatters.ts` sehingga ID besar tidak pernah dikonversi paksa lewat `Number(...)`.
