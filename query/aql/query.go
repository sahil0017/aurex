package aql

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A query that Find cannot express is read into a Query, which has the whole of what
// AUREX knows of SQL and is run by going through its parts in turn. Find runs faster, so
// a query is read into a Query only if it cannot be a Find. See docs/sql.md.

type (
	// Query is a Select, or two queries put together by Op, with their order and limits.
	Query struct {
		With      []With
		Recursive bool
		Select    *Select
		Op        string // UNION, INTERSECT or EXCEPT
		All       bool
		L, R      *Query
		Order     []Sort
		Limit     *int
		Offset    int
	}
	// With names a query for use in the one that follows.
	With struct {
		Name    string
		Columns []string // new names for its results, or empty
		Query   *Query
	}
	Select struct {
		Distinct bool
		Items    []Item
		From     *Source // nil if there is none
		Where    Node
		GroupBy  []Node
		Having   Node
		Short    bool // name results by the last part of their path
	}
	// Item is a result, or all the fields of one source, or of every one if Of is empty.
	Item struct {
		X    Node
		As   string
		Star bool
		Of   string
	}
	Sort struct {
		By   Node
		Desc bool
		// Nulls is "FIRST", "LAST" or, for missing values to come before others, empty.
		Nulls string
	}
	// Source is what a query reads: a collection, view or built-in table by Name, a Query,
	// what a RECALL or TRACE finds, or a join of two sources.
	Source struct {
		Name    string
		Query   *Query
		Finds   Statement
		Alias   string
		Columns []string // new names for the fields, or empty

		Join  string // INNER, LEFT, RIGHT, FULL or CROSS
		L, R  *Source
		On    Node
		Using []string
	}

	// Node is an expression. Conditions are expressions that give TRUE, FALSE or, if that
	// is not known, NULL.
	Node interface{}

	Lit struct{ Value Value }
	Col struct{ Path []string }
	// Op is an operation on two values, or on R alone if L is nil. Conditions on text, AND,
	// OR and NOT are operations too, and so is || that joins text.
	Op struct {
		Op   string
		L, R Node
	}
	IsNull struct{ X Node }
	In     struct {
		X     Node
		List  []Node
		Query *Query // instead of List
	}
	Exists struct{ Query *Query }
	// One is the value that a query finds.
	One struct{ Query *Query }
	// Case gives the first Then whose When is true, or equal to Of if there is one.
	Case struct {
		Of         Node
		When, Then []Node
		Else       Node
	}
	Cast struct {
		X  Node
		To Field
	}
	// Call is a function. Star is for COUNT(*).
	Call struct {
		Fn       string
		Args     []Node
		Star     bool
		Distinct bool
		Filter   Node // which records a total counts
		Over     *Over
	}
	// Over is the window of records that a function sees.
	Over struct {
		By    []Node
		Order []Sort
		// The frame, if Rows is set: from so many rows before to so many after. Nil is
		// without end.
		Rows     bool
		From, To *int // negative is before
	}
	// Interval is a time span to add to a time.
	Interval struct {
		N    int
		Unit string // SECOND, MINUTE, HOUR, DAY, WEEK, MONTH or YEAR
	}
)

// Statements that need more than their simpler forms can say.
type (
	InsertQuery struct {
		Collection string
		Names      []string
		Rows       [][]Node // calculated without any record
		Query      *Query   // instead of Rows
	}
	UpdateQuery struct {
		Collection string
		Names      []string
		Values     []Node
		Where      Node // nil for ALL
	}
	RemoveQuery struct {
		Collection string
		Where      Node // nil for ALL
	}
	// CreateView gives a query a name by which others can read it.
	CreateView struct {
		Name, Text string
		Query      Query
		Replace    bool
	}
	DropView struct {
		Name     string
		IfExists bool
	}
)

// Totals are the functions over many records.
var Totals = []string{"COUNT", "SUM", "AVG", "MIN", "MAX", "STRING_AGG"}

// IsTotal reports whether a node is a total, rather than one over a window.
func IsTotal(n Node) bool {
	c, ok := n.(*Call)
	return ok && c.Over == nil && slices.Contains(Totals, c.Fn)
}

// Each visits an expression and those in it, but not queries within it. It goes no deeper
// where fn returns false.
func Each(n Node, fn func(Node) bool) {
	if n == nil || !fn(n) {
		return
	}
	all := func(ns []Node) {
		for _, x := range ns {
			Each(x, fn)
		}
	}
	switch n := n.(type) {
	case *Op:
		Each(n.L, fn)
		Each(n.R, fn)
	case *IsNull:
		Each(n.X, fn)
	case *In:
		Each(n.X, fn)
		all(n.List)
	case *Case:
		Each(n.Of, fn)
		all(n.When)
		all(n.Then)
		Each(n.Else, fn)
	case *Cast:
		Each(n.X, fn)
	case *Call:
		all(n.Args)
		Each(n.Filter, fn)
		if n.Over != nil {
			all(n.Over.By)
			for _, s := range n.Over.Order {
				Each(s.By, fn)
			}
		}
	}
}

// either reads a statement with simple, or if that cannot be done, with full. If neither
// can, the error is that of the one that got further.
func (p *parser) either(simple, full func() Statement) Statement {
	at := p.i
	if !p.full {
		st, err := p.try(simple)
		if err == nil {
			if t := p.peek(); t.kind == eof || t.kind == punct && (t.text == ";" || t.text == ")") {
				return st
			}
		}
		far := p.i
		p.i = at
		st, again := p.try(full)
		if again == nil {
			return st
		}
		if err != nil && far >= p.i {
			panic(*err)
		}
		panic(*again)
	}
	return full()
}

func (p *parser) try(read func() Statement) (st Statement, failed *failure) {
	depth, named, having, claims := p.depth, p.named, p.having, p.claims
	defer func() {
		if r := recover(); r != nil {
			f, ok := r.(failure)
			if !ok {
				panic(r)
			}
			p.depth, p.named, p.having, p.claims = depth, named, having, claims
			failed = &f
		}
	}()
	return read(), nil
}

func (p *parser) queryWords() bool {
	return p.word("SELECT") || p.word("FIND") || p.word("WITH")
}

// fullQuery reads a query, starting with SELECT, FIND or WITH.
func (p *parser) fullQuery() *Query {
	p.deeper()
	defer func() { p.depth-- }()
	q := &Query{}
	if p.word("WITH") {
		q.Recursive = p.word("RECURSIVE")
		for {
			w := With{Name: p.name("a name for the query")}
			if p.punct("(") {
				w.Columns = p.names()
			}
			p.need("AS")
			p.needPunct("(")
			w.Query = p.fullQuery()
			p.needPunct(")")
			if slices.ContainsFunc(q.With, func(x With) bool { return x.Name == w.Name }) {
				p.fail("two queries in WITH are called " + Name(w.Name))
			}
			if q.With = append(q.With, w); !p.punct(",") {
				break
			}
		}
	}
	body := p.unions()
	if body.With == nil && body.Order == nil && body.Limit == nil && body.Offset == 0 {
		body.With, body.Recursive = q.With, q.Recursive
		q = body
	} else {
		q.L, q.Op = body, "" // in parentheses, with an order of its own
	}
	if p.word("ORDER", "BY") {
		q.Order = p.sorts()
	}
	for {
		switch {
		case q.Limit == nil && p.word("LIMIT"):
			n := p.nonNegCount()
			q.Limit = &n
		case q.Offset == 0 && p.word("OFFSET"):
			if q.Offset = p.nonNegCount(); p.word("ROWS") || p.word("ROW") {
			}
		case q.Limit == nil && p.word("FETCH"):
			if !p.word("FIRST") {
				p.need("NEXT")
			}
			n := 1
			if p.peek().kind == number {
				n = p.nonNegCount()
			}
			if !p.word("ROWS") {
				p.need("ROW")
			}
			p.need("ONLY")
			q.Limit = &n
		default:
			return q
		}
	}
}

func (p *parser) sorts() (out []Sort) {
	for {
		s := Sort{By: p.node()}
		if s.Desc = p.word("DESC"); !s.Desc {
			p.word("ASC")
		}
		if p.word("NULLS") {
			s.Nulls = p.oneOf("FIRST", "LAST")
		}
		if out = append(out, s); !p.punct(",") {
			return out
		}
	}
}

func (p *parser) unions() *Query {
	l := p.intersects()
	for {
		op := ""
		switch {
		case p.word("UNION"):
			op = "UNION"
		case p.word("EXCEPT"):
			op = "EXCEPT"
		default:
			return l
		}
		all := p.allOrDistinct()
		l = &Query{Op: op, All: all, L: l, R: p.intersects()}
	}
}

func (p *parser) allOrDistinct() bool {
	all := p.word("ALL")
	if !all {
		p.word("DISTINCT")
	}
	return all
}

func (p *parser) intersects() *Query {
	l := p.oneQuery()
	for p.word("INTERSECT") {
		all := p.allOrDistinct()
		l = &Query{Op: "INTERSECT", All: all, L: l, R: p.oneQuery()}
	}
	return l
}

func (p *parser) oneQuery() *Query {
	if p.punct("(") {
		q := p.fullQuery()
		p.needPunct(")")
		return q
	}
	sql := p.word("SELECT")
	if !sql && !p.word("FIND") {
		p.fail("expected SELECT or FIND")
	}
	s := &Select{Short: sql}
	if s.Distinct = sql && p.word("DISTINCT"); sql && !s.Distinct {
		p.word("ALL")
	}
	if !sql && p.word("RECORDS") {
		s.Items = []Item{{Star: true}}
	} else {
		for {
			it := p.item(sql)
			if it.As != "" && slices.ContainsFunc(s.Items, func(x Item) bool { return x.As == it.As }) {
				p.i--
				p.fail("that name is given twice")
			}
			if s.Items = append(s.Items, it); !p.punct(",") {
				break
			}
		}
	}
	if sql && p.word("FROM") || !sql && p.word("IN") {
		s.From = p.sources(sql)
	} else if !sql {
		p.fail("expected IN")
	}
	if p.word("WHERE") {
		s.Where = p.node()
	}
	if p.word("GROUP", "BY") {
		for {
			if s.GroupBy = append(s.GroupBy, p.node()); !p.punct(",") {
				break
			}
		}
	}
	if p.word("HAVING") {
		s.Having = p.node()
	}
	return &Query{Select: s}
}

func (p *parser) item(sql bool) Item {
	if p.punct("*") {
		return Item{Star: true}
	}
	if t := p.peek(); t.kind == ident || t.kind == str {
		if a, b := p.toks[p.i+1], p.toks[min(p.i+2, len(p.toks)-1)]; a.kind == punct && a.text == "." && b.kind == punct && b.text == "*" {
			p.i += 3
			return Item{Star: true, Of: t.text}
		}
	}
	at := p.i
	it := Item{}
	if sql {
		it.X = p.node()
	} else { // IN comes after what FIND returns
		it.X = p.sumNode()
	}
	if l, ok := it.X.(*Lit); ok && !sql && l != nil {
		p.i = at
		p.fail("expected a field")
	}
	if p.word("AS") || sql && (p.isName() || p.peek().kind == str) {
		it.As = p.name("a name for the result")
	}
	return it
}

// sources reads what comes after FROM.
func (p *parser) sources(sql bool) *Source {
	l := p.joins(sql)
	for sql && p.punct(",") {
		l = &Source{Join: "CROSS", L: l, R: p.joins(sql)}
	}
	return l
}

func (p *parser) joins(sql bool) *Source {
	l := p.source(sql)
	for n := 0; ; n++ {
		j := &Source{L: l}
		switch {
		case p.word("CROSS", "JOIN"):
			j.Join = "CROSS"
		case p.word("INNER", "JOIN"), p.word("JOIN"):
			j.Join = "INNER"
		case p.word("LEFT", "OUTER", "JOIN"), p.word("LEFT", "JOIN"):
			j.Join = "LEFT"
		case p.word("RIGHT", "OUTER", "JOIN"), p.word("RIGHT", "JOIN"):
			j.Join = "RIGHT"
		case p.word("FULL", "OUTER", "JOIN"), p.word("FULL", "JOIN"):
			j.Join = "FULL"
		default:
			return l
		}
		if n >= maxJoins {
			p.fail(fmt.Sprintf("at most %d sources can be joined to another", maxJoins))
		}
		j.R = p.source(sql)
		if j.Join != "CROSS" {
			if p.word("USING") {
				p.needPunct("(")
				j.Using = p.names()
			} else {
				p.need("ON")
				j.On = p.node()
			}
		}
		l = j
	}
}

func (p *parser) source(sql bool) *Source {
	p.deeper()
	defer func() { p.depth-- }()
	s := &Source{}
	if p.punct("(") {
		at := p.i
		switch {
		case p.queryWords() || p.peek().kind == punct && p.peek().text == "(":
			p.i = at
			if p.peek().kind == punct { // of a query or of a join
				q, err := p.try(func() Statement { q := p.fullQuery(); p.needPunct(")"); return q })
				if err == nil {
					s.Query = q.(*Query)
					break
				}
				p.i = at
				j := p.sources(sql)
				p.needPunct(")")
				return j
			}
			s.Query = p.fullQuery()
			p.needPunct(")")
		case p.word("RECALL"):
			s.Finds = p.recall()
			p.needPunct(")")
		case p.word("TRACE"):
			s.Finds = p.trace()
			p.needPunct(")")
		default:
			j := p.sources(sql)
			p.needPunct(")")
			return j
		}
	} else {
		s.Name = p.name("a table, or a query in parentheses")
	}
	if p.word("AS") || p.isName() && (sql || s.Name == "") {
		s.Alias = p.name("another name for it")
		if p.punct("(") {
			s.Columns = p.names()
		}
	}
	if s.Alias == "" && s.Name == "" {
		p.fail("expected a name for what is in parentheses, as in (SELECT ...) AS t")
	}
	return s
}

// node reads an expression.
func (p *parser) node() Node {
	p.deeper()
	defer func() { p.depth-- }()
	l := p.andNode()
	for p.word("OR") {
		l = &Op{"OR", l, p.andNode()}
	}
	return l
}

func (p *parser) andNode() Node {
	l := p.notNode()
	for p.word("AND") {
		l = &Op{"AND", l, p.notNode()}
	}
	return l
}

func (p *parser) notNode() Node {
	if p.word("NOT") {
		p.deeper()
		defer func() { p.depth-- }()
		return &Op{"NOT", nil, p.notNode()}
	}
	return p.testNode()
}

func (p *parser) testNode() Node {
	l := p.sumNode()
	for {
		if p.word("IS") {
			not := p.word("NOT")
			var x Node = &IsNull{l}
			switch {
			case p.word("NULL"), p.peek().kind == constant && p.peek().text == "NULL" && p.punctAny():
			case p.word("TRUE"):
				x = &Case{When: []Node{l}, Then: []Node{&Lit{Value{true}}}, Else: &Lit{Value{false}}}
			case p.word("FALSE"):
				x = &Case{When: []Node{&Op{"NOT", nil, l}}, Then: []Node{&Lit{Value{true}}}, Else: &Lit{Value{false}}}
			default:
				p.fail("expected NULL, TRUE or FALSE")
			}
			if not {
				x = &Op{"NOT", nil, x}
			}
			l = x
			continue
		}
		at := p.i
		not := p.word("NOT")
		var x Node
		switch {
		case p.word("IN"):
			p.needPunct("(")
			in := &In{X: l}
			if at := p.i; p.queryWords() {
				p.i = at
				in.Query = p.fullQuery()
			} else {
				for {
					if in.List = append(in.List, p.sumNode()); !p.punct(",") {
						break
					}
				}
			}
			p.needPunct(")")
			x = in
		case p.word("BETWEEN"):
			lo := p.sumNode()
			p.need("AND")
			x = &Op{"AND", &Op{">=", l, lo}, &Op{"<=", l, p.sumNode()}}
		case p.word("LIKE"):
			x = &Op{"LIKE", l, p.sumNode()}
		case p.word("CONTAINS"):
			x = &Op{"CONTAINS", l, p.sumNode()}
		case p.word("STARTS", "WITH"):
			x = &Op{"STARTS WITH", l, p.sumNode()}
		case p.word("ENDS", "WITH"):
			x = &Op{"ENDS WITH", l, p.sumNode()}
		}
		if x == nil {
			if p.i = at; not {
				return l
			}
			for _, op := range []string{"=", "!=", "<>", "<=", ">=", "<", ">"} {
				if p.punct(op) {
					if op == "<>" {
						op = "!="
					}
					x = &Op{op, l, p.sumNode()}
					break
				}
			}
			if x == nil {
				return l
			}
		} else if not {
			x = &Op{"NOT", nil, x}
		}
		l = x
	}
}

func (p *parser) punctAny() bool { p.i++; return true }

func (p *parser) sumNode() Node {
	l := p.productNode()
	for {
		op, t := "", p.peek()
		switch {
		case p.punct("+"):
			op = "+"
		case p.punct("-"):
			op = "-"
		case p.punct("||"):
			op = "||"
		case t.kind == number && p.text[t.pos] == '-': // price -1
			op = "+"
		default:
			return l
		}
		l = p.folded(op, l, p.productNode())
	}
}

func (p *parser) productNode() Node {
	l := p.valueNode()
	for {
		op := p.peek().text
		if !p.punct("*") && !p.punct("/") && !p.punct("%") {
			return l
		}
		l = p.folded(op, l, p.valueNode())
	}
}

// folded calculates with two numbers in the statement at once, exactly if it can.
func (p *parser) folded(op string, l, r Node) Node {
	a, ok1 := l.(*Lit)
	b, ok2 := r.(*Lit)
	if ok1 && ok2 && op != "||" {
		if _, ok := number1(a.Value); ok {
			if _, ok := number1(b.Value); ok {
				v, err := fold(op[0], a.Value, b.Value)
				if err == nil && v.V == nil {
					err = errors.New("this divides by zero")
				}
				if err != nil {
					p.fail(err.Error())
				}
				return &Lit{v}
			}
		}
	}
	return &Op{op, l, r}
}

func (p *parser) valueNode() Node {
	p.deeper()
	defer func() { p.depth-- }()
	t := p.peek()
	switch {
	case t.kind == number || t.kind == str && !p.dotted() || t.kind == constant || t.kind == ident && isLiteral(t.text):
		return &Lit{p.literal()}
	case p.punct("-"):
		x := p.valueNode()
		if l, ok := x.(*Lit); ok {
			return p.folded("-", &Lit{Value{int64(0)}}, l)
		}
		return &Op{"-", &Lit{Value{int64(0)}}, x}
	case p.punct("+"):
		return p.valueNode()
	case p.punct("("):
		if at := p.i; p.queryWords() {
			p.i = at
			q := p.fullQuery()
			p.needPunct(")")
			return &One{q}
		}
		x := p.node()
		p.needPunct(")")
		return x
	case p.word("CASE"):
		return p.caseNode()
	case p.word("EXISTS"):
		p.needPunct("(")
		q := p.fullQuery()
		p.needPunct(")")
		return &Exists{q}
	case p.word("CURRENT_TIMESTAMP"):
		return &Call{Fn: "NOW"}
	case p.word("CURRENT_DATE"):
		return &Call{Fn: "DATE", Args: []Node{&Call{Fn: "NOW"}}}
	}
	if t.kind == ident {
		n := p.toks[p.i+1]
		if strings.EqualFold(t.text, "INTERVAL") && n.kind == str {
			p.i++
			return p.interval()
		}
		if n.kind == punct && n.text == "(" {
			return p.call()
		}
		if !p.isName() {
			p.fail("expected a value, a field or a function")
		}
	}
	return &Col{strings.Split(p.fieldPath("a value, a field or a function"), PathSep)}
}

// dotted reports whether quoted text starts a path, as in "my table".id.
func (p *parser) dotted() bool {
	n := p.toks[p.i+1]
	return n.kind == punct && n.text == "."
}

func (p *parser) caseNode() Node {
	c := &Case{}
	if !p.word("WHEN") {
		c.Of = p.node()
		p.need("WHEN")
	}
	for {
		c.When = append(c.When, p.node())
		p.need("THEN")
		c.Then = append(c.Then, p.node())
		if !p.word("WHEN") {
			break
		}
	}
	if p.word("ELSE") {
		c.Else = p.node()
	}
	p.need("END")
	return c
}

func (p *parser) interval() Node {
	at := p.i
	f := strings.Fields(p.text1("a time span"))
	if len(f) == 1 { // INTERVAL '7' DAY
		f = append(f, p.name("a unit, such as DAY"))
	}
	if len(f) == 2 {
		n, err := strconv.Atoi(f[0])
		unit := strings.TrimSuffix(strings.ToUpper(f[1]), "S")
		if err == nil && n > -1e9 && n < 1e9 && slices.Contains([]string{"SECOND", "MINUTE", "HOUR", "DAY", "WEEK", "MONTH", "YEAR"}, unit) {
			return &Interval{n, unit}
		}
	}
	p.i = at
	p.fail("expected a time span such as '7 days', in seconds, minutes, hours, days, weeks, months or years")
	return nil
}

// castType reads a type as in CREATE TABLE.
func (p *parser) castType() (f Field) {
	at := p.i
	word := strings.ToUpper(p.name("a type"))
	if f.Type = sqlTypes[word]; f.Type == "" {
		p.i = at
		p.fail("expected a type: TEXT, INT, FLOAT, BOOL, TIMESTAMP, UUID or DECIMAL(digits, places)")
	}
	if word == "DOUBLE" {
		p.word("PRECISION")
	}
	if f.Type == "DECIMAL" {
		p.places(&f)
	}
	return f
}

var otherNames = map[string]string{"SUBSTR": "SUBSTRING", "CHAR_LENGTH": "LENGTH", "CEILING": "CEIL", "POW": "POWER", "IFNULL": "COALESCE", "GROUP_CONCAT": "STRING_AGG"}

func (p *parser) call() Node {
	at := p.i
	c := &Call{Fn: strings.ToUpper(p.name("a function"))}
	if n := otherNames[c.Fn]; n != "" {
		c.Fn = n
	}
	p.needPunct("(")
	switch c.Fn {
	case "CAST":
		x := p.node()
		p.need("AS")
		to := p.castType()
		p.needPunct(")")
		return &Cast{x, to}
	case "EXTRACT":
		part := p.name("a part, such as YEAR")
		p.need("FROM")
		c.Args = []Node{&Lit{Value{strings.ToUpper(part)}}, p.node()}
		p.needPunct(")")
		return c
	}
	if c.Fn == "RAISE" {
		p.need("ABORT")
		p.needPunct(",")
		c.Args = []Node{p.node()}
		p.needPunct(")")
		return c
	}
	n, known := Functions[c.Fn]
	if !known {
		p.i = at
		p.fail("there is no such function (see docs/sql.md)")
	}
	total := slices.Contains(Totals, c.Fn)
	switch {
	case c.Fn == "COUNT" && p.punct("*"):
		c.Star = true
	case p.peek().kind == punct && p.peek().text == ")":
	default:
		c.Distinct = total && p.word("DISTINCT")
		for {
			c.Args = append(c.Args, p.node())
			if c.Fn == "SUBSTRING" && len(c.Args) == 1 && p.word("FROM") {
				c.Args = append(c.Args, p.node())
				if p.word("FOR") {
					c.Args = append(c.Args, p.node())
				}
				break
			}
			if !p.punct(",") {
				break
			}
		}
	}
	p.needPunct(")")
	if !c.Star && (len(c.Args) < n[0] || len(c.Args) > n[1]) {
		p.i = at
		p.fail(fmt.Sprintf("%s takes %s", c.Fn, howMany(n)))
	}
	if total && p.word("FILTER") {
		p.needPunct("(")
		p.need("WHERE")
		c.Filter = p.node()
		p.needPunct(")")
	}
	windowed := slices.Contains(windows, c.Fn)
	if p.word("OVER") {
		if !total && !windowed {
			p.i = at
			p.fail(c.Fn + " has no use for OVER")
		}
		if c.Distinct {
			p.i = at
			p.fail("DISTINCT cannot be used with OVER")
		}
		c.Over = p.over()
	} else if windowed {
		p.fail("expected OVER (...) after " + c.Fn)
	}
	return c
}

func howMany(n [2]int) string {
	switch {
	case n[0] == n[1] && n[0] == 1:
		return "1 value"
	case n[0] == n[1]:
		return fmt.Sprintf("%d values", n[0])
	case n[1] == many:
		return fmt.Sprintf("at least %d", n[0])
	}
	return fmt.Sprintf("%d to %d values", n[0], n[1])
}

const many = 1000

var windows = []string{"ROW_NUMBER", "RANK", "DENSE_RANK", "NTILE", "LAG", "LEAD", "FIRST_VALUE", "LAST_VALUE"}

// Functions are the functions there are, with how many values each takes.
var Functions = map[string][2]int{
	"COUNT": {1, 1}, "SUM": {1, 1}, "AVG": {1, 1}, "MIN": {1, 1}, "MAX": {1, 1}, "STRING_AGG": {1, 2},
	"ROW_NUMBER": {0, 0}, "RANK": {0, 0}, "DENSE_RANK": {0, 0}, "NTILE": {1, 1}, "LAG": {1, 3}, "LEAD": {1, 3},
	"FIRST_VALUE": {1, 1}, "LAST_VALUE": {1, 1},
	"LOWER": {1, 1}, "UPPER": {1, 1}, "LENGTH": {1, 1}, "TRIM": {1, 2}, "LTRIM": {1, 2}, "RTRIM": {1, 2},
	"SUBSTRING": {2, 3}, "REPLACE": {3, 3}, "CONCAT": {1, many}, "LEFT": {2, 2}, "RIGHT": {2, 2}, "STRPOS": {2, 2},
	"ABS": {1, 1}, "ROUND": {1, 2}, "CEIL": {1, 1}, "FLOOR": {1, 1}, "MOD": {2, 2}, "POWER": {2, 2}, "SQRT": {1, 1}, "SIGN": {1, 1},
	"COALESCE": {1, many}, "NULLIF": {2, 2}, "GREATEST": {1, many}, "LEAST": {1, many},
	"NOW": {0, 0}, "DATE": {1, 1}, "DATE_TRUNC": {2, 2}, "EXTRACT": {2, 2},
}

func (p *parser) over() *Over {
	o := &Over{}
	p.needPunct("(")
	if p.word("PARTITION", "BY") {
		for {
			if o.By = append(o.By, p.node()); !p.punct(",") {
				break
			}
		}
	}
	if p.word("ORDER", "BY") {
		o.Order = p.sorts()
	}
	if p.word("ROWS") {
		o.Rows = true
		if p.word("BETWEEN") {
			o.From = p.frame(true)
			p.need("AND")
			o.To = p.frame(false)
		} else {
			o.From = p.frame(true)
			zero := 0
			o.To = &zero
		}
		if o.From != nil && o.To != nil && *o.From > *o.To {
			p.fail("these rows end before they start")
		}
	} else if p.word("RANGE") || p.word("GROUPS") {
		p.i--
		p.fail("only ROWS is known here")
	}
	p.needPunct(")")
	return o
}

// frame reads where the rows of a window start or end.
func (p *parser) frame(start bool) *int {
	if p.word("CURRENT", "ROW") {
		n := 0
		return &n
	}
	if start && p.word("UNBOUNDED", "PRECEDING") || !start && p.word("UNBOUNDED", "FOLLOWING") {
		return nil
	}
	n := p.nonNegCount()
	if p.oneOf("PRECEDING", "FOLLOWING") == "PRECEDING" {
		n = -n
	}
	return &n
}

// ReadNode reads an expression by itself, as kept with a collection for DEFAULT or CHECK.
func ReadNode(text string) (n Node, err error) {
	toks, err := lex(text)
	if err != nil {
		return nil, err
	}
	p := &parser{text: text, toks: toks}
	st, failed := p.try(func() Statement {
		n := p.node()
		if p.peek().kind != eof {
			p.fail("expected the end")
		}
		return n
	})
	if failed != nil {
		return nil, failed.err
	}
	return st, nil
}

// kept reads an expression to be kept as text, which therefore cannot have parameters.
func (p *parser) kept(read func()) string {
	from := p.toks[p.i].pos
	read()
	text := strings.TrimSpace(p.text[from:p.toks[p.i].pos])
	if toks, err := lex(text); err == nil && slices.ContainsFunc(toks, func(t token) bool { return t.kind == param }) {
		p.fail("parameters cannot be used in what is kept with the database")
	}
	return text
}

func (p *parser) createView(replace bool) Statement {
	s := CreateView{Name: p.name("a name for the view"), Replace: replace}
	p.need("AS")
	s.Text = p.kept(func() { s.Query = *p.fullQuery() })
	return s
}

// insertNodes reads the rest of INSERT INTO table (a, b), whose values may be calculated
// or found by a query.
func (p *parser) insertNodes(collection string) Statement {
	s := InsertQuery{Collection: collection, Names: p.names()}
	if !p.word("VALUES") {
		s.Query = p.fullQuery()
		return s
	}
	for {
		p.needPunct("(")
		row := make([]Node, 0, len(s.Names))
		for i := range s.Names {
			if i > 0 {
				p.needPunct(",")
			}
			row = append(row, p.node())
		}
		p.needPunct(")")
		if s.Rows = append(s.Rows, row); !p.punct(",") {
			return s
		}
	}
}

func (p *parser) updateNodes() Statement {
	s := UpdateQuery{Collection: p.name("a collection name")}
	p.need("SET")
	for {
		f := p.name("a field")
		if slices.Contains(s.Names, f) {
			p.fail("field " + f + " is given twice")
		}
		p.needPunct("=")
		s.Names, s.Values = append(s.Names, f), append(s.Values, p.node())
		if !p.punct(",") {
			break
		}
	}
	s.Where = p.whereOrAllNodes()
	return s
}

func (p *parser) whereOrAllNodes() Node {
	if p.word("ALL") {
		return nil
	}
	if !p.word("WHERE") {
		p.fail("expected WHERE, or ALL to affect every record")
	}
	return p.node()
}

// Add moves a time by an interval.
func (i *Interval) Add(t time.Time, sign int) time.Time {
	n := i.N * sign
	switch i.Unit {
	case "YEAR":
		return t.AddDate(n, 0, 0)
	case "MONTH":
		return t.AddDate(0, n, 0)
	case "WEEK":
		return t.AddDate(0, 0, 7*n)
	case "DAY":
		return t.AddDate(0, 0, n)
	case "HOUR":
		return t.Add(time.Duration(n) * time.Hour)
	case "MINUTE":
		return t.Add(time.Duration(n) * time.Minute)
	}
	return t.Add(time.Duration(n) * time.Second)
}

// EachSource visits everything that a query reads, however deep.
func EachSource(q *Query, fn func(*Source) error) error {
	if q == nil {
		return nil
	}
	var err error
	node := func(n Node) {
		Each(n, func(n Node) bool {
			var in *Query
			switch n := n.(type) {
			case *One:
				in = n.Query
			case *Exists:
				in = n.Query
			case *In:
				in = n.Query
			}
			if err == nil {
				err = EachSource(in, fn)
			}
			return err == nil
		})
	}
	var source func(s *Source)
	source = func(s *Source) {
		if s == nil || err != nil {
			return
		}
		if err = fn(s); err == nil {
			err = EachSource(s.Query, fn)
		}
		source(s.L)
		source(s.R)
		node(s.On)
	}
	for _, w := range q.With {
		if err == nil {
			err = EachSource(w.Query, fn)
		}
	}
	for _, x := range []*Query{q.L, q.R} {
		if err == nil {
			err = EachSource(x, fn)
		}
	}
	if s := q.Select; s != nil {
		source(s.From)
		for _, it := range s.Items {
			node(it.X)
		}
		node(s.Where)
		node(s.Having)
	}
	for _, o := range q.Order {
		node(o.By)
	}
	return err
}
