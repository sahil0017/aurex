package aurex

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sahil0017/aurex/cognitive"
	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
	"github.com/sahil0017/aurex/internal/model"
)

// fakeModel stands in for Ollama. Its embeddings say which topics a text is about.
type fakeModel struct {
	*httptest.Server
	mu      sync.Mutex
	down    bool
	hold    chan struct{} // if set, answers wait for it
	seen    []string
	refuse  string // texts containing this are refused
	numbers int
}

var topics = [][]string{{"money", "pay", "invoice", "refund"}, {"weather", "rain", "sun"}, {"dog", "cat", "pet"}, {"server", "crash", "outage"}}

func newFakeModel(t testing.TB) *fakeModel {
	f := &fakeModel{numbers: len(topics) + 1}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Model string
			Input []string
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		f.mu.Lock()
		down, hold, refuse := f.down, f.hold, f.refuse
		f.seen = append(f.seen, q.Input...)
		f.mu.Unlock()
		if hold != nil {
			<-hold
		}
		fail := func(code int, text string) {
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": text})
		}
		switch {
		case down:
			fail(503, "too busy")
			return
		case q.Model == "missing":
			fail(404, "no such model")
			return
		case refuse != "" && strings.Contains(strings.Join(q.Input, " "), refuse):
			fail(400, "bad input")
			return
		}
		var out [][]float32
		for _, text := range q.Input {
			v := make([]float32, f.numbers)
			v[len(v)-1] = 0.1
			for i, words := range topics {
				for _, w := range words {
					v[i] += float32(strings.Count(strings.ToLower(text), w))
				}
			}
			out = append(out, v)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"embeddings": out})
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeModel) set(fn func()) { f.mu.Lock(); defer f.mu.Unlock(); fn() }

func waiting(t testing.TB, db *DB) (n int) {
	t.Helper()
	if err := db.eng.View(func(tx *engine.Tx) (err error) { n, err = cognitive.CountUnembedded(tx); return err }); err != nil {
		t.Fatal(err)
	}
	return n
}

func settle(t testing.TB, db *DB) {
	t.Helper()
	for range 500 {
		if waiting(t, db) == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("claims still wait for embeddings")
}

func TestSearchByMeaningFromText(t *testing.T) {
	f := newFakeModel(t)
	e := setup(t)
	defer e.db.Close()
	e.fails(`RECALL * NEAR "x"`, "needs a model")
	e.has(`INSPECT MODEL`, "no model")
	e.has(`REMEMBER billing.issue = "customers want a refund"; REMEMBER office.pet = "a dog called Rex"`) // k1 k2
	e.fails(`EMBED WITH "missing" AT "`+f.URL+`"`, "no such model", "ollama pull missing")
	e.fails(`EMBED WITH "m" AT "ftp://x"`, "not an address")
	e.fails(`EMBED WITH ""`, "expected a model's name")
	e.has(`EMBED WITH "m" AT "`+f.URL+`/"`, "m at "+f.URL, "2 texts waiting")
	settle(t, e.db)
	e.has(`RECALL * NEAR "how do we pay" LIMIT 1`, "refund")
	e.has(`REMEMBER ops.note = "the server had an outage"; RECALL * NEAR "what did crash?" LIMIT 1`, "outage", "!no embedding") // found at once
	e.has(`REVISE k1 TO "rain every day"; RECALL * NEAR "sun" LIMIT 1`, "rain", "!EMBED k1")
	e.has(`EXPLAIN ANALYZE RECALL * NEAR "sun" LIMIT 1`, "compare embeddings")
	e.has(`INSPECT MODEL`, "m "+f.URL+" 0")
	e.fails(`BEGIN; RECALL * NEAR "sun"`, "inside BEGIN")
	e.has(`BEGIN; REMEMBER a.b = "a cat"; COMMIT`)
	settle(t, e.db)
	e.has(`RECALL * NEAR "pet" LIMIT 2`, "cat", "Rex")
	// Another branch, and one's own embedding.
	e.has(`BRANCH x; REMEMBER x.y = "an invoice"; MERGE x; RECALL * NEAR "money" LIMIT 1; INSPECT DATABASE`, "invoice", "intact")
	e.has(`REMEMBER own.one = "nothing" EMBEDDING [0, 0, 0, 9, 0]; RECALL * NEAR "server" LIMIT 1`, "nothing")

	e.fails(`EMBED WITH "other" AT "`+f.URL+`"`, "embeddings from m", "EMBED AGAIN")
	f.set(func() { f.numbers++ })
	e.has(`EMBED AGAIN WITH "other" AT "` + f.URL + `"`)
	settle(t, e.db)
	e.has(`RECALL * NEAR "pay money" LIMIT 1`, "invoice")
	e.has(`EMBED WITH NONE; REMEMBER z.z = "sun"; INSPECT MODEL`, "no model")
	if n := waiting(t, e.db); n != 0 {
		t.Error(n, "wait without a model")
	}
	e.has(`REGISTER AGENT bot`)
	fails(t, e.session("bot", true), `EMBED WITH "m" AT "http://10.0.0.1"`, "cannot choose the model")
}

func TestModelThatFails(t *testing.T) {
	f := newFakeModel(t)
	e := setup(t)
	defer e.db.Close()
	e.has(`EMBED WITH "m" AT "` + f.URL + `"`)
	f.set(func() { f.down = true })
	e.has(`REMEMBER a.b = "a dog"`)
	for range 200 {
		if strings.Contains(do(t, e.s, "INSPECT MODEL"), "too busy") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.has(`INSPECT MODEL`, " 1 ", "too busy")
	e.fails(`RECALL * NEAR "cat"`, "too busy")
	f.set(func() { f.down = false })
	settle(t, e.db) // by itself
	e.has(`RECALL * NEAR "cat"`, "a dog")

	// A text the model refuses does not hold up the others.
	f.set(func() { f.refuse = "poison" })
	e.has(`BEGIN; REMEMBER a.p = "poison"; REMEMBER a.q = "rain"; COMMIT`)
	settle(t, e.db)
	e.has(`RECALL * NEAR "weather" LIMIT 1`, "rain", "1 claim could not be compared")

	// Nobody waits for a slow model but those who ask it.
	hold := make(chan struct{})
	f.set(func() { f.hold = hold })
	start := time.Now()
	e.has(`REMEMBER s.t = "sun"; REMEMBER s.u = "sun"; RECALL s`, "sun")
	other := e.session("user", false)
	do(t, other, `REMEMBER s.v = "sun"`)
	if took := time.Since(start); took > time.Second {
		t.Error("writers waited for the model:", took)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := e.s.ExecContext(ctx, `RECALL * NEAR "something new"`); err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Error("a search that was cancelled gave", err)
	}
	close(hold)
	f.set(func() { f.hold = nil })
	settle(t, e.db)
}

// Whatever is cut off, every text ends up with the embedding of what it says.
func TestEmbeddingsSurviveCrashes(t *testing.T) {
	f := newFakeModel(t)
	words := slices.Concat(topics...)
	for seed := range int64(12) {
		rng := rand.New(rand.NewSource(seed))
		fs := vfs.NewMem()
		o := Options{Engine: engine.Options{FS: fs}}
		for round := range 4 {
			db, err := Open("/db", o)
			if err != nil {
				t.Fatal(err)
			}
			s, err := db.Session("user", false)
			if err != nil {
				t.Fatal(err)
			}
			if round == 0 {
				do(t, s, `EMBED WITH "m" AT "`+f.URL+`"`)
			}
			fs.CrashAt(5 + rng.Intn(60))
			for i := range 25 {
				if _, err := s.Exec(fmt.Sprintf(`REMEMBER s%d.x%d = "%s"`, i, round, words[rng.Intn(len(words))])); err != nil {
					break
				}
				_, _ = s.Exec(fmt.Sprintf(`REVISE k%d TO "%s"`, 1+rng.Intn(40), words[rng.Intn(len(words))]))
			}
			s.Close()
			db.Close()
			fs = fs.AfterCrash(rng)
			o.Engine.FS = fs
		}
		db, err := Open("/db", o)
		if err != nil {
			t.Fatal(err)
		}
		settle(t, db)
		s, _ := db.Session("user", false)
		do(t, s, "INSPECT DATABASE")
		for i, topic := range topics {
			out, err := s.Exec(`RECALL * NEAR "` + topic[0] + `" LIMIT 1000`)
			if err != nil {
				t.Fatal(err)
			}
			got := text(out)
			if strings.Contains(got, "could not be compared") {
				t.Fatalf("seed %d: a claim has no embedding\n%s", seed, got)
			}
			// All of the topic come before all others.
			ended := false
			for line := range strings.Lines(got) {
				if !strings.HasPrefix(line, "k") {
					continue
				}
				about := slices.ContainsFunc(topics[i], func(w string) bool { return strings.Contains(line, w) })
				if about && ended {
					t.Fatalf("seed %d: ranked by an old text\n%s", seed, got)
				}
				ended = ended || !about
			}
		}
		s.Close()
		db.Close()
	}
}

func TestModelPrompts(t *testing.T) {
	f := newFakeModel(t)
	m := model.Model{Name: "library/nomic-embed-text:v1.5", At: f.URL}
	for _, query := range []bool{false, true} {
		if _, err := m.Embed(t.Context(), query, strings.Repeat("é", 9000)); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.HasPrefix(f.seen[0], "search_document: é") || !strings.HasPrefix(f.seen[1], "search_query: é") || len(f.seen[0]) > 8100 {
		t.Error(f.seen[0][:30], f.seen[1][:30], len(f.seen[0]))
	}
}
