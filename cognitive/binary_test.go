package cognitive

import (
	"encoding/json"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sahil0017/aurex/query/aql"
)

// The binary form keeps everything the JSON form did.
func TestVersionStoredForm(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	text := func() string {
		return []string{"", "a", "main", "é \"quoted\"", strings.Repeat("long ", 60)}[r.Intn(5)]
	}
	when := func() time.Time {
		return []time.Time{{}, time.Date(1900, 1, 1, 0, 0, 0, 1, time.UTC), time.Date(2026, 12, 27, 1, 2, 3, 999999999, time.UTC)}[r.Intn(3)]
	}
	value := func() aql.Value {
		return aql.Value{V: []any{nil, int64(-5), int64(1) << 62, 2.0, -0.25, true, false, text()}[r.Intn(8)]}
	}
	for range 5000 {
		v := &Version{ID: text(), Branch: text(), Seq: r.Uint64(), Rev: r.Uint64(), Text: uint64(r.Intn(2)), At: when(), Op: text(), Agent: text(),
			Subject: text(), Attribute: text(), Many: r.Intn(2) == 0, Value: value(), Kind: text(), Conf: r.Float64(), Source: text(),
			Note: text(), Reason: text(), Invalid: r.Intn(2) == 0, Outcome: text()}
		if r.Intn(2) == 0 {
			a := when()
			v.From = &a
		}
		if r.Intn(2) == 0 {
			a := when()
			v.Until = &a
		}
		for range r.Intn(3) {
			v.Evidence = append(v.Evidence, text())
			v.Premises = append(v.Premises, Premise{text(), r.Uint64()})
		}
		for range r.Intn(3) {
			v.Records = append(v.Records, RecordPremise{text(), value(), text()})
		}
		b, err := v.MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}
		var got, old Version
		if err := got.UnmarshalBinary(b); err != nil {
			t.Fatal(err)
		}
		j, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(j, &old); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, old) {
			t.Fatalf("binary gives\n%+v\nand JSON\n%+v", got, old)
		}
		for range 5 { // damage must not cause a panic, or a huge allocation
			bad := append([]byte(nil), b...)
			if r.Intn(2) == 0 {
				bad = bad[:r.Intn(len(bad))]
				if got.UnmarshalBinary(bad) == nil {
					t.Fatal("a shortened claim was accepted")
				}
			} else {
				bad[r.Intn(len(bad))] ^= 1 << r.Intn(8)
				_ = got.UnmarshalBinary(bad)
			}
		}
	}
}
