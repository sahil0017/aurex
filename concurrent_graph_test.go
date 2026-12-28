package aurex

import "testing"

// A concurrent transaction and one saved meanwhile can give the graph the same version
// with different contents. Each must see its own.
func TestConcurrentGraph(t *testing.T) {
	e := setup(t)
	a, b := e.session("user", false), e.session("user", false)
	do(t, a, `CONNECT x TO y AS r; BEGIN CONCURRENT; CONNECT x TO mine AS r`)
	do(t, b, `CONNECT x TO theirs AS r; PATH FROM x TO theirs`) // loads the graph
	contains(t, "", do(t, a, `PATH FROM x TO theirs`), []string{"no path"})
	contains(t, "", do(t, a, `PATH FROM x TO mine`), []string{"!no path"})
	contains(t, "", do(t, b, `PATH FROM x TO mine`), []string{"no path"})
	fails(t, a, `COMMIT`, "others changed what this transaction depends on")

	do(t, a, `BEGIN CONCURRENT; CONNECT x TO mine AS r; PATH FROM x TO mine; COMMIT`)
	contains(t, "", do(t, b, `PATH FROM x TO mine`), []string{"!no path"})
	contains(t, "", do(t, b, `PATH FROM x TO theirs`), []string{"!no path"})
}
