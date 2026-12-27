package perf

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/sahil0017/aurex/core/page/epax"
)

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

type epaxDataset struct {
	rawRows [][]byte
	pages   []*epax.Page
	now     int64
}

func buildEPAXDataset(n int) *epaxDataset {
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

	ds := &epaxDataset{rawRows: make([][]byte, 0, n), now: now}
	cur := epax.New(1, epax.DefaultPageLen, epax.DefaultSlots)
	var pageID uint64 = 1

	for i := range n {
		subj := subjects[rng.IntN(len(subjects))]
		topic := topics[rng.IntN(len(topics))]
		kind := uint8(1 + rng.IntN(4))
		state := uint8(0)
		if rng.IntN(5) == 0 {
			state = epax.StateStale
		}
		conf := float32(rng.IntN(100)) / 100.0
		var ev []string
		if rng.IntN(3) != 0 {
			ev = []string{fmt.Sprintf("doc:sec-10q-p%d", i%50)}
		}
		vf := now - int64(rng.IntN(100))*86400_000_000_000
		vt := now + int64(rng.IntN(100)-20)*86400_000_000_000
		tokCost := uint16(40 + rng.IntN(120))

		rc := rowClaim{
			ID:         fmt.Sprintf("k%d", i+1),
			Subject:    subj,
			Attribute:  "metric",
			Assertion:  topic,
			Kind:       kind,
			State:      state,
			Confidence: conf,
			ValidFrom:  vf,
			ValidTo:    vt,
			Evidence:   ev,
			TokenCost:  tokCost,
			Note:       "verified by automated ingestion pipeline",
		}
		raw, _ := json.Marshal(rc)
		ds.rawRows = append(ds.rawRows, raw)

		m := epax.Meta{
			SubjectHash: epax.Hash64(subj),
			Confidence:  conf,
			ValidFrom:   vf,
			ValidTo:     vt,
			Kind:        kind,
			State:       state,
			HasEvidence: len(ev) > 0,
			TokenCost:   tokCost,
			WordSig:     epax.WordSignature(topic),
		}
		if !cur.Append(m, raw) {
			cur.Seal()
			ds.pages = append(ds.pages, cur)
			pageID++
			cur = epax.New(pageID, epax.DefaultPageLen, epax.DefaultSlots)
			cur.Append(m, raw)
		}
	}
	cur.Seal()
	ds.pages = append(ds.pages, cur)
	return ds
}

func BenchmarkRecall50k_RowJSON(b *testing.B) {
	ds := buildEPAXDataset(50_000)
	b.ResetTimer()
	for b.Loop() {
		var out []rowClaim
		used := 0
		for _, raw := range ds.rawRows {
			var c rowClaim
			_ = json.Unmarshal(raw, &c)
			if c.State != epax.StateActive || c.Kind != epax.KindFact || len(c.Evidence) == 0 {
				continue
			}
			if c.Confidence < 0.85 || c.Subject != "acme" || ds.now < c.ValidFrom || ds.now > c.ValidTo {
				continue
			}
			if !strings.Contains(strings.ToLower(c.Assertion), "revenue") {
				continue
			}
			if used+int(c.TokenCost) > 2000 {
				break
			}
			used += int(c.TokenCost)
			out = append(out, c)
			if len(out) >= 20 {
				break
			}
		}
		if len(out) == 0 {
			b.Fatal("empty")
		}
	}
}

func BenchmarkRecall50k_EpistemicPAX(b *testing.B) {
	ds := buildEPAXDataset(50_000)
	q := epax.Query{
		SubjectHash:     epax.Hash64("acme"),
		MinConfidence:   0.85,
		ValidAt:         ds.now,
		Kind:            epax.KindFact,
		State:           epax.StateActive,
		FilterState:     true,
		RequireEvidence: true,
		WordSig:         epax.WordSignature("revenue"),
		BudgetTokens:    2000,
		Limit:           20,
	}
	b.ResetTimer()
	for b.Loop() {
		var matches []epax.Match
		var out []rowClaim
		used := 0
		for _, p := range ds.pages {
			matches = matches[:0]
			var done bool
			matches, used, done = p.ScanFilter(q, used, matches)
			for _, m := range matches {
				var c rowClaim
				_ = json.Unmarshal(m.Payload, &c)
				if c.Subject == "acme" && strings.Contains(strings.ToLower(c.Assertion), "revenue") {
					out = append(out, c)
				}
			}
			if done {
				break
			}
		}
		if len(out) == 0 {
			b.Fatal("empty")
		}
	}
}

func BenchmarkUpdateEpistemic_RowJSON(b *testing.B) {
	ds := buildEPAXDataset(1000)
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		idx := i % len(ds.rawRows)
		var c rowClaim
		_ = json.Unmarshal(ds.rawRows[idx], &c)
		c.Confidence = 0.99
		c.State = epax.StateInvalidated
		ds.rawRows[idx], _ = json.Marshal(c)
	}
}

func BenchmarkUpdateEpistemic_EpistemicPAX(b *testing.B) {
	ds := buildEPAXDataset(1000)
	p := ds.pages[0]
	cnt := p.Count()
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		p.UpdateEpistemic(i%cnt, 0.99, epax.StateInvalidated)
	}
}
