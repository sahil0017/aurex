package cognitive

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
)

func sample() *Version {
	f := time.Date(2020, 1, 2, 3, 4, 5, 6, time.UTC)
	return &Version{ID: "k7", Branch: "b1", Seq: 300, Rev: 200, Text: 100, At: f.AddDate(5, 0, 0), Op: "revise", Agent: "bot", Subject: "acme", Attribute: "size", Many: true,
		Value: aql.Value{V: "large"}, Kind: Fact, Conf: 0.9, Source: "agent:bot", Evidence: []string{"page 1", "page 2"}, From: &f, Premises: []Premise{{"k3", 3}},
		Records: []RecordPremise{{"customers", aql.Value{V: int64(1)}, "abc"}}, Note: "n", Reason: "r", Outcome: "confirmed"}
}

// These were written by the version of AUREX before the present formats.
const (
	version1 = "\x01\x05\xac\x02\xc8\x01dʈ\xb0\xf7\f\x06\xca\xf6\xea\xe0\v\x06\xcd\xcc\xcc\xcc\xcc\xcc\xec?\x05\x05large\x02k7\x02b1\x06revise\x03bot\x04acme\x04size\x04fact\tagent:bot\x01n\x01r\tconfirmed\x02\x06page 1\x06page 2\x01\x02k3\x03\x01\tcustomers\x01\x02\x03abc"
	header2  = "\x02\x0e\x00\x01\xcd\xcc\xcc\xcc\xcc\xcc\xec?\xc8\x01\x1adʈ\xb0\xf7\f\x06\xca\xf6\xea\xe0\v\x06agent:bot"
)

func TestEarlierFormats(t *testing.T) {
	want := sample()
	var got Version
	if err := got.UnmarshalBinary([]byte(version1)); err != nil || !reflect.DeepEqual(&got, want) {
		t.Fatalf("%v: %+v", err, got)
	}
	b, err := want.header()
	if err != nil {
		t.Fatal(err)
	}
	now, err := parseHeader(b)
	if err != nil {
		t.Fatal(err)
	}
	old, err := parseHeader([]byte(header2))
	if err != nil || !reflect.DeepEqual(old, now) {
		t.Fatalf("%v: %+v, now %+v", err, old, now)
	}
	if now.rev != 200 || now.text != 100 || now.source != "agent:bot" || now.conf != 0.9 {
		t.Fatalf("%+v", now)
	}
}

func TestShare(t *testing.T) {
	for _, x := range []float64{0, 1, 0.8, 0.95, 0.001, 0.999, 0.1234, 0.12300000001, math.Copysign(0, -1), -1, 2, 1e-9, math.Nextafter(0.8, 1)} {
		b := appendShare(nil, x)
		r := &reader{b: b}
		if got := r.share(); math.Float64bits(got) != math.Float64bits(x) || r.bad || len(r.b) != 0 {
			t.Fatalf("%v became %v", x, got)
		}
	}
}

func TestClaimNumber(t *testing.T) {
	for id, ok := range map[string]bool{"k1": true, "k0": true, "k18446744073709551615": true, "k18446744073709551616": false,
		"k01": false, "k": false, "": false, "x1": false, "k-1": false, "k+1": false, "k1a": false} {
		n, got := kv.ClaimNumber(id)
		if got != ok || ok && kv.ClaimID(n) != id {
			t.Fatalf("%q: %d %v", id, n, got)
		}
	}
}

// ageStore rewrites what is stored about claims as earlier versions stored it.
func ageStore(tx *engine.Tx) error {
	type entry struct {
		coll, key string
		val       []byte
	}
	var add []entry
	drop := map[string][]string{}
	for _, coll := range []string{kv.Claims, kv.Headers, kv.Words, kv.ByBranch, kv.BySubject} {
		if err := kv.ScanBytes(tx, coll, "", func(k string, b []byte) error {
			drop[coll] = append(drop[coll], k)
			b = slices.Clone(b)
			if coll == kv.Claims || coll == kv.Headers {
				id, branch, seq, err := kv.ParseStoreKey([]byte(k))
				if err != nil {
					return err
				}
				old := kv.OldHeaders
				if coll == kv.Claims {
					old = kv.OldClaims
				}
				if coll == kv.Claims {
					var v Version
					if err := v.UnmarshalBinary(b); err != nil {
						return err
					}
					if b, err = json.Marshal(v); err != nil {
						return err
					}
				}
				add = append(add, entry{old, kv.Key(id, branch, kv.Seq(seq)), b})
				return nil
			}
			if coll == kv.BySubject {
				p := strings.SplitN(k, "\x00", 3)
				n, _, _ := engine.CutNumber([]byte(p[2]))
				add = append(add, entry{kv.OldBySubject, kv.Key(p[0], p[1], kv.ClaimID(n)), []byte("true")})
				return nil
			}
			name := k[:strings.IndexByte(k, 0)+1]
			ns, err := engine.AppendBlock(nil, []byte(k[len(name):]), b)
			for _, n := range ns {
				add = append(add, entry{coll, name + kv.ClaimID(n), []byte("true")})
			}
			return err
		}); err != nil {
			return err
		}
	}
	for coll, keys := range drop {
		c, err := tx.Collection(coll)
		if err != nil {
			return err
		}
		for _, k := range keys {
			if err := c.Delete([]byte(k)); err != nil {
				return err
			}
		}
	}
	for _, name := range []string{kv.OldClaims, kv.OldHeaders, kv.OldBySubject} {
		if _, err := tx.CreateCollection(name); err != nil {
			return err
		}
	}
	for _, e := range add {
		if err := kv.PutBytes(tx, e.coll, e.key, e.val); err != nil {
			return err
		}
	}
	return nil
}

// A store begun by an earlier version answers like one that was not, before and after
// further changes.
func TestEarlierStore(t *testing.T) {
	var answers [2]string
	for aged := range 2 {
		db, err := engine.Open("/db", engine.Options{FS: vfs.NewMem()})
		if err != nil {
			t.Fatal(err)
		}
		now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		update := func(fn func(tx *engine.Tx) error) {
			t.Helper()
			now = now.Add(time.Second)
			if err := db.Update(fn); err != nil {
				t.Fatal(err)
			}
		}
		on := func(branch string, fn func(w *Writer) (*Assessment, error)) (id string) {
			t.Helper()
			update(func(tx *engine.Tx) error {
				w, err := NewWriter(tx, branch, "user", now)
				if err != nil {
					return err
				}
				a, err := fn(w)
				if err == nil {
					id = a.ID
				}
				return err
			})
			return id
		}
		var out strings.Builder
		var ids []string
		change := func(branch string) {
			var made []string
			for i := range 60 {
				text := fmt.Sprintf("Growth %d Über %s", i%7, strings.Repeat("y", 60+i%8))
				made = append(made, on(branch, func(w *Writer) (*Assessment, error) {
					return w.Remember(aql.Remember{Subject: fmt.Sprintf("s%d", i%9), Attribute: "a", Value: aql.Value{V: text},
						Details: aql.Details{Evidence: []string{"page one", fmt.Sprintf("Chart%d", i%5), strings.Repeat("Z", 60+i%8)}}})
				}))
			}
			value := aql.Value{V: "Other words"}
			for _, id := range []string{made[3], ids0(ids, 5, made)} {
				on(branch, func(w *Writer) (*Assessment, error) { return w.Revise(aql.Revise{ID: id, Value: &value}) })
			}
			on(branch, func(w *Writer) (*Assessment, error) { return w.Confirm(made[8], "") })
			ids = append(ids, made...)
		}
		ask := func() {
			t.Helper()
			if err := db.View(func(tx *engine.Tx) error {
				for _, branch := range []string{Main, "b"} {
					v, err := NewView(tx, branch, now)
					if err != nil {
						return err
					}
					for _, q := range []string{"", "growth", "über chart3", "other", "one", strings.Repeat("z", 61), strings.Repeat("z", 66), strings.Repeat("y", 61), strings.Repeat("y", 66)} {
						r, err := v.Recall(aql.Recall{Matching: q})
						if err != nil {
							return err
						}
						fmt.Fprintln(&out, branch, q)
						for _, c := range r.Claims {
							fmt.Fprintf(&out, "%s %s %s %.4f\n", c.ID, c, c.State, c.Confidence)
						}
					}
					for _, id := range []string{ids[3], ids[5], ids[20]} {
						h, err := v.History(id)
						if err != nil {
							return err
						}
						past, err := v.AsOf(&aql.AsOf{Claim: id})
						if err != nil {
							return err
						}
						all, err := past.Recall(aql.Recall{})
						if err != nil {
							return err
						}
						fmt.Fprintln(&out, id, len(h), len(all.Claims))
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		update(func(tx *engine.Tx) error {
			return errors.Join(kv.Init(tx), Init(tx, now))
		})
		change(Main)
		update(func(tx *engine.Tx) error { return CreateBranch(tx, "b", Main, "user", now) })
		change("b")
		if aged == 1 {
			update(ageStore)
			for range 2 { // the second time there is nothing left to do
				update(func(tx *engine.Tx) error { return errors.Join(kv.Init(tx), Init(tx, now)) })
			}
		}
		ask()
		change(Main)
		change("b")
		ask()
		on(Main, func(w *Writer) (*Assessment, error) { return w.Embed(ids[3], []float32{1, 2}, true) })
		update(func(tx *engine.Tx) error {
			r, err := MergeBranch(tx, "b", "BRANCH", "user", now)
			fmt.Fprintf(&out, "%+v\n", r)
			return err
		})
		answers[aged] = out.String()
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if answers[0] != answers[1] {
		a, b := strings.Split(answers[0], "\n"), strings.Split(answers[1], "\n")
		for i := range min(len(a), len(b)) {
			if a[i] != b[i] {
				t.Fatalf("line %d is\n%s\nfrom a new store and\n%s\nfrom an old one", i, a[i], b[i])
			}
		}
		t.Fatal("one has more answers")
	}
}

// ids0 returns an earlier claim, or one just made if there is none.
func ids0(ids []string, i int, made []string) string {
	if len(ids) > i {
		return ids[i]
	}
	return made[i]
}

// The quick way to index plain text lists exactly the words that distinct finds.
func TestIndexWords(t *testing.T) {
	db, err := engine.Open("/db", engine.Options{FS: vfs.NewMem()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	parts := []string{"Growth", "x", "Q3", "9", " ", "-", "_", ".", "\t", "É", "日本", "\xff", strings.Repeat("Ab1", 21), strings.Repeat("w", 64), strings.Repeat("w", 65)}
	r := rand.New(rand.NewSource(1))
	text := func() string {
		var b strings.Builder
		for range r.Intn(8) {
			b.WriteString(parts[r.Intn(len(parts))])
			if r.Intn(2) == 0 {
				b.WriteByte(' ')
			}
		}
		return b.String()
	}
	if err := db.Update(func(tx *engine.Tx) error {
		if err := kv.Init(tx); err != nil {
			return err
		}
		want := map[string]bool{}
		for i := range 3000 {
			v := &Version{ID: kv.ClaimID(uint64(i + 1)), Subject: text(), Attribute: text(), Value: aql.Value{V: text()}, Note: text(), Evidence: []string{text(), text()}}
			if err := indexWords(tx, v); err != nil {
				return err
			}
			for _, w := range distinct(v.searchable()) {
				want[wordKey(w)+v.ID] = true
			}
		}
		got := map[string]bool{}
		if err := kv.ScanKeys(tx, kv.Words, "", func(k, b []byte) error {
			name := string(k[:bytes.IndexByte(k, 0)+1])
			ns, err := engine.AppendBlock(nil, k[len(name):], b)
			for _, n := range ns {
				got[name+kv.ClaimID(n)] = true
			}
			return err
		}); err != nil {
			return err
		}
		if !maps.Equal(got, want) {
			t.Fatalf("%d entries, want %d", len(got), len(want))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
