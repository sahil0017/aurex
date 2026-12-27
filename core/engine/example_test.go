package engine_test

import (
	"fmt"
	"log"
	"os"

	"github.com/sahil0017/aurex/core/engine"
)

func Example() {
	dir, err := os.MkdirTemp("", "aurex")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	db, err := engine.Open(dir, engine.Options{})
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	err = db.Update(func(tx *engine.Tx) error {
		users, err := tx.CreateCollection("users")
		if err != nil {
			return err
		}
		return users.Insert([]byte("u1"), []byte("Asha"))
	})
	if err != nil {
		log.Fatal(err)
	}
	err = db.View(func(tx *engine.Tx) error {
		users, err := tx.Collection("users")
		if err != nil {
			return err
		}
		return users.Scan(nil, nil, func(k, v []byte) error {
			_, err := fmt.Printf("%s=%s\n", k, v)
			return err
		})
	})
	if err != nil {
		log.Fatal(err)
	}
	// Output: u1=Asha
}
