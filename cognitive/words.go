package cognitive

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/internal/kv"
)

// The word index lists, for each word, the claims that have contained it in any
// version on any branch. Like the subject index it is never trimmed, so it also
// serves branches and past times; readers check the version they can see.

// maxWord is the longest prefix of a word that is indexed, in bytes. Keys are
// limited in size, and evidence can hold things like encoded data.
const maxWord = 64

func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

func distinct(s string) []string {
	w := words(s)
	slices.Sort(w)
	return slices.Compact(w)
}

// searchable is the text that MATCHING looks at.
func (v *Version) searchable() string {
	return strings.Join(append([]string{v.Subject, v.Attribute, v.Value.String(), v.Note}, v.Evidence...), " ")
}

func wordKey(w string) string {
	if len(w) > maxWord {
		n := maxWord
		for !utf8.RuneStart(w[n]) {
			n--
		}
		w = w[:n]
	}
	return w + "\x00"
}

// indexWords lists the claim under each word of its text. Repeated words do no harm.
func indexWords(tx *engine.Tx, v *Version) error {
	n, numbered := kv.ClaimNumber(v.ID)
	c, err := tx.Collection(kv.Words)
	if err != nil {
		return err
	}
	var buf [maxWord + 1]byte
	index := func(text string) error {
		if !numbered || !plain(text) {
			for _, w := range distinct(text) {
				if err := kv.Add(tx, kv.Words, wordKey(w), v.ID); err != nil {
					return err
				}
			}
			return nil
		}
		// The same, without a string for each word.
		word := buf[:0]
		for i := range len(text) + 1 {
			if i < len(text) {
				if b := text[i]; b >= 'a' && b <= 'z' || b >= '0' && b <= '9' {
					word = append(word[:min(len(word), maxWord)], b)
					continue
				} else if b >= 'A' && b <= 'Z' {
					word = append(word[:min(len(word), maxWord)], b+'a'-'A')
					continue
				}
			}
			if len(word) > 0 {
				if err := c.AddLater(append(word[:min(len(word), maxWord)], 0), n); err != nil {
					return err
				}
				word = buf[:0]
			}
		}
		return nil
	}
	// These are the parts of searchable.
	for _, text := range []string{v.Subject, v.Attribute, v.Value.String(), v.Note} {
		if err := index(text); err != nil {
			return err
		}
	}
	for _, text := range v.Evidence {
		if err := index(text); err != nil {
			return err
		}
	}
	return nil
}

// plain reports whether a text is ASCII.
func plain(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// initWords indexes the claims of a database made before the index existed.
func initWords(tx *engine.Tx) error {
	const flag = "words indexed"
	if _, ok, err := kv.Get[bool](tx, kv.Meta, flag); err != nil || ok {
		return err
	}
	err := kv.Scan(tx, kv.Claims, "", func(_ string, v Version) error { return indexWords(tx, &v) })
	if err != nil {
		return err
	}
	return kv.Put(tx, kv.Meta, flag, true)
}

// containing returns the ids of claims that may contain any word of the query,
// in the same order as all.
func (v *View) containing(query string) ([]string, error) {
	var out []string
	for _, w := range distinct(query) {
		ids, err := kv.Added(v.tx, kv.Words, wordKey(w))
		if err != nil {
			return nil, err
		}
		out = append(out, ids...)
	}
	slices.SortFunc(out, kv.CompareClaims)
	return slices.Compact(out), nil
}
