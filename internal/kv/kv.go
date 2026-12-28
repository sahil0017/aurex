// Package kv stores values, as JSON or in a binary form of their own, under composite string keys in system
// collections.
package kv

import (
	"bytes"
	"cmp"
	"encoding"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sahil0017/aurex/core/engine"
)

// System collections. Record collections use the "rec/" prefix instead.
const (
	Meta       = "sys/meta"
	Claims     = "sys/versions"   // StoreKey -> version of a claim
	Headers    = "sys/heads"      // StoreKey -> binary summary of the version
	Origins    = "sys/origins"    // where each claim was first made, which only earlier versions kept
	BySubject  = "sys/subjects"   // subject, attribute, number of the claim; see PutSubject
	Words      = "sys/words"      // word, claim
	Dependents = "sys/dependents" // premise, claim
	ByBranch   = "sys/bybranch"   // branch, claim
	Outcomes   = "sys/outcomes"   // source, claim (confirmed or refuted at some time)
	Branches   = "sys/branches"
	Forks      = "sys/forks" // parent, branch, for each that is open
	Agents     = "sys/agents"
	Tasks      = "sys/tasks"
	Actions    = "sys/actions" // task, name -> what a task did outside
	Events     = "sys/events"  // task, time -> what happened to it
	Queue      = "sys/queue"   // agent, priority, due, task, for each that is not over; see agent.Plan
	Views      = "sys/views"   // name -> query, once there has been one
	Tokens     = "sys/tokens"  // hash of a secret -> the agent it logs in as
	Schemas    = "sys/schemas"
	Edges      = "sys/edges"
	Vectors    = "sys/vectors"    // seq -> embedding of a claim's text
	Unembedded = "sys/unembedded" // claim, branch, seq -> text that waits for an embedding
)

// Collections of earlier versions, whose keys held numbers as text.
const (
	OldClaims    = "sys/claims"    // VersionKey -> version
	OldHeaders   = "sys/headers"   // VersionKey -> summary
	OldBySubject = "sys/bysubject" // subject, attribute, claim
)

var system = []string{Meta, Claims, Headers, BySubject, Words, Dependents, ByBranch, Outcomes, Branches, Forks, Agents, Tasks, Actions, Events, Tokens, Schemas, Edges, Vectors, Unembedded}

// Init creates any missing system collections.
func Init(tx *engine.Tx) error {
	for _, n := range system {
		if _, err := tx.CreateCollection(n); err != nil && !errors.Is(err, engine.ErrCollectionExists) {
			return err
		}
	}
	return nil
}

// Ready reports whether every system collection is there.
func Ready(tx *engine.Tx) (bool, error) {
	for _, n := range system {
		if _, err := tx.Collection(n); errors.Is(err, engine.ErrNoCollection) {
			return false, nil
		} else if err != nil {
			return false, err
		}
	}
	return true, nil
}

// Key joins parts, which must not contain NUL. The AQL lexer guarantees that.
func Key(parts ...string) string { return strings.Join(parts, "\x00") }

// Seq formats a sequence number so that keys sort numerically.
func Seq(n uint64) string {
	const hex = "0123456789abcdef"
	var b [16]byte
	for i := range b {
		b[i] = hex[n>>(60-4*i)&15]
	}
	return string(b[:])
}

func ParseSeq(s string) (uint64, error) { return strconv.ParseUint(s, 16, 64) }

// ClaimKey starts the keys of a claim's versions, and of no other's. Claims are in order of
// their numbers, so new ones go after all others, which is quick and leaves no page half full.
func ClaimKey(id string) string {
	if n, ok := ClaimNumber(id); ok {
		return string(engine.AppendNumber(nil, n))
	}
	return id + "\x00" // never made, but may be asked for
}

// StoreKey is the key of a claim's version, and of its header. The first version of a claim
// made on main mostly has the claim's number, and then its key is only that. Versions of a
// claim are not in order of age.
func StoreKey(id, branch string, seq uint64) string {
	n, ok := ClaimNumber(id)
	if branch == mainBranch {
		if ok && n == seq {
			return ClaimKey(id)
		}
		branch = ""
	}
	return ClaimKey(id) + branch + "\x00" + strconv.FormatUint(seq, 36)
}

const mainBranch = "main"

// ParseStoreKey reverses StoreKey.
func ParseStoreKey(k []byte) (id, branch string, seq uint64, err error) {
	n, rest, ok := engine.CutNumber(k)
	if ok {
		id = ClaimID(n)
		if len(rest) == 0 {
			return id, mainBranch, n, nil
		}
	} else {
		var name []byte
		name, rest, _ = bytes.Cut(k, []byte{0})
		id = string(name)
	}
	name, last, ok := bytes.Cut(rest, []byte{0})
	if ok {
		seq, err = strconv.ParseUint(string(last), 36, 64)
	}
	if !ok || err != nil {
		return "", "", 0, fmt.Errorf("%w: key of a claim", engine.ErrCorrupt)
	}
	if branch = string(name); branch == "" {
		branch = mainBranch
	}
	return id, branch, seq, nil
}

// SubjectKey is the key that lists a claim under its subject and attribute.
func SubjectKey(subject, attribute, id string) string { return Key(subject, attribute, ClaimKey(id)) }

// PutSubject lists a claim under its subject and attribute. It does not wait, because every
// statement reads what is known about its subject.
func PutSubject(tx *engine.Tx, subject, attribute, id string) error {
	return PutBytes(tx, BySubject, SubjectKey(subject, attribute, id), nil)
}

// Subject returns the claims about a subject, and an attribute unless that is empty.
func Subject(tx *engine.Tx, subject, attribute string) ([]string, error) {
	prefix := Key(subject, "")
	if attribute != "" {
		prefix = Key(subject, attribute, "")
	}
	var out []string
	err := ScanKeys(tx, BySubject, prefix, func(k, _ []byte) error {
		k = k[len(prefix):]
		if attribute == "" {
			k = k[bytes.IndexByte(k, 0)+1:]
		}
		if n, _, ok := engine.CutNumber(k); ok {
			out = append(out, ClaimID(n))
		} else {
			out = append(out, string(bytes.TrimSuffix(k, []byte{0})))
		}
		return nil
	})
	return out, err
}

// VersionKey is the key of a claim's version where it waits for an embedding, and was that
// of the version itself.
func VersionKey(id, branch string, seq uint64) string {
	return Key(id, branch, strconv.FormatUint(seq, 36))
}

// VersionSeq reads the last part of a VersionKey, or of one written by an earlier
// version with Seq. Those are 16 long, and the others at most 13.
func VersionSeq(s string) (uint64, error) {
	if len(s) == 16 {
		return strconv.ParseUint(s, 16, 64)
	}
	return strconv.ParseUint(s, 36, 64)
}

// parse reads a value. Types that have a binary form are stored in it, but may have
// been stored as JSON by an earlier version. A binary form never starts with "{".
func parse[T any](coll string, b []byte) (v T, err error) {
	if u, ok := any(&v).(encoding.BinaryUnmarshaler); ok && len(b) > 0 && b[0] != '{' {
		err = u.UnmarshalBinary(b)
	} else {
		err = json.Unmarshal(b, &v)
	}
	if err != nil {
		err = fmt.Errorf("%w: %s: %v", engine.ErrCorrupt, coll, err)
	}
	return v, err
}

func look(tx *engine.Tx, coll, key string) ([]byte, bool, error) {
	c, err := tx.Collection(coll)
	if err != nil {
		return nil, false, err
	}
	b, err := c.Look([]byte(key))
	if errors.Is(err, engine.ErrNotFound) {
		return nil, false, nil
	}
	return b, err == nil, err
}

func Get[T any](tx *engine.Tx, coll, key string) (v T, ok bool, err error) {
	b, ok, err := look(tx, coll, key)
	if !ok {
		return v, false, err
	}
	v, err = parse[T](coll, b)
	return v, err == nil, err
}

// Cache remembers parsed values by their stored bytes, for small collections that
// every statement reads. The bytes are still read in each transaction, so a cached
// value can never be out of date.
type Cache[T any] struct {
	mu    sync.Mutex
	known atomic.Pointer[map[string]*T]
}

// Get returns a value that is shared, so it must not be modified, or nil if there
// is none.
func (c *Cache[T]) Get(tx *engine.Tx, coll, key string, parse func([]byte) (*T, error)) (*T, error) {
	b, ok, err := look(tx, coll, key)
	if !ok {
		return nil, err
	}
	if known := c.known.Load(); known != nil {
		if v := (*known)[string(b)]; v != nil {
			return v, nil
		}
	}
	v, err := parse(b)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", engine.ErrCorrupt, coll, err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	next := map[string]*T{string(b): v}
	if known := c.known.Load(); known != nil && len(*known) < 1000 {
		maps.Copy(next, *known)
	}
	c.known.Store(&next)
	return v, nil
}

func Put(tx *engine.Tx, coll, key string, v any) error {
	var b []byte
	var err error
	if m, ok := v.(encoding.BinaryMarshaler); ok {
		b, err = m.MarshalBinary()
	} else {
		b, err = json.Marshal(v)
	}
	if err != nil {
		return err
	}
	return PutBytes(tx, coll, key, b)
}

// List stores a key that matters only for being there. The value used to be "true".
func List(tx *engine.Tx, coll, key string) error { return PutLater(tx, coll, key, nil) }

// Add lists a claim under a name, which must end in NUL, in a collection where many
// claims share one: as part of a list of numbers, which is what claim ids are.
func Add(tx *engine.Tx, coll, name, id string) error {
	n, ok := ClaimNumber(id)
	if !ok {
		return List(tx, coll, name+id)
	}
	c, err := tx.Collection(coll)
	if err != nil {
		return err
	}
	return c.AddLater([]byte(name), n)
}

// Added returns the claims listed under a name by Add, or singly by an earlier
// version. They may be out of order and repeated.
func Added(tx *engine.Tx, coll, name string) ([]string, error) {
	var out []string
	var ns []uint64
	err := ScanKeys(tx, coll, name, func(k, b []byte) (err error) {
		if k = k[len(name):]; !engine.IsBlock(k) {
			out = append(out, string(k))
			return nil
		}
		ns, err = engine.AppendBlock(ns[:0], k, b)
		for _, n := range ns {
			out = append(out, ClaimID(n))
		}
		return err
	})
	return out, err
}

// ClaimID names the claim made at a sequence number.
func ClaimID(n uint64) string { return "k" + strconv.FormatUint(n, 10) }

// CompareClaims puts claim ids in the order of their numbers, which is that of ClaimKey.
func CompareClaims(a, b string) int {
	return cmp.Or(cmp.Compare(len(a), len(b)), strings.Compare(a, b))
}

// ClaimNumber reverses ClaimID. It reports false for anything ClaimID never gives.
func ClaimNumber(id string) (uint64, bool) {
	if len(id) < 2 || id[0] != 'k' || id[1] == '0' && len(id) > 2 || id[1] < '0' || id[1] > '9' {
		return 0, false
	}
	n, err := strconv.ParseUint(id[1:], 10, 64)
	return n, err == nil
}

// PutBytes stores a value as it is.
func PutBytes(tx *engine.Tx, coll, key string, b []byte) error {
	c, err := tx.Collection(coll)
	if err != nil {
		return err
	}
	return c.Put([]byte(key), b)
}

// Delete removes a key that is there.
func Delete(tx *engine.Tx, coll, key string) error {
	c, err := tx.Collection(coll)
	if err != nil {
		return err
	}
	return c.Delete([]byte(key))
}

// PutLater is PutBytes for entries that the transaction is unlikely to read back.
func PutLater(tx *engine.Tx, coll, key string, b []byte) error {
	c, err := tx.Collection(coll)
	if err != nil {
		return err
	}
	return c.PutLater([]byte(key), b)
}

// Scan visits the entries whose key starts with prefix, in key order. fn must not
// change the collection.
func Scan[T any](tx *engine.Tx, coll, prefix string, fn func(key string, v T) error) error {
	return ScanBytes(tx, coll, prefix, func(k string, b []byte) error {
		v, err := parse[T](coll, b)
		if err != nil {
			return err
		}
		return fn(k, v)
	})
}

// ScanBytes is Scan without parsing. fn must not keep b.
func ScanBytes(tx *engine.Tx, coll, prefix string, fn func(key string, b []byte) error) error {
	return ScanKeys(tx, coll, prefix, func(k, b []byte) error { return fn(string(k), b) })
}

// ScanKeys is ScanBytes for callers that need only part of the key. fn must keep
// neither.
func ScanKeys(tx *engine.Tx, coll, prefix string, fn func(k, b []byte) error) error {
	c, err := tx.Collection(coll)
	if err != nil {
		return err
	}
	start := []byte(prefix)
	return c.Each(start, nil, func(k, b []byte) error {
		if !bytes.HasPrefix(k, start) {
			return engine.ErrStop
		}
		return fn(k, b)
	})
}

// Last returns the final component of a key.
func Last(key string) string { return key[strings.LastIndexByte(key, 0)+1:] }

// Stamp orders every change. Both parts never go backwards.
type Stamp struct {
	Seq uint64
	At  time.Time
}

func (s Stamp) MarshalBinary() ([]byte, error) {
	b := binary.AppendUvarint([]byte{1}, s.Seq)
	b = binary.AppendVarint(b, s.At.Unix())
	return binary.AppendUvarint(b, uint64(s.At.Nanosecond())), nil
}

func (s *Stamp) UnmarshalBinary(b []byte) error {
	bad := errors.New("malformed stamp")
	if b[0] != 1 {
		return bad
	}
	seq, n := binary.Uvarint(b[1:])
	if n <= 0 {
		return bad
	}
	b = b[1+n:]
	sec, n := binary.Varint(b)
	if n <= 0 {
		return bad
	}
	nsec, m := binary.Uvarint(b[n:])
	if m <= 0 || n+m != len(b) {
		return bad
	}
	*s = Stamp{seq, time.Unix(sec, int64(nsec)).UTC()}
	return nil
}

// Next allocates a stamp. A clock that moves backwards is held still.
func Next(tx *engine.Tx, now time.Time) (Stamp, error) {
	const key = "stamp"
	s, ok := tx.Memo[key].(Stamp) // from earlier in this transaction
	if !ok {
		var err error
		if s, _, err = Get[Stamp](tx, Meta, key); err != nil {
			return s, err
		}
	}
	if n, ok := tx.Numbers.(*Numbers); ok {
		s.Seq = n.after(s.Seq)
	} else {
		s.Seq++
	}
	if now = now.UTC(); now.After(s.At) {
		s.At = now
	}
	if tx.Memo == nil {
		tx.Memo = map[string]any{}
	}
	tx.Memo[key] = s
	b, err := s.MarshalBinary()
	if err != nil {
		return s, err
	}
	return s, PutLater(tx, Meta, key, b)
}
