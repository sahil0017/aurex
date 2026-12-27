package mcp

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sahil0017/aurex"
	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/core/vfs"
)

func TestConversation(t *testing.T) {
	db, err := aurex.Open("/db", aurex.Options{Engine: engine.Options{FS: vfs.NewMem()}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := db.Session("user", true)
	if err != nil {
		t.Fatal(err)
	}
	call := func(aql string) string {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": "x", "method": "tools/call",
			"params": map[string]any{"name": "aurex_query", "arguments": map[string]any{"aql": aql}}})
		return string(b)
	}
	in := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		call("REMEMBER a.x = \"<b>\";\nRECALL a"),
		call(`REMEMBER a.y = 1; REVISE k77 TO 1`),
		`{"jsonrpc":"2.0","id":3,"method":"nope"}`,
		`{oops`,
		`[]`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"rm"}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"aurex_query","arguments":{"aql":"REMEMBER $who.big = $n","params":{"who":"O\"Brien; HELP","n":9007199254740993}}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"aurex_query","arguments":{"aql":"HELP","params":{"x":{}}}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"ping"}`, // without a final newline
	}
	want := []string{
		`"protocolVersion":"2024-11-05"`, `"name":"aurex_query"`, `a.x = \\\"<b>\\\"`,
		`"isError":true`, `-32601`, `-32700`, `-32600`, `-32602`, `.big = 9007199254740993`, `parameter $x`, `"id":5,"result":{}`,
	}
	var out bytes.Buffer
	if err := Serve(s, strings.NewReader(strings.Join(in, "\n")), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != len(want) {
		t.Fatalf("%d replies, want %d:\n%s", len(lines), len(want), out.String())
	}
	for i, w := range want {
		if !strings.Contains(lines[i], w) {
			t.Errorf("reply %d lacks %s:\n%s", i, w, lines[i])
		}
	}
	// A failure reports what was already saved.
	if !strings.Contains(lines[3], "remembered k2") || !strings.Contains(lines[3], "k77") {
		t.Errorf("partial result not reported: %s", lines[3])
	}
}
