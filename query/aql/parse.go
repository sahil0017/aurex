package aql

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

const maxDepth = 200 // nesting of conditions

type parser struct {
	text  string
	toks  []token
	i     int
	depth int
	args  Args

	named  map[string]string // the results that AS names in this FIND
	having bool              // reading a condition on groups
	full   bool              // read every query into a Query
	claims bool              // reading a condition on claims, which compares only with values
}

// failure carries a syntax error up to Parse.
type failure struct{ err error }

// spare holds token space to use again. Statements never refer to it.
var spare sync.Pool

// Parse reads statements separated by semicolons.
func Parse(text string) ([]Statement, error) { return ParseWith(text, nil) }

// ParseWith is Parse with values for the parameters. All must be used.
func ParseWith(text string, args Args) (stmts []Statement, err error) {
	return parse(text, args, false)
}

// ParseFull is ParseWith, except that every query becomes a Query, which can read views and
// built-in tables.
func ParseFull(text string, args Args) (stmts []Statement, err error) { return parse(text, args, true) }

func parse(text string, args Args, full bool) (stmts []Statement, err error) {
	space, _ := spare.Get().(*[]token)
	if space == nil || cap(*space) < len(text)/3+4 {
		s := make([]token, 0, len(text)/3+4)
		space = &s
	}
	toks, err := lexInto(*space, text)
	if err != nil {
		return nil, err
	}
	defer func() {
		clear(toks) // so as not to keep the text
		*space = toks[:0]
		spare.Put(space)
	}()
	if err := fill(text, toks, args); err != nil {
		return nil, err
	}
	p := &parser{text: text, toks: toks, args: args, full: full}
	defer func() {
		if r := recover(); r != nil {
			f, ok := r.(failure)
			if !ok {
				panic(r)
			}
			stmts, err = nil, f.err
		}
	}()
	for {
		for p.punct(";") {
		}
		if p.peek().kind == eof {
			return stmts, nil
		}
		stmts = append(stmts, p.statement())
		if p.peek().kind != eof && !p.punct(";") {
			p.fail("expected ; or the end of the statement")
		}
	}
}

func (p *parser) peek() token { return p.toks[p.i] }

func (p *parser) fail(msg string) {
	t := p.peek()
	found := "the end"
	if t.kind != eof {
		found = fmt.Sprintf("%q", t.text)
	}
	panic(failure{errAt(p.text, int(t.pos), msg+", found "+found)})
}

func (p *parser) punct(s string) bool {
	if t := p.peek(); t.kind == punct && t.text == s {
		p.i++
		return true
	}
	return false
}

func (p *parser) needPunct(s string) {
	if !p.punct(s) {
		p.fail("expected " + s)
	}
}

// word consumes a sequence of keywords if all are present.
func (p *parser) word(words ...string) bool {
	for j, w := range words {
		if p.i+j >= len(p.toks) {
			return false
		}
		if t := p.toks[p.i+j]; t.kind != ident || !strings.EqualFold(t.text, w) {
			return false
		}
	}
	p.i += len(words)
	return true
}

func (p *parser) need(words ...string) {
	if !p.word(words...) {
		p.fail("expected " + strings.Join(words, " "))
	}
}

// oneOf consumes one of the keywords and returns it.
func (p *parser) oneOf(words ...string) string {
	for _, w := range words {
		if p.word(w) {
			return w
		}
	}
	p.fail("expected " + strings.Join(words, ", "))
	return ""
}

// name reads an identifier or a quoted, non-empty string.
func (p *parser) name(what string) string {
	t := p.peek()
	if t.kind != ident && t.kind != str || t.text == "" {
		p.fail("expected " + what)
	}
	p.i++
	return t.text
}

func (p *parser) text1(what string) string {
	t := p.peek()
	if t.kind != str {
		p.fail("expected " + what + " in quotes")
	}
	p.i++
	return t.text
}

func (p *parser) literal() Value {
	t := p.peek()
	switch {
	case t.kind == str:
		p.i++
		return Value{t.text}
	case t.kind == number:
		p.i++
		v, _ := parseNumber(t.text) // checked by lex
		return Value{v}
	case t.kind == constant:
		p.i++
		switch t.text {
		case "TRUE":
			return Value{true}
		case "FALSE":
			return Value{false}
		}
		return Value{nil}
	case p.word("TRUE"):
		return Value{true}
	case p.word("FALSE"):
		return Value{false}
	case p.word("NULL"):
		return Value{nil}
	}
	p.fail("expected a quoted string, number, TRUE, FALSE or NULL")
	return Value{}
}

func (p *parser) time() *time.Time {
	at := p.i
	t, err := ParseTime(p.text1("a time"))
	if err != nil {
		p.i = at
		p.fail(err.Error())
	}
	return &t
}

func (p *parser) count() int {
	at := p.i
	if n, ok := p.literal().V.(int64); ok && n > 0 && n <= 1<<31-1 {
		return int(n)
	}
	p.i = at
	p.fail("expected a positive whole number")
	return 0
}

// ref reads an id such as k12 or t3.
func (p *parser) ref(prefix byte, what string) string {
	at := p.i
	id := strings.ToLower(p.name(what + " id such as " + string(prefix) + "12"))
	if len(id) < 2 || id[0] != prefix || strings.Trim(id[1:], "0123456789") != "" {
		p.i = at
		p.fail("expected " + what + " id such as " + string(prefix) + "12")
	}
	return id
}

func (p *parser) claim() string { return p.ref('k', "a claim") }
func (p *parser) task() string  { return p.ref('t', "a task") }

// premises reads claims and records, such as k1, customers(42). The claims are not
// nil even if there are only records.
func (p *parser) premises() ([]string, []RecordRef) {
	claims, records := []string{}, []RecordRef(nil)
	for {
		if r := p.record(); r != nil {
			records = append(records, *r)
		} else {
			claims = append(claims, p.claim())
		}
		if !p.punct(",") {
			return claims, records
		}
	}
}

// record reads collection(key) if that is what comes next.
func (p *parser) record() *RecordRef {
	t := p.peek()
	if t.kind != ident && t.kind != str {
		return nil
	}
	if n := p.toks[p.i+1]; n.kind != punct || n.text != "(" {
		return nil
	}
	r := &RecordRef{Collection: p.name("a collection name")}
	p.needPunct("(")
	key := []Value{p.literal()}
	for p.punct(",") {
		key = append(key, p.literal())
	}
	r.Key = KeyOf(key...)
	p.needPunct(")")
	return r
}

// fieldPath reads a field, or one reached through references, such as customer.name.
func (p *parser) fieldPath(what string) string {
	s := p.name(what)
	for p.punct(".") {
		s += PathSep + p.name("a field name")
	}
	return s
}

func (p *parser) because() string {
	if p.word("BECAUSE") {
		return p.text1("a reason")
	}
	return ""
}

func (p *parser) subjectAttribute() (string, string) {
	s := p.name("a subject")
	p.needPunct(".")
	return s, p.name("an attribute")
}

func (p *parser) details(d *Details) {
	once := func(set bool, clause string) {
		if set {
			p.i--
			p.fail(clause + " is given twice")
		}
	}
	for {
		switch {
		case p.word("AS"):
			once(d.Kind != "", "AS")
			d.Kind = strings.ToLower(p.oneOf("FACT", "OBSERVATION", "HYPOTHESIS", "INFERENCE"))
		case p.word("CONFIDENCE"):
			once(d.Confidence != nil, "CONFIDENCE")
			at := p.i
			v := p.literal()
			lo, ok1 := Compare(v, Value{int64(0)})
			hi, ok2 := Compare(v, Value{int64(1)})
			if !ok1 || !ok2 || lo < 0 || hi > 0 {
				p.i = at
				p.fail("expected a confidence from 0 to 1")
			}
			f, ok := v.V.(float64)
			if !ok {
				f = float64(v.V.(int64))
			}
			d.Confidence = &f
		case p.word("SOURCE"):
			once(d.Source != nil, "SOURCE")
			s := p.name("a source")
			d.Source = &s
		case p.word("EVIDENCE"):
			once(d.Evidence != nil, "EVIDENCE")
			d.Evidence = []string{p.text1("evidence")}
			for p.punct(",") {
				d.Evidence = append(d.Evidence, p.text1("evidence"))
			}
		case p.word("VALID", "FROM"):
			once(d.From != nil, "VALID FROM")
			d.From = p.time()
		case p.word("VALID", "UNTIL"):
			once(d.Until != nil, "VALID UNTIL")
			d.Until = p.time()
		case p.word("DERIVED", "FROM"):
			once(d.Premises != nil, "DERIVED FROM")
			d.Premises, d.Records = p.premises()
		case p.word("NOTE"):
			once(d.Note != nil, "NOTE")
			s := p.text1("a note")
			d.Note = &s
		case p.word("EMBEDDING"):
			once(d.Embedding != nil, "EMBEDDING")
			d.Embedding = p.embedding()
		default:
			return
		}
	}
}

func (p *parser) embedWith(again bool) Statement {
	at := p.i
	s := EmbedWith{Model: p.text1("a model's name"), Again: again}
	if s.Model == "" {
		p.i = at
		p.fail("expected a model's name")
	}
	if p.word("AT") {
		s.At = p.text1("the address of its server")
	}
	return s
}

// embedding reads numbers in brackets, such as [0.1, -0.2].
func (p *parser) embedding() []float32 {
	const most = MaxEmbedding
	if t := p.peek(); t.kind == list {
		if v, ok := p.args[t.text].([]float32); ok {
			p.i++
			return slices.Clone(v)
		}
	}
	p.needPunct("[")
	var out []float32
	for {
		if len(out) == most {
			p.fail(fmt.Sprintf("an embedding can have at most %d numbers", most))
		}
		out = append(out, float32(p.floatLit("a number")))
		if !p.punct(",") {
			break
		}
	}
	p.needPunct("]")
	return out
}

func (p *parser) asOf() *AsOf {
	if p.peek().kind == str {
		return &AsOf{Time: p.time()}
	}
	return &AsOf{Claim: p.claim()}
}

func (p *parser) statement() Statement {
	switch {
	case p.word("INSERT", "INTO"):
		s := Insert{Collection: p.name("a collection name")}
		if p.punct("(") {
			return p.either(func() Statement { return p.insertValues(s) }, func() Statement { return p.insertNodes(s.Collection) })
		}
		for {
			s.Rows = append(s.Rows, p.object())
			if !p.punct(",") {
				return s
			}
		}
	case p.word("FIND"), p.word("SELECT"):
		sql := strings.EqualFold(p.toks[p.i-1].text, "SELECT")
		return p.either(func() Statement { return p.query(sql) }, func() Statement { p.i--; return *p.fullQuery() })
	case p.peek().kind == punct && p.peek().text == "(":
		return *p.fullQuery()
	case p.word("WITH"):
		p.i--
		return *p.fullQuery()
	case p.word("DELETE", "FROM"), p.word("REMOVE", "FROM"):
		return p.either(func() Statement {
			s := Remove{Collection: p.name("a collection name")}
			s.Where = p.whereOrAll()
			return s
		}, func() Statement {
			s := RemoveQuery{Collection: p.name("a collection name")}
			s.Where = p.whereOrAllNodes()
			return s
		})
	case p.word("CREATE", "VIEW"):
		return p.createView(false)
	case p.word("CREATE", "OR", "REPLACE", "VIEW"):
		return p.createView(true)
	case p.word("DROP", "VIEW"):
		exists := p.word("IF", "EXISTS")
		return DropView{p.name("a view's name"), exists}
	case p.word("CREATE", "TRIGGER"):
		return p.createTrigger(false)
	case p.word("CREATE", "OR", "REPLACE", "TRIGGER"):
		return p.createTrigger(true)
	case p.word("DROP", "TRIGGER"):
		s := DropTrigger{IfExists: p.word("IF", "EXISTS"), Name: p.name("a trigger's name")}
		if p.word("ON") {
			s.Collection = p.name("a collection name")
		}
		return s
	case p.word("CREATE", "TABLE"):
		return p.createTable()
	case p.word("DROP", "TABLE"):
		return p.dropCollection()
	case p.word("ALTER", "TABLE"):
		return p.alterTable()
	case p.word("REMEMBER"):
		var s Remember
		s.Subject, s.Attribute = p.subjectAttribute()
		if p.word("HAS") {
			s.Many = true
		} else if !p.punct("=") {
			p.fail("expected = for a single value or HAS for one of many")
		}
		if s.Value = p.literal(); s.Value.V == nil {
			p.i--
			p.fail("a claim needs a value")
		}
		p.details(&s.Details)
		return s
	case p.word("DECIDE"):
		s := Decide{Title: p.text1("the decision")}
		p.need("BECAUSE")
		s.Premises, s.Records = p.premises()
		if p.word("NOTE") {
			n := p.text1("a note")
			s.Note = &n
		}
		return s
	case p.word("REVISE"):
		s := Revise{ID: p.claim()}
		if p.word("TO") {
			v := p.literal()
			if v.V == nil {
				p.i--
				p.fail("a claim needs a value; use INVALIDATE to withdraw it")
			}
			s.Value = &v
		}
		p.details(&s.Details)
		s.Reason = p.because()
		return s
	case p.word("CONFIRM"):
		return Confirm{p.claim(), p.because()}
	case p.word("EMBED", "WITH", "NONE"):
		return EmbedWith{}
	case p.word("EMBED", "WITH"):
		return p.embedWith(false)
	case p.word("EMBED", "AGAIN", "WITH"):
		return p.embedWith(true)
	case p.word("EMBED"):
		s := Embed{ID: p.claim()}
		p.need("AS")
		s.Embedding = p.embedding()
		return s
	case p.word("VALIDATE"):
		return Validate{p.claim()}
	case p.word("INVALIDATE"):
		s := Invalidate{ID: p.claim(), Wrong: p.word("AS", "WRONG")}
		s.Reason = p.because()
		return s
	case p.word("RECALL"):
		return p.recall()
	case p.word("WHY"):
		s := Why{ID: p.claim()}
		if p.word("AS", "OF") {
			s.AsOf = p.asOf()
		}
		return s
	case p.word("IMPACT"):
		if r := p.record(); r != nil {
			return Impact{Record: r}
		}
		return Impact{ID: p.claim()}
	case p.word("HISTORY"):
		if t := p.peek(); (t.kind == ident || t.kind == str) && (strings.HasPrefix(t.text, "t") || strings.HasPrefix(t.text, "T")) {
			return TaskHistory{p.task()}
		}
		return History{p.claim()}
	case p.word("RECONCILE"):
		var s Reconcile
		s.Subject, s.Attribute = p.subjectAttribute()
		if p.word("PREFER") {
			s.Prefer = p.claim()
			s.Reason = p.because()
		}
		return s
	case p.word("BRANCH"):
		s := Branch{Name: p.name("a branch name")}
		if p.word("FROM") {
			s.From = p.name("a branch name")
		}
		return s
	case p.word("MERGE"):
		s := Merge{Name: p.name("a branch name")}
		if p.word("PREFER") {
			s.Prefer = p.oneOf("BRANCH", "TARGET")
		}
		return s
	case p.word("DISCARD", "BRANCH"):
		return Discard{p.name("a branch name")}
	case p.word("USE", "TENANT"):
		if p.word("NONE") {
			return UseTenant{}
		}
		return UseTenant{p.name("a tenant name, or NONE")}
	case p.word("CREATE", "TENANT"):
		s := CreateTenant{Name: p.name("a tenant name")}
		if p.word("ON") {
			s.Shard = p.name("a shard name")
		}
		return s
	case p.word("ADD", "SHARD"):
		s := AddShard{Name: p.name("a shard name")}
		p.need("AT")
		s.Address = p.text1("the shard's address in quotes")
		return s
	case p.word("DROP", "SHARD"):
		return DropShard{p.name("a shard name")}
	case p.word("DROP", "TENANT"):
		return DropTenant{p.name("a tenant name")}
	case p.word("LIMIT", "TENANT"):
		l := p.limits(p.name("a tenant name"))
		return LimitTenant{l.Agent, l.Statements, l.Seconds, l.Space}
	case p.word("USE"):
		w := p.oneOf("BRANCH", "AGENT", "TENANT")
		return Use{w, p.name("a name")}
	case p.word("REGISTER", "AGENT"):
		return Register{p.name("an agent name"), p.word("SANDBOXED")}
	case p.word("CREATE", "TOKEN"):
		if p.word("TO", "COPY") {
			return CreateToken{Copy: true}
		}
		if p.word("TO", "HOST", "TENANTS") {
			return CreateToken{Host: true}
		}
		p.need("FOR")
		return CreateToken{Agent: p.name("an agent name")}
	case p.word("REVOKE", "TOKENS"):
		if p.word("TO", "COPY") {
			return RevokeTokens{Copy: true}
		}
		if p.word("TO", "HOST", "TENANTS") {
			return RevokeTokens{Host: true}
		}
		p.need("FOR")
		return RevokeTokens{Agent: p.name("an agent name")}
	case p.word("GRANT"):
		return p.grant(false)
	case p.word("REVOKE"):
		return p.grant(true)
	case p.word("LIMIT", "AGENT"):
		return p.limits(p.name("an agent name"))
	case p.word("BACKUP", "TO"):
		return Backup{p.text1("a folder")}
	case p.word("PRUNE", "HISTORY"):
		p.need("BEFORE")
		return PruneHistory{*p.time()}
	case p.word("ALTER", "COLLECTION"):
		return p.alter()
	case p.word("START", "ACTION"):
		s := StartAction{Name: p.text1("a name for the action")}
		p.need("FOR")
		s.Task = p.task()
		s.Again = p.word("AGAIN")
		return s
	case p.word("FINISH", "ACTION"):
		s := EndAction{Name: p.text1("the action's name")}
		p.need("FOR")
		s.Task = p.task()
		if p.word("RESULT") {
			s.Text = p.text1("the result")
		}
		return s
	case p.word("FAIL", "ACTION"):
		s := EndAction{Name: p.text1("the action's name"), Failed: true}
		p.need("FOR")
		s.Task = p.task()
		s.Text = p.because()
		return s
	case p.word("ASSIGN", "TASK"):
		s := Assign{Title: p.text1("a task title")}
		p.need("TO")
		if !p.word("ANYONE") {
			s.Agent = p.name("an agent name, or ANYONE")
		}
		s.TaskPlan = p.taskPlan()
		return s
	case p.word("ALTER", "TASK"):
		s := AlterTask{Task: p.task()}
		if p.word("TO") {
			to := ""
			if !p.word("ANYONE") {
				to = p.name("an agent name, or ANYONE")
			}
			s.To = &to
		}
		at := p.i
		if s.TaskPlan = p.taskPlan(); s.To == nil && at == p.i {
			p.fail("expected TO, " + planWords)
		}
		return s
	case p.word("NEXT", "TASK"):
		return NextTask{}
	case p.word("FAIL", "TASK"):
		return FailTask{p.task(), p.because()}
	case p.word("RELEASE", "TASK"):
		return ReleaseTask{p.task()}
	case p.word("CANCEL", "TASK"):
		return CancelTask{p.task(), p.because()}
	case p.word("RETRY", "TASK"):
		return RetryTask{p.task()}
	case p.word("RESUME"):
		return Resume{p.task()}
	case p.word("CHECKPOINT"):
		s := Checkpoint{Task: p.task()}
		p.need("STATE")
		s.State = p.text1("the state")
		return s
	case p.word("COMPLETE"):
		s := Complete{Task: p.task()}
		if p.word("RESULT") {
			s.Result = p.text1("the result")
		}
		return s
	case p.word("INSPECT"):
		if p.word("MERGE") {
			return Inspect{"MERGE", p.name("a branch name")}
		}
		if p.word("ACTIONS") {
			s := Inspect{What: "ACTIONS"}
			if p.word("FOR") {
				s.Name = p.task()
			}
			return s
		}
		return Inspect{What: p.oneOf("AGENTS", "BRANCHES", "TASKS", "CONFLICTS", "DECISIONS", "SOURCES", "COLLECTIONS", "DATABASE", "GRAPH", "ENTITIES", "ROUTER", "MODEL", "TENANTS", "SHARDS", "VIEWS", "TRIGGERS", "ADVICE", "COPIES")}
	case p.word("CONNECT"):
		return p.connect()
	case p.word("DISCONNECT"):
		src := p.name("a source entity")
		p.need("FROM")
		dst := p.name("a target entity")
		p.need("AS")
		return Disconnect{Src: src, Dst: dst, Relation: p.name("a relation")}
	case p.word("TRACE"):
		return p.trace()
	case p.word("PATH"):
		return p.path()
	case p.word("CREATE", "COLLECTION"):
		return p.create()
	case p.word("DROP", "COLLECTION"):
		return p.dropCollection()
	case p.word("CREATE", "INDEX"), p.word("CREATE", "UNIQUE", "INDEX"):
		s := CreateIndex{Unique: strings.EqualFold(p.toks[p.i-2].text, "UNIQUE"), Name: p.name("an index name")}
		p.need("ON")
		s.Collection = p.name("a collection name")
		p.needPunct("(")
		for {
			s.Fields = append(s.Fields, p.name("a field name"))
			if !p.punct(",") {
				break
			}
		}
		p.needPunct(")")
		return s
	case p.word("DROP", "INDEX"):
		s := DropIndex{Name: p.name("an index name")}
		p.need("ON")
		s.Collection = p.name("a collection name")
		return s
	case p.word("EXPLAIN"):
		s := Explain{Analyze: p.word("ANALYZE")}
		at := p.i
		switch s.Statement = p.statement(); s.Statement.(type) {
		case Find, Query, Recall, Trace, Path:
			return s
		case Update, Remove, UpdateQuery, RemoveQuery:
			if !s.Analyze {
				return s
			}
			p.i = at
			p.fail("EXPLAIN ANALYZE runs the statement, so it works only with FIND, RECALL, TRACE and PATH")
		}
		p.i = at
		p.fail("EXPLAIN works with FIND, RECALL, TRACE, PATH, UPDATE and REMOVE")
	case p.word("UPDATE"):
		return p.either(p.update, p.updateNodes)
	case p.word("BEGIN", "CONCURRENT"):
		return Begin{Concurrent: true}
	case p.word("BEGIN", "TRANSACTION"), p.word("START", "TRANSACTION"), p.word("BEGIN"):
		return Begin{}
	case p.word("COMMIT"):
		return Commit{}
	case p.word("ROLLBACK"):
		return Rollback{}
	case p.word("HELP"):
		return Help{}
	}
	p.fail("expected a statement (try HELP)")
	return nil
}

func (p *parser) update() Statement {
	s := Update{Collection: p.name("a collection name"), Set: map[string]Value{}}
	p.need("SET")
	for {
		f := p.name("a field")
		p.needPunct("=")
		if _, dup := s.From[f]; dup {
			p.fail("field " + f + " is given twice")
		}
		if t := p.peek(); t.kind == str || t.kind == constant || t.kind == ident && isLiteral(t.text) {
			p.set(s.Set, f)
		} else if from := p.sum(p.plain); true {
			if _, dup := s.Set[f]; dup {
				p.fail("field " + f + " is given twice")
			}
			if op, _, _, v, _ := SplitCalc(from); op == '#' {
				s.Set[f] = v
			} else {
				if s.From == nil {
					s.From = map[string]string{}
				}
				s.From[f] = from
			}
		}
		if !p.punct(",") {
			break
		}
	}
	s.Where = p.whereOrAll()
	return s
}

func (p *parser) set(m map[string]Value, field string) {
	if _, dup := m[field]; dup {
		p.fail("field " + field + " is given twice")
	}
	m[field] = p.literal()
}

func (p *parser) recall() Statement {
	var s Recall
	if !p.punct("*") {
		s.Subject = p.name("a subject or *")
		if p.punct(".") {
			s.Attribute = p.name("an attribute")
		}
	}
	for {
		switch {
		case p.word("MATCHING"):
			s.Matching = p.text1("search words")
		case p.word("NEAR"):
			s.Near, s.NearClaim, s.NearText = nil, "", ""
			if t := p.peek(); t.kind == list || t.kind == punct && t.text == "[" {
				s.Near = p.embedding()
			} else if t.kind == str {
				s.NearText = p.text1("a text")
			} else {
				s.NearClaim = p.claim()
			}
			s.Approximate = p.word("APPROXIMATE")
		case p.word("WHERE"):
			p.claims = true
			s.Where = p.expr()
			p.claims = false
		case p.word("VALID", "AT"):
			s.ValidAt = p.time()
		case p.word("AS", "OF"):
			s.AsOf = p.asOf()
		case p.word("REQUIRE", "EVIDENCE"):
			s.RequireEvidence = true
		case p.word("INCLUDE", "STALE"):
			s.Stale = true
		case p.word("INCLUDE", "ALL"):
			s.All = true
		case p.word("BUDGET"):
			s.Budget = p.count()
			p.need("TOKENS")
		case p.word("LIMIT"):
			s.Limit = p.count()
		default:
			return s
		}
	}
}

func (p *parser) grant(revoke bool) Statement {
	s := Grant{Revoke: revoke, All: p.word("ALL")}
	for !s.All {
		switch p.oneOf("READ", "WRITE") {
		case "READ":
			s.Read = true
		case "WRITE":
			s.Write = true
		}
		if !p.punct(",") {
			break
		}
	}
	if !s.All {
		p.need("ON")
		for {
			switch {
			case p.word("KNOWLEDGE"):
				s.On = append(s.On, Target{What: "KNOWLEDGE"})
			case p.word("RELATIONS"):
				s.On = append(s.On, Target{What: "RELATIONS"})
			default:
				s.On = append(s.On, Target{Collection: p.name("KNOWLEDGE, RELATIONS or a collection name")})
			}
			if !p.punct(",") {
				break
			}
		}
	}
	if revoke {
		p.need("FROM")
	} else {
		p.need("TO")
	}
	s.Agent = p.name("an agent name")
	return s
}

func (p *parser) limits(of string) LimitAgent {
	s := LimitAgent{Agent: of}
	if p.word("NONE") {
		return s
	}
	p.need("TO")
	for {
		n := p.count()
		switch {
		case s.Statements == 0 && p.word("STATEMENTS", "PER", "MINUTE"):
			s.Statements = n
		case s.Seconds == 0 && p.word("SECONDS"):
			s.Seconds = n
		case s.Space == 0 && p.word("MB"):
			s.Space = int64(n) << 20
		case s.Space == 0 && p.word("GB"):
			s.Space = int64(n) << 30
		default:
			p.fail("expected STATEMENTS PER MINUTE, SECONDS, or MB or GB of space, each once")
		}
		if !p.punct(",") {
			return s
		}
	}
}

func (p *parser) alter() Statement {
	s := AlterCollection{Collection: p.name("a collection name")}
	s.What = p.oneOf("ADD", "RENAME", "DROP")
	p.need("FIELD")
	switch s.What {
	case "ADD":
		s.Field = p.field()
		if p.word("FILL") {
			v := p.literal()
			s.Fill = &v
		}
	case "RENAME":
		s.Field.Name = p.name("a field name")
		p.need("TO")
		s.To = p.name("a new field name")
	case "DROP":
		s.Field.Name = p.name("a field name")
	}
	return s
}

// places reads the size of a DECIMAL.
func (p *parser) places(f *Field) {
	p.needPunct("(")
	at := p.i
	f.Digits = uint8(min(p.count(), MaxDigits+1))
	p.needPunct(",")
	f.Places = uint8(min(p.nonNegCount(), MaxDigits+1))
	if f.Digits > MaxDigits || f.Places > f.Digits {
		p.i = at
		p.fail(fmt.Sprintf("expected DECIMAL(digits, places) with at most %d digits, places included", MaxDigits))
	}
	p.needPunct(")")
}

func (p *parser) field() Field {
	f := Field{Name: p.name("a field name")}
	p.needPunct(":")
	f.Type = p.oneOf("TEXT", "INT", "FLOAT", "BOOL", "TIMESTAMP", "UUID", "DECIMAL")
	if f.Type == "DECIMAL" {
		p.places(&f)
	}
	for {
		if p.word("PRIMARY", "KEY") {
			f.PrimaryKey = true
		} else if p.word("NOT", "NULL") {
			f.NotNull = true
		} else if f.Default == "" && p.word("DEFAULT") {
			f.Default = p.kept(func() { p.sumNode() })
		} else if f.References == "" && p.word("REFERENCES") {
			f.References = p.name("a collection name")
			if p.word("ON", "REMOVE") {
				switch {
				case p.word("CASCADE"):
					f.OnRemove = "CASCADE"
				case p.word("SET", "NULL"):
					f.OnRemove = "SET NULL"
				case !p.word("REFUSE"):
					p.fail("expected REFUSE, CASCADE or SET NULL")
				}
			}
		} else {
			return f
		}
	}
}

func (p *parser) dropCollection() Statement {
	exists := p.word("IF", "EXISTS")
	return DropCollection{Name: p.name("a collection name"), IfExists: exists}
}

func (p *parser) create() Statement {
	missing := p.word("IF", "NOT", "EXISTS")
	s := CreateCollection{Name: p.name("a collection name"), IfMissing: missing}
	p.need("WITH", "SCHEMA")
	p.needPunct("{")
	for {
		if p.word("CHECK") {
			s.Checks = append(s.Checks, p.check())
		} else if s.Key == nil && p.word("PRIMARY", "KEY") {
			s.Key = p.keyFields(s.Fields)
		} else {
			s.Fields = append(s.Fields, p.field())
		}
		if !p.punct(",") {
			break
		}
	}
	p.needPunct("}")
	return s
}

func (p *parser) object() []Named {
	out := make([]Named, 0, 8)
	var seen map[string]bool // for long objects
	p.needPunct("{")
	for {
		f := p.name("a field name")
		p.needPunct(":")
		dup := seen[f]
		if seen == nil {
			dup = slices.ContainsFunc(out, func(n Named) bool { return n.Name == f })
		}
		if dup {
			p.fail("field " + f + " is given twice")
		}
		out = append(out, Named{f, p.literal()})
		if seen != nil {
			seen[f] = true
		} else if len(out) == 32 {
			seen = map[string]bool{}
			for _, n := range out {
				seen[n.Name] = true
			}
		}
		if !p.punct(",") {
			break
		}
	}
	p.needPunct("}")
	return out
}

// aggregates are the functions over groups of records.
var aggregates = []string{"COUNT", "SUM", "AVG", "MIN", "MAX"}

// aggregate reads a function such as SUM(total), if that is what comes next.
func (p *parser) aggregate() (string, bool) {
	t := p.peek()
	if t.kind != ident {
		return "", false
	}
	if n := p.toks[p.i+1]; n.kind != punct || n.text != "(" {
		return "", false
	}
	fn := strings.ToUpper(t.text)
	if !slices.Contains(aggregates, fn) {
		if _, ok := Functions[fn]; ok {
			p.fail("expected a field, or one of " + strings.Join(aggregates, ", "))
		}
		p.fail("there is no such function (see docs/sql.md)")
	}
	p.i += 2
	of := ""
	if fn != "COUNT" || !p.punct("*") {
		// DISTINCT alone is a field.
		if fn == "COUNT" && p.word("DISTINCT") {
			if t := p.peek(); t.kind == ident || t.kind == str {
				fn = CountDistinct
			} else {
				p.i--
			}
		}
		of = p.valued(p.plain)
	}
	p.needPunct(")")
	return Aggregate(fn, of), true
}

// result reads a field or aggregate, or the name that AS gave one.
func (p *parser) result() string {
	if a, ok := p.aggregate(); ok {
		return a
	}
	f := p.fieldPath("a field name")
	if as, ok := p.named[f]; ok {
		return as
	}
	return f
}

func (p *parser) find() Find {
	var s Find
	p.named = nil
	if !p.word("RECORDS") {
		names := make([]string, 0, 8)
		for {
			f := p.valued(func() string {
				f, ok := p.aggregate()
				if !ok {
					f = p.fieldPath("RECORDS or a field name")
				}
				return f
			})
			as := ""
			if p.word("AS") {
				as = p.name("a name for the result")
				if _, dup := p.named[as]; dup {
					p.i--
					p.fail("that name is given twice")
				}
				if p.named == nil {
					p.named = map[string]string{}
				}
				p.named[as] = f
			}
			s.Fields = append(s.Fields, f)
			names = append(names, as)
			if !p.punct(",") {
				break
			}
		}
		if p.named != nil {
			s.As = names
		}
	}
	p.need("IN")
	p.from(&s, false)
	return s
}

// from reads the rest of a FIND or SELECT, starting with the collection.
func (p *parser) from(s *Find, sql bool) {
	alias := func() string {
		if p.word("AS") || sql && p.isName() {
			return p.name("another name for the collection")
		}
		return ""
	}
	s.Collection = p.name("a collection name")
	s.Alias = alias()
	for {
		left := p.word("LEFT", "OUTER", "JOIN") || p.word("LEFT", "JOIN")
		if !left && !p.word("INNER", "JOIN") && !p.word("JOIN") {
			break
		}
		if len(s.Joins) == maxJoins {
			p.fail(fmt.Sprintf("at most %d collections can be joined to another", maxJoins))
		}
		j := Join{Left: left, Collection: p.name("a collection name")}
		j.Alias = alias()
		p.need("ON")
		j.On = p.expr()
		s.Joins = append(s.Joins, j)
	}
	if p.word("WHERE") {
		s.Where = p.expr()
	}
	if p.word("GROUP", "BY") {
		for {
			at := p.i
			f := p.sum(p.plain)
			if op, _, _, _, _ := SplitCalc(f); op == '#' {
				p.i = at
				if f = p.position(s, sql); HasTotal(f) {
					p.i--
					p.fail("this is a total, so it cannot be grouped by")
				}
			}
			s.GroupBy = append(s.GroupBy, f)
			if !p.punct(",") {
				break
			}
		}
	}
	if p.word("HAVING") {
		p.having = true
		s.Having = p.expr()
		p.having = false
	}
}

func (p *parser) nonNegCount() int {
	at := p.i
	if n, ok := p.literal().V.(int64); ok && n >= 0 && n <= 1<<31-1 {
		return int(n)
	}
	p.i = at
	p.fail("expected a non-negative whole number")
	return 0
}

func (p *parser) floatLit(what string) float64 {
	at := p.i
	v := p.literal()
	switch x := v.V.(type) {
	case float64:
		return x
	case int64:
		return float64(x)
	}
	p.i = at
	p.fail("expected " + what)
	return 0
}

func (p *parser) connect() Statement {
	s := Connect{Src: p.name("a source entity")}
	p.need("TO")
	s.Dst = p.name("a target entity")
	p.need("AS")
	s.Relation = p.name("a relation")
	for {
		switch {
		case p.word("WEIGHT"):
			s.Weight = p.floatLit("a weight")
		case p.word("WITH"):
			obj := p.object()
			s.Props = make(map[string]string, len(obj))
			for _, n := range obj {
				s.Props[n.Name] = n.Value.String()
			}
		default:
			return s
		}
	}
}

func (p *parser) trace() Statement {
	p.need("FROM")
	s := Trace{From: p.name("a starting entity")}
	for {
		switch {
		case p.word("VIA"):
			s.Relations = append(s.Relations, p.name("a relation"))
			for p.punct(",") {
				s.Relations = append(s.Relations, p.name("a relation"))
			}
		case p.word("INCOMING"):
			s.Direction = "INCOMING"
		case p.word("OUTGOING"):
			s.Direction = "OUTGOING"
		case p.word("BOTH"):
			s.Direction = "BOTH"
		case p.word("DEPTH"):
			s.Depth = p.count()
		case p.word("MIN", "WEIGHT"):
			s.MinWeight = p.floatLit("a minimum weight")
		case p.word("LIMIT"):
			s.Limit = p.count()
		default:
			return s
		}
	}
}

func (p *parser) path() Statement {
	p.need("FROM")
	s := Path{From: p.name("a source entity")}
	p.need("TO")
	s.To = p.name("a target entity")
	if p.word("VIA") {
		s.Relations = append(s.Relations, p.name("a relation"))
		for p.punct(",") {
			s.Relations = append(s.Relations, p.name("a relation"))
		}
	}
	return s
}

// whereOrAll makes changing every record an explicit choice.
func (p *parser) whereOrAll() Expr {
	if p.word("ALL") {
		return nil
	}
	if !p.word("WHERE") {
		p.fail("expected WHERE, or ALL to affect every record")
	}
	return p.expr()
}

func (p *parser) expr() Expr {
	e := p.andExpr()
	for p.word("OR") {
		e = Or{e, p.andExpr()}
	}
	return e
}

func (p *parser) andExpr() Expr {
	e := p.unary()
	for p.word("AND") {
		e = And{e, p.unary()}
	}
	return e
}

func (p *parser) unary() Expr {
	p.deeper()
	defer func() { p.depth-- }()
	if p.word("NOT") {
		return Not{p.unary()}
	}
	if (p.claims || !p.calculates()) && p.punct("(") {
		e := p.expr()
		p.needPunct(")")
		return e
	}
	c := &Comparison{}
	if p.claims {
		c.Field = p.plain()
	} else {
		c.Field = p.valued(p.compared())
	}
	if p.word("IS") {
		not := p.word("NOT")
		p.need("NULL")
		c.Op = "IS NULL"
		if not {
			return Not{c}
		}
		return c
	}
	negate := func(e Expr) Expr { return e }
	if n := p.toks[p.i+min(1, len(p.toks)-1-p.i)]; n.kind == ident && p.peek().kind == ident && strings.EqualFold(p.peek().text, "NOT") &&
		(strings.EqualFold(n.text, "IN") || strings.EqualFold(n.text, "BETWEEN") || strings.EqualFold(n.text, "LIKE")) {
		p.i++
		negate = func(e Expr) Expr { return Not{e} }
	}
	if p.word("LIKE") {
		c.Op, c.Value = "LIKE", Value{p.text1("a pattern")}
		return negate(c)
	}
	if p.word("CONTAINS") {
		c.Op, c.Value = "CONTAINS", Value{p.text1("text")}
		return c
	}
	if p.word("STARTS", "WITH") {
		c.Op, c.Value = "STARTS WITH", Value{p.text1("text")}
		return c
	}
	if p.word("ENDS", "WITH") {
		c.Op, c.Value = "ENDS WITH", Value{p.text1("text")}
		return c
	}
	if p.word("IN") {
		if c.Sub = p.sub(); c.Sub != nil {
			c.Op = "IN"
			return negate(c)
		}
		p.needPunct("(")
		var out Expr
		for {
			v := p.literal()
			if v.V == nil {
				p.i--
				p.fail("NULL is not allowed in IN (...); use IS NULL")
			}
			cmp := &Comparison{Field: c.Field, Op: "=", Value: v}
			if out == nil {
				out = cmp
			} else {
				out = Or{out, cmp}
			}
			if !p.punct(",") {
				break
			}
		}
		p.needPunct(")")
		return negate(out)
	}
	if p.word("BETWEEN") {
		lo := p.against(c.Field, ">=", "BETWEEN bounds cannot be NULL")
		p.need("AND")
		return negate(And{L: lo, R: p.against(c.Field, "<=", "BETWEEN bounds cannot be NULL")})
	}
	for _, op := range []string{"=", "!=", "<>", "<=", ">=", "<", ">"} {
		if p.punct(op) {
			if op == "<>" {
				op = "!="
			}
			if c.Sub = p.sub(); c.Sub != nil {
				c.Op = op
				return c
			}
			return p.against(c.Field, op, "use IS NULL to test for a missing value")
		}
	}
	p.fail("expected a comparison")
	return nil
}
