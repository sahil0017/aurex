# Phase 1 Engineering Specification: Core Storage Engine

> **Archived, and not how AUREX works.** This is the original design. What was built differs: for
> example, recovery only redoes, and page headers take 40 bytes. See [Storage format](../storage-format.md),
> [Architecture](../ARCHITECTURE.md) and [Decisions](../decisions.md).

This specification defines the exact on-disk formats, memory management, Write-Ahead Logging (WAL), crash recovery protocol, and B+ Tree indexing for **AUREX Phase 1**.

> **Goal:** Establish rock-solid, crash-safe single-node persistent storage with verified CRUD and recovery before building higher layers.

---

## 1. Design Constraints & Defaults

| Parameter | Default | Configurable Range | Notes |
| --- | --- | --- | --- |
| Page Size | `8192` bytes (8 KiB) | `4096`, `8192`, `16384`, `32768` | Fixed at database creation (stored in File Header Page 0) |
| Endianness | Little-Endian | Fixed | All multi-byte integers on disk use Little-Endian |
| Checksum | CRC32C (Castagnoli) | Fixed | Computed over page/WAL payload; detects torn writes & bit rot |
| Implementation | Pure Go (`core/*`) | Opt-in C via build tag later | Interfaces designed for zero-copy byte slices |

---

## 2. Binary File & Page Layout (`core/page`, `core/storage`)

Each storage segment file consists of fixed-size contiguous pages indexed by `PageID` (`uint64`).

### 2.1 File Header Page (`PageID = 0`)

| Offset | Size | Field | Description |
| --- | --- | --- | --- |
| `0` | 8 | `Magic` | ASCII `"AUREXDB\x00"` |
| `8` | 2 | `FormatVersion` | `1` |
| `10` | 2 | `PageSize` | Page size in bytes (e.g., `8192`) |
| `12` | 4 | `Flags` | Reserved feature flags |
| `16` | 8 | `PageCount` | Total allocated pages in this file |
| `24` | 8 | `FreeListHead` | `PageID` of first free page (`0` if none) |
| `32` | 8 | `CatalogRootPage` | Root `PageID` of the system catalog B+ Tree |
| `40` | 8 | `CheckpointLSN` | LSN of last completed checkpoint |
| `48` | 4 | `Checksum` | CRC32C of bytes `[0..48)` |

### 2.2 Common Page Header (32 Bytes, Every Data/Index Page)

| Offset | Size | Field | Description |
| --- | --- | --- | --- |
| `0` | 8 | `PageID` | Unique page identifier within segment |
| `8` | 8 | `PageLSN` | LSN of the latest WAL record that modified this page |
| `16` | 4 | `Checksum` | CRC32C over `[0..16)` + `[20..PageSize)` |
| `20` | 1 | `PageType` | `1=HeapSlotted`, `2=BTreeInternal`, `3=BTreeLeaf`, `4=Overflow`, `5=Free` |
| `21` | 1 | `Flags` | Page-type-specific bitflags |
| `22` | 2 | `SlotCount` | Number of slot entries in the slot directory |
| `24` | 2 | `FreeStart` | Byte offset to end of slot directory (grows upward) |
| `26` | 2 | `FreeEnd` | Byte offset to start of tuple data (grows downward) |
| `28` | 2 | `FragmentedBytes` | Reclaimable dead space from deleted/updated tuples |
| `30` | 2 | `Reserved` | Zeroed for 8-byte alignment |

### 2.3 Slotted-Page Record Format (`PageType = 1`)

```text
+-----------------------------------------------------------------------+
| Page Header (32 B)                                                    |
+-----------------------------------------------------------------------+
| Slot[0] (6 B) | Slot[1] (6 B) | ... | Slot[N-1] (6 B)                 |
+-----------------------------------------------------------------------+
|                      Free Space (FreeStart .. FreeEnd)                |
+-----------------------------------------------------------------------+
| ... | Tuple[1] | Tuple[0]                                             |
+-----------------------------------------------------------------------+
```

- **Slot Entry (6 bytes):**
  - `Offset` (`uint16`): byte offset of tuple within page (`0` indicates deleted/tombstone slot).
  - `Length` (`uint16`): byte length of tuple payload.
  - `Flags` (`uint16`): `0x01 = Deleted`, `0x02 = OverflowPointer`, `0x04 = Redirect`.
- **Record Identifier (`RID`):** `(PageID uint64, SlotID uint16)`.
- **Tuple Header (MVCC-ready from Day 1):**
  - `Xmin` (`uint64`): Creating transaction ID.
  - `Xmax` (`uint64`): Deleting/updating transaction ID (`0` if live).
  - `PrevPageID` (`uint64`) + `PrevSlotID` (`uint16`): Pointer to previous MVCC version (`0, 0` if none).
  - `Payload`: Encoded record bytes (or overflow page chain pointer if payload exceeds `PageSize / 2`).
- **Compaction:** When `FreeEnd - FreeStart` is insufficient for an insert, but `(FreeEnd - FreeStart) + FragmentedBytes` is sufficient, the page compacts live tuples in-place without changing any `SlotID` (preserving all index `RID`s).

---

## 3. Buffer Pool Manager (`core/buffer`)

The buffer pool caches fixed-size page frames in memory and coordinates disk I/O with the WAL manager.

### Core Responsibilities
- **Frame Table:** Fixed array of `N` frames (`[]byte` slices of `PageSize`), each with metadata: `PageID`, `PinCount`, `Dirty`, `PageLSN`, and RWMutex latch.
- **Page Table:** Concurrent map `PageID → FrameID`.
- **Eviction Policy:** **Clock-Pro** or **LRU-K (K=2)** to avoid sequential-scan cache pollution. Only frames with `PinCount == 0` are evictable.
- **WAL-Before-Flush Rule (Strict):** Before evicting or flushing any dirty page `P`, the buffer pool **must** call `wal.FlushTo(P.PageLSN)` so the log record is durable on disk before the modified page hits disk.
- **Checkpointing:** Periodically flushes dirty pages and writes a `CHECKPOINT` WAL record + updates `FileHeader.CheckpointLSN`.

### Key Go Interface
```go
type BufferPool interface {
    FetchPage(ctx context.Context, pageID PageID) (*Frame, error)
    NewPage(ctx context.Context, pageType PageType) (*Frame, error)
    UnpinPage(pageID PageID, isDirty bool, pageLSN LSN) error
    FlushPage(ctx context.Context, pageID PageID) error
    FlushAll(ctx context.Context) error
}
```

---

## 4. Write-Ahead Log (`core/wal`)

The WAL is an append-only sequence of segmented log files (`wal-00000001.log`, default segment size `64 MiB`), monotonically addressed by **LSN** (`uint64`, logical byte offset / sequence).

### 4.1 WAL Record Format

| Offset | Size | Field | Description |
| --- | --- | --- | --- |
| `0` | 4 | `TotalLength` | Total byte length of this record (including header & trailer) |
| `4` | 8 | `LSN` | Monotonic Log Sequence Number |
| `12` | 8 | `PrevLSN` | Previous LSN for the same `TxnID` (`0` if first) |
| `20` | 8 | `TxnID` | Transaction ID |
| `28` | 1 | `RecordType` | `BEGIN`, `INSERT`, `UPDATE`, `DELETE`, `COMMIT`, `ABORT`, `CLR`, `CHECKPOINT` |
| `29` | 3 | `Reserved` | Zeroed |
| `32` | 8 | `PageID` | Target page ID (if page-modifying record) |
| `40` | var | `Payload` | Before-image (undo) and/or after-image (redo) bytes |
| `end-4` | 4 | `Checksum` | CRC32C over `[0 .. end-4)` |

### 4.2 Durability & Group Commit
- **Force-at-Commit:** `COMMIT` writes a `COMMIT` WAL record and calls `fsync` before returning success to the caller.
- **Group Commit:** Concurrent committing transactions batch into a single `write` + `fsync` cycle to maximize throughput on NVMe/SSD.
- **Steal / No-Force:** Dirty pages may be evicted before commit (Steal — handled by Undo), and committed dirty pages need not be flushed immediately at commit (No-Force — handled by Redo).

---

## 5. Crash Recovery Protocol (`core/recovery`)

Phase 1 implements **ARIES-style 3-phase recovery** on startup whenever the engine detects an unclean shutdown:

1. **Analysis Phase:**
   - Start from `FileHeader.CheckpointLSN` (or LSN `0` if no checkpoint).
   - Scan WAL forward to rebuild the **Active Transaction Table (ATT)** and **Dirty Page Table (DPT)**.
   - Stop gracefully at the first truncated or CRC-invalid tail record (discarding partial torn writes at EOF).
2. **Redo Phase (Repeating History):**
   - Starting from `min(RecLSN)` in DPT, replay every modifying record (`INSERT`, `UPDATE`, `DELETE`, `CLR`) where `page.PageLSN < record.LSN`.
   - Re-apply after-images and update `page.PageLSN = record.LSN`.
3. **Undo Phase:**
   - For every transaction still active (uncommitted) in ATT, walk `PrevLSN` backwards in descending LSN order.
   - Apply before-images and log a **Compensation Log Record (CLR)** so crashes during recovery are themselves idempotent.
   - Write an `ABORT` record once each loser transaction is fully undone.
4. **Post-Recovery Checkpoint:**
   - Flush dirty pages and write a clean `CHECKPOINT` record.

---

## 6. B+ Tree Index (`core/index/btree`)

Phase 1 provides a disk-backed, latch-coupled B+ Tree stored in the same page/buffer pool subsystem.

- **Key Encoding:** Length-prefixed byte keys with lexicographical ordering (fixed-width integers encoded big-endian with sign-bit flip so byte comparison == numeric comparison).
- **Leaf Pages (`PageType = 3`):**
  - Store `(Key, RID)` pairs sorted by key.
  - Doubly-linked via `PrevLeafPageID` and `NextLeafPageID` in a 16-byte B+ Tree sub-header for fast range scans.
- **Internal Pages (`PageType = 2`):**
  - Store `K` separator keys and `K+1` child `PageID` pointers.
- **Concurrency:** Latch crabbing (shared latches down the tree for reads; optimistic read-latch to leaf with write-latch fallback on split/merge).
- **WAL Integration:** Every structural split/merge and key insert/delete logs physical/logical redo+undo records under the buffer pool's `PageLSN` protocol.

---

## 7. Phase 1 Package Layout

```text
core/
├── page/        # Page header, slotted-page codec, checksums
├── storage/     # DiskManager, segment files, file header, free list
├── buffer/      # BufferPool, Frame latches, Clock-Pro / LRU-K replacer
├── wal/         # WAL writer, group commit, segment rotation, log reader
├── recovery/    # ARIES Analysis, Redo, Undo, CLR handling
├── transaction/ # Basic TxnManager (TxnID allocation, Begin/Commit/Abort)
└── index/
    └── btree/   # Disk-backed B+ Tree (point lookup, range scan, insert, delete)
```

---

## 8. Phase 1 Verification & Acceptance Tests

Phase 1 is complete only when all of the following pass cleanly under `go test -race ./...`:

1. **Page & Checksum Integrity:** Slotted-page insert, update, delete, in-place compaction, overflow handling, and intentional bit-flip corruption detection.
2. **Buffer Pool Stress:** Concurrent `FetchPage`/`NewPage`/`UnpinPage` with pool size smaller than working set (heavy eviction) verifying zero data loss and strict `WAL-Before-Flush`.
3. **B+ Tree Correctness:** Randomized insert/delete/point-lookup/range-scan fuzz tests (100k+ keys) causing multi-level splits and merges, verified against an in-memory reference map.
4. **Crash Recovery Fault Injection:**
   - Kill after uncommitted writes → verify Undo restores pre-txn state.
   - Kill after `COMMIT` but before page flush → verify Redo restores committed state.
   - Truncated / corrupted tail WAL record → verify clean truncation and recovery.
   - Crash *during* Undo phase → verify CLR idempotency on second restart.
5. **Baseline Benchmarks:** Measure local indexed point-read P95 latency, sequential insert throughput, and group-commit TPS on local SSD.
