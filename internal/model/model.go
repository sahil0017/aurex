// Package model asks an Ollama server to turn text into embeddings.
package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Local is where Ollama listens unless told otherwise.
const Local = "http://localhost:11434"

// Batch is the most texts to send at once.
const Batch = 32

// longest is how much of a text is sent, in bytes. Models read only the beginning.
const longest = 8000

// Model is an embedding model and where it runs.
type Model struct {
	Name string
	At   string // the server's address
}

// CheckAddress returns an address in the form it is stored.
func CheckAddress(at string) (string, error) {
	if at == "" {
		return Local, nil
	}
	u, err := url.Parse(at)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%q is not an address such as %s", at, Local)
	}
	return strings.TrimRight(at, "/"), nil
}

// Refused is the server's answer that it cannot do what was asked. Asking again does
// not help.
type Refused struct {
	Status int
	Text   string
}

func (r *Refused) Error() string { return r.Text }

// prompts are what some models expect before a text that is stored, and before one that
// is searched for. Without them they find less.
var prompts = map[string][2]string{
	"nomic-embed-text":       {"search_document: ", "search_query: "},
	"embeddinggemma":         {"title: none | text: ", "task: search result | query: "},
	"mxbai-embed-large":      {"", "Represent this sentence for searching relevant passages: "},
	"snowflake-arctic-embed": {"", "Represent this sentence for searching relevant passages: "},
}

func (m Model) prompt(query bool) string {
	name, _, _ := strings.Cut(m.Name[strings.LastIndexByte(m.Name, '/')+1:], ":")
	if query {
		return prompts[name][1]
	}
	return prompts[name][0]
}

// It does not follow redirects, since the address was chosen by someone allowed to.
var client = &http.Client{
	Timeout:       time.Minute, // loading a model can take many seconds
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Embed returns an embedding for each text.
func (m Model) Embed(ctx context.Context, query bool, texts ...string) ([][]float32, error) {
	in := make([]string, len(texts))
	for i, t := range texts {
		if len(t) > longest {
			t = strings.ToValidUTF8(t[:longest], "")
		}
		in[i] = m.prompt(query) + t
	}
	body, err := json.Marshal(map[string]any{"model": m.Name, "input": in, "truncate": true})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.At+"/api/embed", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err // the rest repeats the address
		}
		return nil, fmt.Errorf("cannot reach the model at %s; is Ollama running? (%w)", m.At, err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err != nil {
		return nil, fmt.Errorf("reading from the model at %s: %w", m.At, err)
	}
	var out struct {
		Embeddings [][]float32
		Error      string
	}
	bad := json.Unmarshal(b, &out)
	if res.StatusCode != http.StatusOK {
		if out.Error == "" {
			out.Error = res.Status
		}
		err := fmt.Errorf("the model at %s answered: %s", m.At, out.Error)
		if res.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w; to get it, run: ollama pull %s", err, m.Name)
		}
		if res.StatusCode/100 == 4 && res.StatusCode != http.StatusTooManyRequests {
			return nil, &Refused{res.StatusCode, err.Error()}
		}
		return nil, err
	}
	if bad != nil || len(out.Embeddings) != len(texts) {
		return nil, fmt.Errorf("the model at %s gave %d embeddings for %d texts", m.At, len(out.Embeddings), len(texts))
	}
	for _, v := range out.Embeddings {
		if len(v) == 0 || len(v) != len(out.Embeddings[0]) {
			return nil, fmt.Errorf("the model at %s gave embeddings of different sizes", m.At)
		}
	}
	return out.Embeddings, nil
}
