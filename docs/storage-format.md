# Storage format, version 5

Integers are little-endian. Checksums are CRC-32C. The format may change without a
migration path until a first release.

Since version 2, the entries of record indexes hold no value. Since version 3, a relation's
value leaves out its ends and name, which are its key, and there is no list of where claims
were first made, which their first versions show. Version 4 was given to databases that used
permissions, space limits, tenants, the task queue, views, triggers, `DEFAULT`, `CHECK` or a
primary key of several fields. Since version 5, the keys of claims hold numbers instead of text.
Earlier versions are read, and become version 5 when they are opened, so that earlier programs,
which would misread them, refuse them.

Claims are in three collections. A number in their keys is a byte from 1 to 8, then that many
bytes, most significant first, so byte order is the order of the numbers.

| Collection | Key | Value |
|---|---|---|
| `sys/versions` | The claim's number, then nothing for a version on `main` whose sequence number is the claim's own, as the first mostly is. Otherwise the branch (empty for `main`), NUL, and the sequence number in base 36 | The version |
| `sys/heads` | The same | The version's header |
| `sys/subjects` | Subject, NUL, attribute, NUL, the claim's number | Empty |

Until version 4 these were `sys/claims`, `sys/headers` and `sys/bysubject`, with ids such as
`k12` as text. Opening such a database moves them in one transaction.

A primary key of several fields is their values one after the other: an `INT` in the short form,
and others as text followed by a zero byte. So byte order is the order of the fields. Triggers
are kept with the definition of their collection.

Tasks that are not finished are listed in `sys/queue`, whose key is the agent (nothing for
anyone), NUL, 1000 less the priority, NUL, when it is due, NUL, and the task. What happened to
them is in `sys/events`, by task and time. Views are in `sys/views`. The first and last are made
when they are first needed.

The collections of a tenant are named `space`, NUL, the tenant's id, NUL, and then as they
would be outside it. The id is a number in base 36 that is never used again. The tenant itself
is recorded outside, in `sys/meta`.

```
mydb/
  data.aurex                    pages, at offset page id × page size
  wal/0000000000000001.wal      log segments, named by sequence number
  LOCK                          held while the database is open
```

A `compact` folder is left by an interrupted `aurex-cli compact`, and removed when the
database is next opened. A `changes-*.tmp` file holds pages of a large transaction that is
running, and is removed too if it was interrupted. Any other `.tmp` file is a leftover from an interrupted creation and is ignored.

An encrypted database has the same files. Each `data.aurex` and `.wal` file then starts
with 4,096 bytes of its own, and what follows is shifted by that much and encrypted with
AES-256-XTS, in units of 512 bytes numbered from 0:

| Offset | Size | Field |
|---|---|---|
| 0 | 8 | `AUREXENC` |
| 8 | 4 | Version, 1 |
| 12 | 16 | Random file id |
| 28 | 32 | HMAC-SHA-256 with the database key, of `aurex key check` and the file id |

The two AES keys are 64 bytes from HKDF-SHA-256 of the database key, with the file id as
salt and `aurex file` as info: first the one for data, then the one for tweaks. The file's
length is rounded up to 16 bytes, which readers of the log ignore.

## Page

| Offset | Size | Field |
|---|---|---|
| 0 | 4 | Checksum of the page from byte 4 |
| 4 | 1 | Type |
| 5 | 1 | Reserved |
| 6 | 2 | Slot count |
| 8 | 8 | Page id, which detects pages written to the wrong place |
| 16 | 8 | LSN at which the transaction that last changed the page began |
| 24 | 2 | Offset of the lowest cell |
| 26 | 2 | Bytes lost to removed cells |
| 28 | 4 | Slot of the latest insertion, plus one; a hint for splitting that may be out of date |
| 32 | 8 | Link; meaning depends on type |
| 40 | | Body |

| Type | Name | Link | Body |
|---|---|---|---|
| 1 | Meta | | Database header (page 0 only) |
| 2 | Leaf | Next leaf, or 0 | Slots and record cells |
| 3 | Internal | Leftmost child | Slots and child cells |
| 4 | Overflow | Next page, or 0 | Part of a large value |
| 5 | Free | Next free page, or 0 | |

Slots are `u16 offset, u16 length`, in key order from byte 40. Cells fill the page
from the end.

### Cells

| Cell | Layout |
|---|---|
| Record | `u8 0, u16 key length, key, value` |
| Record with a large value | `u8 1, u16 key length, key, u32 value length, u64 first overflow page` |
| Child | `u64 child page, key`: the child holds keys ≥ this key |

A value moves to overflow pages when its cell would exceed a quarter of the page
body less one slot.

### Meta page body

| Offset in page | Size | Field |
|---|---|---|
| 40 | 8 | `AUREXDB\0` |
| 48 | 4 | Format version, 5 |
| 52 | 4 | Page size |
| 56 | 8 | Pages allocated |
| 64 | 8 | First free page, or 0 |
| 72 | 8 | Root of the catalog |

The catalog is a tree from collection name to `u8 1, u64 root page`. A tree's root
page never changes.

## Log segment

| Offset | Size | Field |
|---|---|---|
| 0 | 8 | `AUREXWAL` |
| 8 | 4 | Version |
| 12 | 4 | Page size |
| 16 | 8 | LSN of the first record |
| 24 | 8 | Last transaction committed before this segment |
| 32 | 8 | Sequence number |
| 40 | 4 | Checksum of bytes 0–39 |
| 44 | | Records |

An LSN is a byte position in the log as a whole, not counting segment headers.
Each segment starts where the previous one's last commit ended.

| Record offset | Size | Field |
|---|---|---|
| 0 | 4 | Checksum of the rest of the record |
| 4 | 4 | Payload length |
| 8 | 8 | LSN |
| 16 | 8 | Transaction id, consecutive from 1 |
| 24 | 1 | Kind |
| 25 | | Payload |

| Kind | Payload |
|---|---|
| 1 Image | The whole page |
| 2 Delta | `u64 page id`, then runs of `u16 offset, u16 length, bytes` |
| 3 Commit | Empty |
