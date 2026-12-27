package router

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"

	"github.com/sahil0017/aurex/internal/kv"
)

func TestRelationForms(t *testing.T) {
	for _, e := range []Relation{
		{"a", "b", "r", 1, nil},
		{"a", "b", "r", 0.25, nil},
		{"é", "b c", "r", -1, map[string]string{"x": "1", "": "", "since": "2026"}},
		{"a", "b", "", math.MaxFloat32, map[string]string{"k": "\x00v"}},
		{"a\x00", "b", "r", 1, nil},
	} {
		key := kv.Key(e.Src, e.Dst, e.Relation)
		now, err := e.marshal()
		if err != nil {
			t.Fatal(err)
		}
		before, _ := json.Marshal(e)
		for _, b := range [][]byte{now, before} {
			if got, err := parseRelation(key, b); err != nil || !reflect.DeepEqual(got, e) {
				t.Errorf("%q became %+v, %v", b, got, err)
			}
		}
		for i := 1; i < len(now) && now[0] == relationFormat; i++ { // cut short
			if got, err := parseRelation(key, now[:i]); err == nil && reflect.DeepEqual(got, e) {
				t.Errorf("%q was read as whole", now[:i])
			}
		}
	}
}
