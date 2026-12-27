package epax

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
)

// rowClaim models a traditional row-oriented JSON cognitive claim record.
type rowClaim struct {
	ID         string   `json:"id"`
	Subject    string   `json:"subject"`
	Attribute  string   `json:"attribute"`
	Assertion  string   `json:"assertion"`
	Kind       uint8    `json:"kind"`
	State      uint8    `json:"state"`
	Confidence float32  `json:"confidence"`
	ValidFrom  int64    `json:"valid_from"`
	ValidTo    int64    `json:"valid_to"`
	Evidence   []string `json:"evidence,omitempty"`
	TokenCost  uint16   `json:"token_cost"`
	Note       string   `json:"note"`
}

type benchDataset struct {
	rawRows [][]byte // traditional row-oriented JSON blobs
	pages   []*Page  // Epistemic PAX split-plane pages
	now     int64
}

func buildDataset(n int) *benchDataset {
	rng := rand.New(rand.NewPCG(42, 1337))
	now := int64(1_760_000_000_000_000_000)
	subjects := []string{"acme", "globex", "initech", "umbrella", "soylent", "stark", "wayne", "oscorp"}
	topics := []string{
		"quarterly revenue growth exceeded forecast in EMEA",
		"database latency spiked during compaction window",
		"customer churn declined after onboarding redesign",
		"supply chain vendor delayed shipment by two weeks",
		"security audit passed with zero critical findings",
	}

	ds := &benchDataset{
		rawRows: make([][]byte, 0, n),
		now:     now,
	}
	cur := New(1, DefaultPageLen, DefaultSlots)
	var pageID uint64 = 1

	for i := range n {
		subj := subjects[rng.IntN(len(subjects))]
		topic := topics[rng.IntN(len(topics))]
		kind := uint8(1 + rng.IntN(4))
		state := uint8(0)
		if rng.IntN(5) == 0 {
			state = StateStale
		}
		conf := float32(rng.IntN(100)) / 100.0
		var ev []string
		if rng.IntN(3) != 0 {
			ev = []string{fmt.Sprintf("doc:sec-10q-p%d", i%50)}
		}
		validFrom := now - int64(rng.IntN(100))*86400_000_000_000
		validTo := now + int64(rng.IntN(100)-20)*86400_000_000_000 // ~20% expired
		tokCost := uint16(40 + rng.IntN(120))

		rc := rowClaim{
			ID:         fmt.Sprintf("k%d", i+1),
			Subject:    subj,
			Attribute:  "metric",
			Assertion:  topic,
			Kind:       kind,
			State:      state,
			Confidence: conf,
			ValidFrom:  validFrom,
			ValidTo:    validTo,
			Evidence:   ev,
			TokenCost:  tokCost,
			Note:       "verified by automated ingestion pipeline",
		}
		raw, _ := json.Marshal(rc)
		ds.rawRows = append(ds.rawRows, raw)

		m := Meta{
			SubjectHash: Hash64(subj),
			Confidence:  conf,
			ValidFrom:   validFrom,
			ValidTo:     validTo,
			Kind:        kind,
			State:       state,
			HasEvidence: len(ev) > 0,
			TokenCost:   tokCost,
			WordSig:     WordSignature(topic),
		}
		if !cur.Append(m, raw) {
			cur.Seal()
			ds.pages = append(ds.pages, cur)
			pageID++
			cur = New(pageID, DefaultPageLen, DefaultSlots)
			if !cur.Append(m, raw) {
				panic("claim larger than empty epax page")
			}
		}
	}
	cur.Seal()
	ds.pages = append(ds.pages, cur)
	return ds
}

func scanRowJSON(ds *benchDataset, subject, keyword string, minConf float32, budget, limit int) []rowClaim {
	var out []rowClaim
	used := 0
	kwLower := strings.ToLower(keyword)
	for _, raw := range ds.rawRows {
		var c rowClaim
		_ = json.Unmarshal(raw, &c)
		if c.State != StateActive || c.Kind != KindFact || len(c.Evidence) == 0 {
			continue
		}
		if c.Confidence < minConf || c.Subject != subject {
			continue
		}
		if ds.now < c.ValidFrom || ds.now > c.ValidTo {
			continue
		}
		if !strings.Contains(strings.ToLower(c.Assertion), kwLower) {
			continue
		}
		if budget > 0 && used+int(c.TokenCost) > budget {
			break
		}
		used += int(c.TokenCost)
		out = append(out, c)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

func scanEpistemicPAX(ds *benchDataset, subject, keyword string, minConf float32, budget, limit int) []rowClaim {
	q := Query{
		SubjectHash:     Hash64(subject),
		MinConfidence:   minConf,
		ValidAt:         ds.now,
		Kind:            KindFact,
		State:           StateActive,
		FilterState:     true,
		RequireEvidence: true,
		WordSig:         WordSignature(keyword),
		BudgetTokens:    budget,
		Limit:           limit,
	}
	kwLower := strings.ToLower(keyword)
	var matches []Match
	var out []rowClaim
	used := 0
	for _, p := range ds.pages {
		matches = matches[:0]
		var done bool
		matches, used, done = p.ScanFilter(q, used, matches)
		for _, m := range matches {
			// Hydrate ONLY the tiny handful of Plane A + B winners!
			var c rowClaim
			_ = json.Unmarshal(m.Payload, &c)
			if c.Subject == subject && strings.Contains(strings.ToLower(c.Assertion), kwLower) {
				out = append(out, c)
			}
		}
		if done {
			break
		}
	}
	return out
}

func TestEpistemicPAXEquivalenceAndIntegrity(t *testing.T) {
	ds := buildDataset(5000)
	for i, p := range ds.pages {
		if err := p.Verify(); err != nil {
			t.Fatalf("page %d verify failed: %v", i, err)
		}
	}
	rowRes := scanRowJSON(ds, "acme", "revenue", 0.85, 2000, 20)
	paxRes := scanEpistemicPAX(ds, "acme", "revenue", 0.85, 2000, 20)
	if len(rowRes) == 0 || len(rowRes) != len(paxRes) {
		t.Fatalf("result count mismatch: row=%d epax=%d", len(rowRes), len(paxRes))
	}
	for i := range rowRes {
		if rowRes[i].ID != paxRes[i].ID {
			t.Fatalf("mismatch at %d: row=%s epax=%s", i, rowRes[i].ID, paxRes[i].ID)
		}
	}
}

func BenchmarkRecall50k_RowJSON(b *testing.B) {
	ds := buildDataset(50_000)
	b.ResetTimer()
	for b.Loop() {
		res := scanRowJSON(ds, "acme", "revenue", 0.85, 2000, 20)
		if len(res) == 0 {
			b.Fatal("empty")
		}
	}
}

func BenchmarkRecall50k_EpistemicPAX(b *testing.B) {
	ds := buildDataset(50_000)
	b.ResetTimer()
	for b.Loop() {
		res := scanEpistemicPAX(ds, "acme", "revenue", 0.85, 2000, 20)
		if len(res) == 0 {
			b.Fatal("empty")
		}
	}
}

func BenchmarkUpdateEpistemic_RowJSON(b *testing.B) {
	ds := buildDataset(1000)
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		idx := i % len(ds.rawRows)
		var c rowClaim
		_ = json.Unmarshal(ds.rawRows[idx], &c)
		c.Confidence = 0.99
		c.State = StateInvalidated
		ds.rawRows[idx], _ = json.Marshal(c)
	}
}

func BenchmarkUpdateEpistemic_EpistemicPAX(b *testing.B) {
	ds := buildDataset(1000)
	p := ds.pages[0]
	cnt := p.Count()
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		p.UpdateEpistemic(i%cnt, 0.99, StateInvalidated)
	}
}
