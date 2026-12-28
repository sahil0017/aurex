package engine

import "errors"

// A database can hold spaces: sets of collections apart from its own, with names that mean
// nothing outside. They share its files, its log and its memory, and a transaction belongs
// to one of them. A space exists while it has collections.

const spacePrefix = "space\x00"

func spaceName(name string) string {
	if name == "" {
		return ""
	}
	return spacePrefix + name + "\x00"
}

// Space returns the database as seen from a space, or from outside any if name is empty.
// Closing it closes the whole database. The name must not contain NUL.
func (db *DB) Space(name string) *DB { return &DB{db.store, spaceName(name)} }

// Within runs fn with the transaction moved to a space, or out of any if name is empty.
// Collections opened before belong to where they were opened.
func (tx *Tx) Within(name string, fn func() error) error {
	space, open, memo, numbers := tx.space, tx.open, tx.Memo, tx.Numbers
	tx.space, tx.open, tx.Memo, tx.Numbers = spaceName(name), nil, nil, nil
	defer func() { tx.space, tx.open, tx.Memo, tx.Numbers = space, open, memo, numbers }()
	return fn()
}

// DropSpace drops all collections of a space.
func (tx *Tx) DropSpace(name string) error {
	if name == "" {
		return errors.New("a space must have a name")
	}
	return tx.Within(name, func() error {
		all, err := tx.Collections()
		for _, n := range all {
			if err == nil {
				err = tx.DropCollection(n)
			}
		}
		return err
	})
}
