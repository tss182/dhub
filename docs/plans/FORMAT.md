# Format Plan Review Driver DHub

Semua file `plan_*.md` di folder ini memakai format yang sama supaya bisa dikerjakan oleh junior programmer atau model AI yang lebih murah tanpa konteks tambahan.

## Bahasa dan gaya

- Bahasa Indonesia. Istilah teknis (nama fungsi, tipe, SQL, nama file) tetap apa adanya.
- Kalimat pendek dan lengkap. Jangan berasumsi pembaca tahu konteks. Sebut nama file dan fungsi secara lengkap.
- Setiap klaim bug harus menunjuk lokasi kode nyata: `path/file.go:123` (nomor baris dari working tree saat review) dan nama fungsi.

## Prioritas, effort, kategori

- **P0**: keamanan, atau kehilangan/korupsi data. Kerjakan dulu.
- **P1**: hasil salah atau fitur inti rusak pada kasus umum.
- **P2**: fitur yang belum ada tapi wajar diharapkan dari klien database untuk engine ini.
- **P3**: nice-to-have atau hutang teknis.

Effort: **S** (< ½ hari), **M** (½–2 hari), **L** (> 2 hari).

Kategori:
- **BUG**: perilaku salah yang harus diperbaiki.
- **FITUR**: fitur yang belum ada.
- **HAPUS**: fitur/perilaku yang sebaiknya tidak ada (berbahaya, menyesatkan, tidak relevan untuk engine ini, atau kode mati).
- **TEKNIS**: hutang teknis (duplikasi, test hilang, dsb.).

## Struktur file

```
# Rencana Perbaikan Driver <Nama> — DHub

Tanggal review: <YYYY-MM-DD>. Commit basis: <hash pendek>.

## 0. Cakupan
Tabel file yang direview (backend, frontend, test, library + versi dari go.mod).
Hasil `go test` untuk paket driver ini (lulus/gagal).

## 1. Ringkasan temuan
| ID | Judul | Kategori | Prio | Effort |
Urutkan dari P0 ke P3.

## 2. Detail temuan
Satu subbagian per ID, dengan isi wajib:

### <ID> — <Judul>
- **Kategori / Prio / Effort**:
- **Lokasi**: `file.go:baris` (fungsi)
- **Masalah**: apa yang salah, dengan potongan kode singkat jika perlu.
- **Dampak**: apa yang dialami user.
- **Cara reproduksi**: langkah atau query konkret.
- **Langkah perbaikan**: daftar bernomor, cukup rinci sehingga junior bisa mengikuti
  (file mana diubah, fungsi apa ditambah, contoh kode/pseudocode).
- **Test yang harus ditambah**: nama test, input, expected output.
- **Kriteria selesai**: checklist yang bisa diverifikasi.

## 3. Fitur yang belum ada
(Boleh digabung ke Bagian 2 dengan kategori FITUR; Bagian ini berisi daftar singkat + alasan.)

## 4. Fitur yang sebaiknya tidak ada (HAPUS)
Alasan, risiko kalau dibiarkan, dan cara menghapus/mengganti dengan aman.

## 5. Urutan pengerjaan
Fase bernomor (mis. Fase 1: P0 keamanan), daftar ID per fase, dependensi antar ID,
dan file yang rawan konflik bila dikerjakan paralel.

## 6. Catatan untuk pelaksana
Cara menjalankan test, cara menyiapkan database lokal (docker), jebakan umum.
```

## Aturan ID

Prefiks ID per file supaya unik di seluruh folder:

| File | Prefiks |
| :--- | :--- |
| plan_shared.md (kode bersama) | `SH-` |
| plan_postgres.md | `PG-` |
| plan_mysql_mariadb.md | `MY-` |
| plan_sqlite.md | `SL-` |
| plan_mssql.md | `MS-` |
| plan_oracle.md | `OR-` |
| plan_clickhouse.md | `CH-` |
| plan_mongodb.md | `MG-` |
| plan_redis.md | `RD-` |
| plan_qdrant.md | `QD-` |
| plan_elasticsearch.md | `ES-` |

Contoh: `PG-01`, `PG-02`. Bila temuan di driver ternyata akar masalahnya di kode bersama (`executor.go`, `splitter.go`, `session_manager.go`, service umum), tulis singkat di file driver dan rujuk ke ID `SH-` dengan kalimat "lihat plan_shared.md" (jangan duplikasi detailnya).
