package router

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/internal/kv"
)

// A relation is stored under its ends and name, so its value holds only the rest: nothing
// if the weight is 1 and it has no properties, or else a format byte, the weight, and the
// names and values of the properties. It used to be all of it, as JSON.
const relationFormat = 1

func (e Relation) marshal() ([]byte, error) {
	if strings.Contains(e.Src+e.Dst+e.Relation, "\x00") {
		return json.Marshal(e) // its key does not say where the names end
	}
	if e.Weight == 1 && len(e.Props) == 0 {
		return nil, nil
	}
	b := binary.LittleEndian.AppendUint32([]byte{relationFormat}, math.Float32bits(e.Weight))
	for _, k := range slices.Sorted(maps.Keys(e.Props)) {
		for _, s := range []string{k, e.Props[k]} {
			b = append(binary.AppendUvarint(b, uint64(len(s))), s...)
		}
	}
	return b, nil
}

var errRelation = errors.New("malformed relation")

func parseRelation(key string, b []byte) (e Relation, err error) {
	if len(b) > 0 && b[0] == '{' {
		err = json.Unmarshal(b, &e)
		return e, err
	}
	names := strings.Split(key, "\x00")
	if len(names) != 3 {
		return e, errRelation
	}
	e = Relation{Src: names[0], Dst: names[1], Relation: names[2], Weight: 1}
	if len(b) == 0 {
		return e, nil
	}
	if b[0] != relationFormat || len(b) < 5 {
		return e, errRelation
	}
	e.Weight = math.Float32frombits(binary.LittleEndian.Uint32(b[1:]))
	text := func() string {
		n, size := binary.Uvarint(b)
		if size <= 0 || n > uint64(len(b)-size) {
			b, err = nil, errRelation
			return ""
		}
		s := string(b[size:][:n])
		b = b[size+int(n):]
		return s
	}
	for b = b[5:]; len(b) > 0 && err == nil; {
		if e.Props == nil {
			e.Props = map[string]string{}
		}
		k := text()
		e.Props[k] = text()
	}
	return e, err
}

// Relations visits the stored relations from an entity, or all of them if from is empty,
// in key order. fn must not change them.
func Relations(tx *engine.Tx, from string, fn func(Relation) error) error {
	prefix := ""
	if from != "" {
		prefix = kv.Key(from, "")
	}
	return kv.ScanBytes(tx, kv.Edges, prefix, func(k string, b []byte) error {
		e, err := parseRelation(k, b)
		if err != nil {
			return fmt.Errorf("%w: %s: %v", engine.ErrCorrupt, kv.Edges, err)
		}
		return fn(e)
	})
}

// Rewrite stores relations that an earlier version wrote in the present form.
func Rewrite(tx *engine.Tx) error {
	var old []Relation
	err := kv.ScanBytes(tx, kv.Edges, "", func(k string, b []byte) error {
		if len(b) == 0 || b[0] != '{' {
			return nil
		}
		e, err := parseRelation(k, b)
		old = append(old, e)
		return err
	})
	for _, e := range old {
		if err != nil {
			break
		}
		err = put(tx, e)
	}
	return err
}

func put(tx *engine.Tx, e Relation) error {
	b, err := e.marshal()
	if err != nil {
		return err
	}
	return kv.PutBytes(tx, kv.Edges, kv.Key(e.Src, e.Dst, e.Relation), b)
}
