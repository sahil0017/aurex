package agent

import (
	"fmt"
	"time"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/query/aql"
)

// Shard is another database that can hold tenants of this one.
type Shard struct {
	Name    string
	Address string // made there with CREATE TOKEN TO HOST TENANTS, so it holds a secret
	At      time.Time
}

func shardKey(name string) string { return kv.Key("shard", name) }

func GetShard(tx *engine.Tx, name string) (Shard, error) {
	s, ok, err := kv.Get[Shard](tx, kv.Meta, shardKey(name))
	if err == nil && !ok {
		err = fmt.Errorf("shard %s does not exist", aql.Name(name))
	}
	return s, err
}

func Shards(tx *engine.Tx) (out []Shard, err error) {
	err = kv.Scan(tx, kv.Meta, shardKey(""), func(_ string, s Shard) error { out = append(out, s); return nil })
	return out, err
}

// PutShard adds a shard, or changes where it is.
func PutShard(tx *engine.Tx, s Shard) error { return kv.Put(tx, kv.Meta, shardKey(s.Name), s) }

// DropShard forgets a shard that has no tenants of this database.
func DropShard(tx *engine.Tx, name string) error {
	if _, err := GetShard(tx, name); err != nil {
		return err
	}
	ts, err := Tenants(tx)
	if err != nil {
		return err
	}
	for _, t := range ts {
		if t.Shard == name {
			return fmt.Errorf("tenant %s is on shard %s, and could no longer be found", aql.Name(t.Name), aql.Name(name))
		}
	}
	c, err := tx.Collection(kv.Meta)
	if err != nil {
		return err
	}
	return c.Delete([]byte(shardKey(name)))
}
