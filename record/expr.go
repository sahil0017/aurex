package record

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sahil0017/aurex/query/aql"
)

// Text writes an expression much as it was given, to name a result or explain an error.
func Text(n aql.Node) string {
	side := func(x aql.Node) string {
		if _, ok := x.(*aql.Op); ok {
			return "(" + Text(x) + ")"
		}
		return Text(x)
	}
	list := func(ns []aql.Node) string {
		var out []string
		for _, x := range ns {
			out = append(out, Text(x))
		}
		return strings.Join(out, ", ")
	}
	switch n := n.(type) {
	case *aql.Lit:
		return n.Value.String()
	case *aql.Col:
		return aql.PathName(strings.Join(n.Path, aql.PathSep))
	case *aql.Interval:
		return fmt.Sprintf("INTERVAL '%d %s'", n.N, strings.ToLower(n.Unit))
	case *aql.Op:
		if n.L == nil {
			return n.Op + " " + side(n.R)
		}
		if n.Op == "AND" || n.Op == "OR" {
			return Text(n.L) + " " + n.Op + " " + Text(n.R)
		}
		return side(n.L) + " " + n.Op + " " + side(n.R)
	case *aql.IsNull:
		return side(n.X) + " IS NULL"
	case *aql.In:
		if n.Query != nil {
			return side(n.X) + " IN (SELECT ...)"
		}
		return side(n.X) + " IN (" + list(n.List) + ")"
	case *aql.Exists:
		return "EXISTS (SELECT ...)"
	case *aql.One:
		return "(SELECT ...)"
	case *aql.Case:
		return "CASE"
	case *aql.Cast:
		return "CAST(" + Text(n.X) + " AS " + n.To.TypeName() + ")"
	case *aql.Call:
		in := list(n.Args)
		if n.Star {
			in = "*"
		}
		if n.Distinct {
			in = "DISTINCT " + in
		}
		if n.Fn == "NOW" {
			return "NOW()"
		}
		out := n.Fn + "(" + in + ")"
		if n.Over != nil {
			out += " OVER (...)"
		}
		return out
	}
	return "?"
}

func constant(v any, kind string) expr {
	return expr{get: func(*frame) (any, error) { return v, nil }, kind: kindNamed(kind), lit: true}
}

func kindOfValue(v any) string {
	switch v.(type) {
	case nil:
		return nullKind
	case int64:
		return "INT"
	case float64:
		return "FLOAT"
	case bool:
		return "BOOL"
	}
	return "TEXT"
}

func (sc *scope2) exprs(ns []aql.Node) (out []expr, err error) {
	for _, n := range ns {
		x, err := sc.expr(n)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, nil
}

// column finds what a field means, here or in a query around this one.
func (sc *scope2) column(n *aql.Col) (expr, error) {
	if sc.env.firing != nil && len(n.Path) == 2 {
		if x, err := sc.env.firing.field(n.Path); x != nil || err != nil {
			return *cmp.Or(x, &expr{}), err
		}
	}
	depth := 0
	for s := sc; s != nil; s = s.up {
		var got *expr
		var err error
		if depth > 0 && s.special != nil {
			got, err = s.special(n)
		}
		if err == nil && got == nil {
			var in *input
			var c *column
			if in, c, err = s.find(n.Path); c != nil {
				if s.final {
					return expr{}, fmt.Errorf("%s must be in GROUP BY, or in a total such as MAX(%[1]s)", Text(n))
				}
				c.used = c.used || !s.quiet
				if s.uses != nil {
					s.uses[in] = true
				}
				got = &expr{get: func(f *frame) (any, error) { return f.row[c.at], nil }, kind: c.kind}
			}
		}
		if err != nil {
			return expr{}, err
		}
		if got == nil && len(n.Path) == 1 {
			for _, o := range s.outputs {
				if o.name == n.Path[0] {
					got = &o.expr
				}
			}
		}
		if got == nil {
			depth++
			continue
		}
		get := got.get
		at := func(up int) value {
			return func(f *frame) (any, error) {
				for range up {
					f = f.up
				}
				return get(f)
			}
		}
		// Every query between uses it too.
		for s, d := sc, depth; d > 0; s, d = s.up, d-1 {
			*s.outer = append(*s.outer, use{at(d)})
		}
		if depth > 0 {
			return expr{get: at(depth), kind: got.kind}, nil
		}
		return *got, nil
	}
	if len(n.Path) == 1 {
		return expr{}, fmt.Errorf("there is no field %s here; if it is text, put it in quotes", aql.Name(n.Path[0]))
	}
	return expr{}, fmt.Errorf("there is no field %s here", Text(n))
}

func (sc *scope2) expr(n aql.Node) (expr, error) {
	if sc.special != nil {
		if x, err := sc.special(n); x != nil || err != nil {
			if err != nil {
				return expr{}, err
			}
			return *x, nil
		}
	}
	switch n := n.(type) {
	case *aql.Lit:
		return constant(n.Value.V, kindOfValue(n.Value.V)), nil
	case *aql.Col:
		return sc.column(n)
	case *aql.Op:
		return sc.op(n)
	case *aql.IsNull:
		x, err := sc.expr(n.X)
		get := x.get
		return expr{kind: kindNamed("BOOL"), get: func(f *frame) (any, error) { v, err := get(f); return v == nil, err }}, err
	case *aql.In:
		return sc.in(n)
	case *aql.Exists:
		s, err := sc.sub(n.Query)
		if err != nil {
			return expr{}, err
		}
		return expr{kind: kindNamed("BOOL"), get: func(f *frame) (any, error) {
			r, err := s.find(f)
			return err == nil && len(r.rows) > 0, err
		}}, nil
	case *aql.One:
		s, err := sc.sub(n.Query)
		if err != nil {
			return expr{}, err
		}
		if len(s.p.kinds) != 1 {
			return expr{}, fmt.Errorf("a query for a value must return one field, not %d", len(s.p.kinds))
		}
		return expr{kind: s.p.kinds[0], get: func(f *frame) (any, error) {
			r, err := s.find(f)
			if err != nil || len(r.rows) == 0 {
				return nil, err
			}
			if len(r.rows) > 1 {
				return nil, fmt.Errorf("a query in parentheses found %d values where one is needed; use IN, a total or LIMIT 1", len(r.rows))
			}
			return r.rows[0][0], nil
		}}, nil
	case *aql.Case:
		return sc.cases(n)
	case *aql.Cast:
		x, err := sc.expr(n.X)
		if err != nil {
			return expr{}, err
		}
		to := n.To
		return expr{kind: &to, lit: x.lit, get: func(f *frame) (any, error) {
			v, err := x.get(f)
			if err != nil || v == nil {
				return nil, err
			}
			return cast(&to, v)
		}}, nil
	case *aql.Call:
		return sc.call(n)
	case *aql.Interval:
		return expr{}, errors.New("an INTERVAL can only be added to a time, or taken from one")
	}
	return expr{}, fmt.Errorf("cannot work out %T", n)
}

func (sc *scope2) op(n *aql.Op) (expr, error) {
	bool := kindNamed("BOOL")
	switch n.Op {
	case "NOT":
		x, err := sc.condition(n.R)
		return expr{kind: bool, get: func(f *frame) (any, error) {
			v, err := x.get(f)
			if v == nil {
				return nil, err
			}
			return v == false, err
		}}, err
	case "AND", "OR":
		l, err := sc.condition(n.L)
		if err != nil {
			return expr{}, err
		}
		r, err := sc.condition(n.R)
		ends := n.Op == "OR" // the value that decides alone
		return expr{kind: bool, get: func(f *frame) (any, error) {
			a, err := l.get(f)
			if err != nil || a == ends {
				return a, err
			}
			b, err := r.get(f)
			if err != nil || b == ends {
				return b, err
			}
			if a == nil || b == nil {
				return nil, nil
			}
			return !ends, nil
		}}, err
	}
	if i, ok := n.R.(*aql.Interval); ok && (n.Op == "+" || n.Op == "-") {
		x, err := sc.expr(n.L)
		if err != nil {
			return expr{}, err
		}
		if x, err = asTime(x, Text(n.L)); err != nil {
			return expr{}, err
		}
		sign := 1
		if n.Op == "-" {
			sign = -1
		}
		return expr{kind: x.kind, get: func(f *frame) (any, error) {
			return onTime(x, f, func(t time.Time) any { return i.Add(t, sign).Format(timestampFormat) })
		}}, nil
	}
	l, err := sc.expr(n.L)
	if err != nil {
		return expr{}, err
	}
	r, err := sc.expr(n.R)
	if err != nil {
		return expr{}, err
	}
	switch n.Op {
	case "||":
		return expr{kind: kindNamed("TEXT"), get: func(f *frame) (any, error) {
			a, err := l.get(f)
			if err != nil || a == nil {
				return nil, err
			}
			b, err := r.get(f)
			if err != nil || b == nil {
				return nil, err
			}
			return textOf(a) + textOf(b), nil
		}}, nil
	case "LIKE", "CONTAINS", "STARTS WITH", "ENDS WITH":
		for _, x := range []expr{l, r} {
			if x.kind.Type != "TEXT" && !loose(x.kind) {
				return expr{}, fmt.Errorf("%s needs text, and %s is %s", n.Op, Text(n), x.kind.Type)
			}
		}
		return expr{kind: bool, get: pair(l, r, func(a, b any) (any, error) {
			c := aql.Comparison{Op: n.Op, Value: aql.Value{V: b}}
			return truthOf(c.Test(aql.Value{V: a})), nil
		})}, nil
	case "+", "-", "*", "/", "%":
		return arith(n, l, r)
	}
	return sc.compare(n.Op, l, r, Text(n.L), Text(n.R))
}

func truthOf(t aql.Truth) any {
	switch t {
	case aql.True:
		return true
	case aql.False:
		return false
	}
	return nil
}

// pair calculates with two values, neither of them missing.
func pair(l, r expr, fn func(a, b any) (any, error)) value {
	return func(f *frame) (any, error) {
		a, err := l.get(f)
		if err != nil || a == nil {
			return nil, err
		}
		b, err := r.get(f)
		if err != nil || b == nil {
			return nil, err
		}
		return fn(a, b)
	}
}

func arith(n *aql.Op, l, r expr) (expr, error) {
	out := &aql.Field{Type: "INT"}
	kinds := [2]*aql.Field{l.kind, r.kind}
	unsure := false
	for i, x := range []expr{l, r} {
		if loose(x.kind) {
			unsure = true
			continue
		}
		if !isNumber(x.kind) {
			return expr{}, fmt.Errorf("%s needs numbers, and %s is %s", Text(n), Text([]aql.Node{n.L, n.R}[i]), x.kind.Type)
		}
	}
	// A number such as 1.2 is exact beside a DECIMAL.
	for i, x := range []*expr{&l, &r} {
		if x.lit && x.kind.Type == "FLOAT" && kinds[1-i].Type == "DECIMAL" {
			v, _ := x.get(nil)
			d, err := aql.ToDecimal(aql.Value{V: v})
			if err != nil {
				return expr{}, err
			}
			*x = constant(d, "DECIMAL")
			x.kind.Digits, x.kind.Places = aql.MaxDigits, d.Places
			kinds[i] = x.kind
		}
	}
	a, b := kinds[0], kinds[1]
	switch {
	case unsure:
		out.Type = anyKind
	case n.Op == "%" && (a.Type != "INT" || b.Type != "INT"):
		return expr{}, fmt.Errorf("%s needs whole numbers", Text(n))
	case a.Type == "INT" && b.Type == "INT":
	case a.Type == "FLOAT" || b.Type == "FLOAT" || n.Op == "/":
		out.Type = "FLOAT"
	default:
		out.Type, out.Digits, out.Places = "DECIMAL", aql.MaxDigits, max(a.Places, b.Places)
		if n.Op == "*" {
			if out.Places = a.Places + b.Places; out.Places > aql.MaxDigits {
				return expr{}, fmt.Errorf("%s would have more than %d digits after the point", Text(n), aql.MaxDigits)
			}
		}
	}
	return expr{kind: out, get: pair(l, r, func(a, b any) (any, error) {
		v, err := aql.Arith(n.Op[0], aql.Value{V: a}, aql.Value{V: b})
		if err != nil {
			err = fmt.Errorf("%s: %w", Text(n), err)
		}
		return v.V, err
	})}, nil
}

// beside converts an expression that is compared with a field or another of a kind.
func (sc *scope2) beside(op string, x *expr, kind *aql.Field) error {
	if x.kind.Type == "TEXT" && (kind.Type == "TIMESTAMP" || kind.Type == "UUID") {
		get := x.get
		read := func(f *frame) (any, error) {
			v, err := get(f)
			if err != nil || v == nil {
				return nil, err
			}
			out, err := coerce(&aql.Field{Name: "value", Type: kind.Type}, aql.Value{V: v})
			return out.V, err
		}
		if x.lit {
			v, err := read(nil)
			if err != nil {
				return fmt.Errorf("%s is not a %s", aql.Value{V: must(get)}, kind.Type)
			}
			*x = constant(v, kind.Type)
			return nil
		}
		*x = expr{get: read, kind: kindNamed(kind.Type)}
	}
	return nil
}

func must(get value) any { v, _ := get(nil); return v }

func comparableKinds(a, b *aql.Field) bool {
	return a.Type == b.Type || loose(a) || loose(b) || isNumber(a) && isNumber(b)
}

func (sc *scope2) compare(op string, l, r expr, ltext, rtext string) (expr, error) {
	if err := sc.beside(op, &l, r.kind); err != nil {
		return expr{}, err
	}
	if err := sc.beside(op, &r, l.kind); err != nil {
		return expr{}, err
	}
	if !comparableKinds(l.kind, r.kind) {
		return expr{}, fmt.Errorf("cannot compare %s, which is %s, with %s, which is %s", ltext, l.kind.TypeName(), rtext, r.kind.TypeName())
	}
	test := tests[op]
	return expr{kind: kindNamed("BOOL"), get: pair(l, r, func(a, b any) (any, error) {
		c, ok := compare2(a, b)
		if !ok {
			return nil, nil
		}
		return test(c), nil
	})}, nil
}

var tests = map[string]func(int) bool{
	"=": func(c int) bool { return c == 0 }, "!=": func(c int) bool { return c != 0 },
	"<": func(c int) bool { return c < 0 }, "<=": func(c int) bool { return c <= 0 },
	">": func(c int) bool { return c > 0 }, ">=": func(c int) bool { return c >= 0 },
}

// sub is a query within an expression, with what it found for the values it was last run
// with.
type sub struct {
	env   *Env
	p     *prepared
	known map[string]*found
	kept  int
}

type found struct {
	rows  [][]any
	in    map[string]bool // for IN
	empty bool            // a missing value is among them
}

func (sc *scope2) sub(q *aql.Query) (*sub, error) {
	env := sc.env
	if env.steps != nil { // its steps would be repeated for every row
		quiet := *env
		quiet.steps = nil
		env = &quiet
		sc.env.plan("prepare a query in parentheses")
	}
	p, err := env.prepare(q, sc, sc.ctes)
	if err != nil {
		return nil, err
	}
	return &sub{env: sc.env, p: p, known: map[string]*found{}}, nil
}

func (s *sub) find(f *frame) (*found, error) {
	var key []byte
	in := frame{up: f}
	for _, u := range s.p.outer {
		v, err := u.get(&in)
		if err != nil {
			return nil, err
		}
		key = appendSame(key, v)
	}
	if r := s.known[string(key)]; r != nil && !s.env.recursing {
		return r, nil
	}
	if err := s.env.stopped(); err != nil {
		return nil, err
	}
	start := time.Now()
	rows, err := s.p.run(f)
	if err != nil {
		return nil, err
	}
	if s.p.outer == nil {
		s.env.done(len(rows), start, "run a query in parentheses once")
	}
	r := &found{rows: rows}
	if s.kept += len(rows) + 1; s.kept > 1_000_000 {
		clear(s.known)
		s.kept = len(rows)
	}
	s.known[string(key)] = r
	return r, nil
}

func (sc *scope2) in(n *aql.In) (expr, error) {
	x, err := sc.expr(n.X)
	if err != nil {
		return expr{}, err
	}
	if n.Query == nil {
		var list []expr
		lits := map[string]bool{}
		empty, all := false, true
		for _, m := range n.List {
			e, err := sc.expr(m)
			if err != nil {
				return expr{}, err
			}
			if err := sc.beside("=", &e, x.kind); err != nil {
				return expr{}, err
			}
			if !comparableKinds(x.kind, e.kind) {
				return expr{}, fmt.Errorf("cannot look for %s, which is %s, among %s", Text(n.X), x.kind.TypeName(), Text(m))
			}
			list = append(list, e)
			if !e.lit {
				all = false
			} else if v := must(e.get); v == nil {
				empty = true
			} else {
				lits[string(appendSame(nil, v))] = true
			}
		}
		return expr{kind: kindNamed("BOOL"), get: func(f *frame) (out any, err error) {
			v, err := x.get(f)
			if err != nil || v == nil {
				return nil, err
			}
			if lits[string(appendSame(nil, v))] {
				return true, nil
			}
			miss := empty
			if !all {
				for _, e := range list {
					if e.lit {
						continue
					}
					w, err := e.get(f)
					if err != nil {
						return nil, err
					}
					if w == nil {
						miss = true
					} else if c, ok := compare2(v, w); ok && c == 0 {
						return true, nil
					}
				}
			}
			if miss {
				return nil, nil
			}
			return false, nil
		}}, nil
	}
	s, err := sc.sub(n.Query)
	if err != nil {
		return expr{}, err
	}
	if len(s.p.kinds) != 1 {
		return expr{}, fmt.Errorf("the query for %s must return one field, not %d", Text(n.X), len(s.p.kinds))
	}
	if err := sc.beside("=", &x, s.p.kinds[0]); err != nil {
		return expr{}, err
	}
	if !comparableKinds(x.kind, s.p.kinds[0]) {
		return expr{}, fmt.Errorf("cannot look for %s, which is %s, among %s", Text(n.X), x.kind.TypeName(), s.p.kinds[0].TypeName())
	}
	return expr{kind: kindNamed("BOOL"), get: func(f *frame) (any, error) {
		r, err := s.find(f)
		if err != nil {
			return nil, err
		}
		if len(r.rows) == 0 {
			return false, nil
		}
		v, err := x.get(f)
		if err != nil || v == nil {
			return nil, err
		}
		if r.in == nil {
			r.in = make(map[string]bool, len(r.rows))
			for _, w := range r.rows {
				if w[0] == nil {
					r.empty = true
				} else {
					r.in[string(appendSame(nil, w[0]))] = true
				}
			}
		}
		if r.in[string(appendSame(nil, v))] {
			return true, nil
		}
		if r.empty {
			return nil, nil
		}
		return false, nil
	}}, nil
}

// alike finds the type that can hold every value of a list, and converts them to it.
func alike(xs []expr, what string) (*aql.Field, error) {
	kind := kindNamed(nullKind)
	for _, x := range xs {
		k, err := unify(kind, x.kind)
		if err != nil {
			return nil, fmt.Errorf("%s gives values of different types: %w", what, err)
		}
		kind = k
	}
	for i := range xs {
		if get := xs[i].get; isNumber(kind) && *xs[i].kind != *kind {
			xs[i].get = func(f *frame) (any, error) {
				v, err := get(f)
				if err != nil {
					return nil, err
				}
				return to(kind, v)
			}
		}
	}
	return kind, nil
}

func (sc *scope2) cases(n *aql.Case) (expr, error) {
	var when []expr
	for _, w := range n.When {
		if n.Of != nil {
			w = &aql.Op{Op: "=", L: n.Of, R: w}
		}
		x, err := sc.condition(w)
		if err != nil {
			return expr{}, err
		}
		when = append(when, x)
	}
	then, err := sc.exprs(n.Then)
	if err != nil {
		return expr{}, err
	}
	last := constant(nil, nullKind)
	if n.Else != nil {
		if last, err = sc.expr(n.Else); err != nil {
			return expr{}, err
		}
	}
	then = append(then, last)
	kind, err := alike(then, "CASE")
	return expr{kind: kind, get: func(f *frame) (any, error) {
		for i, w := range when {
			if v, err := w.get(f); err != nil {
				return nil, err
			} else if v == true {
				return then[i].get(f)
			}
		}
		return then[len(when)].get(f)
	}}, err
}

func textOf(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return strings.ToLower(aql.Value{V: v}.String()) // true rather than TRUE
}

func cast(to *aql.Field, v any) (any, error) {
	bad := fmt.Errorf("cannot make %s into %s", aql.Value{V: v}, to.TypeName())
	switch to.Type {
	case "TEXT":
		return textOf(v), nil
	case "BOOL":
		switch x := v.(type) {
		case bool:
			return x, nil
		case int64:
			return x != 0, nil
		case string:
			switch strings.ToLower(x) {
			case "true", "t", "yes", "1":
				return true, nil
			case "false", "f", "no", "0":
				return false, nil
			}
		}
		return nil, bad
	case "TIMESTAMP", "UUID":
		out, err := coerce(&aql.Field{Name: "value", Type: to.Type}, aql.Value{V: v})
		if err != nil {
			return nil, bad
		}
		return out.V, nil
	}
	if b, ok := v.(bool); ok {
		v = map[bool]int64{true: 1}[b]
	}
	if s, ok := v.(string); ok {
		s = strings.TrimSpace(s)
		if d, ok := aql.ParseDecimal(s); ok {
			v = d
		} else if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			v = f
		} else {
			return nil, bad
		}
	}
	switch to.Type {
	case "INT":
		switch x := v.(type) {
		case int64:
			return x, nil
		case aql.Decimal:
			return x.Round(0).Units, nil
		case float64:
			if x = math.Round(x); math.Abs(x) < 1<<63 {
				return int64(x), nil
			}
		}
	case "FLOAT":
		switch x := v.(type) {
		case int64:
			return float64(x), nil
		case aql.Decimal:
			return x.Float(), nil
		case float64:
			return x, nil
		}
	case "DECIMAL":
		if x, ok := v.(int64); ok {
			v = aql.Decimal{Units: x}
		}
		w, err := fit(to, aql.Value{V: v})
		if err == nil {
			to := *to
			to.Name = "value"
			w, err = coerceDecimal(&to, w)
		}
		if err != nil {
			return nil, bad
		}
		return w.V, nil
	}
	return nil, bad
}

func asTime(x expr, text string) (expr, error) {
	sc := (*scope2)(nil)
	if err := sc.beside("=", &x, kindNamed("TIMESTAMP")); err != nil {
		return x, err
	}
	if x.kind.Type != "TIMESTAMP" && !loose(x.kind) {
		return x, fmt.Errorf("%s is %s, where a time is needed", text, x.kind.Type)
	}
	x.kind = kindNamed("TIMESTAMP")
	return x, nil
}

func onTime(x expr, f *frame, fn func(time.Time) any) (any, error) {
	v, err := x.get(f)
	if err != nil || v == nil {
		return nil, err
	}
	s, _ := v.(string)
	t, err := aql.ParseTime(s)
	if err != nil {
		return nil, err
	}
	return fn(t), nil
}

func (sc *scope2) call(n *aql.Call) (expr, error) {
	if n.Over != nil {
		return expr{}, fmt.Errorf("%s can only be used in the results of a query and its ORDER BY", Text(n))
	}
	if aql.IsTotal(n) {
		where := sc.where
		if where == "" {
			where = "here"
		} else {
			where = "in " + where
		}
		return expr{}, fmt.Errorf("a total cannot be used %s; a condition on a total goes after GROUP BY, in HAVING", where)
	}
	args, err := sc.exprs(n.Args)
	if err != nil {
		return expr{}, err
	}
	if n.Fn == "RAISE" {
		if sc.env.firing == nil {
			return expr{}, errors.New("RAISE can only be used in a trigger")
		}
		return expr{kind: kindNamed(nullKind), get: func(f *frame) (any, error) {
			v, err := args[0].get(f)
			if err == nil {
				err = fmt.Errorf("%v", v)
			}
			return nil, err
		}}, nil
	}
	text := func(is ...int) error {
		for _, i := range is {
			if i < len(args) && args[i].kind.Type != "TEXT" && !loose(args[i].kind) {
				return fmt.Errorf("%s needs text, and %s is %s", n.Fn, Text(n.Args[i]), args[i].kind.Type)
			}
		}
		return nil
	}
	numbers := func(is ...int) error {
		for _, i := range is {
			if i < len(args) && !isNumber(args[i].kind) && !loose(args[i].kind) {
				return fmt.Errorf("%s needs a number, and %s is %s", n.Fn, Text(n.Args[i]), args[i].kind.Type)
			}
		}
		return nil
	}
	// each calculates with values of which none is missing.
	each := func(kind string, fn func(v []any) (any, error)) expr {
		return expr{kind: kindNamed(kind), get: func(f *frame) (any, error) {
			v := make([]any, len(args))
			for i, a := range args {
				var err error
				if v[i], err = a.get(f); err != nil || v[i] == nil {
					return nil, err
				}
			}
			out, err := fn(v)
			if err != nil {
				err = fmt.Errorf("%s: %w", Text(n), err)
			}
			return out, err
		}}
	}
	str := func(v any) string { return textOf(v) }
	whole := func(v any) int {
		x, _ := cast(kindNamed("INT"), v)
		i, _ := x.(int64)
		return int(max(-1<<31, min(1<<31, i)))
	}
	switch n.Fn {
	case "LOWER":
		return each("TEXT", func(v []any) (any, error) { return strings.ToLower(str(v[0])), nil }), text(0)
	case "UPPER":
		return each("TEXT", func(v []any) (any, error) { return strings.ToUpper(str(v[0])), nil }), text(0)
	case "LENGTH":
		return each("INT", func(v []any) (any, error) { return int64(utf8.RuneCountInString(str(v[0]))), nil }), text(0)
	case "TRIM", "LTRIM", "RTRIM":
		return each("TEXT", func(v []any) (any, error) {
			s, of := str(v[0]), " "
			if len(v) > 1 {
				of = str(v[1])
			}
			if n.Fn != "RTRIM" {
				s = strings.TrimLeft(s, of)
			}
			if n.Fn != "LTRIM" {
				s = strings.TrimRight(s, of)
			}
			return s, nil
		}), text(0, 1)
	case "SUBSTRING":
		return each("TEXT", func(v []any) (any, error) {
			r, from := []rune(str(v[0])), whole(v[1])-1
			to := len(r)
			if len(v) > 2 {
				size := whole(v[2])
				if size < 0 {
					return nil, errors.New("the length cannot be negative")
				}
				to = min(to, from+size)
			}
			from = max(0, from)
			if from >= to {
				return "", nil
			}
			return string(r[from:to]), nil
		}), errors.Join(text(0), numbers(1, 2))
	case "LEFT", "RIGHT":
		return each("TEXT", func(v []any) (any, error) {
			r := []rune(str(v[0]))
			k := max(0, min(len(r), whole(v[1])))
			if n.Fn == "LEFT" {
				return string(r[:k]), nil
			}
			return string(r[len(r)-k:]), nil
		}), errors.Join(text(0), numbers(1))
	case "REPLACE":
		return each("TEXT", func(v []any) (any, error) {
			if str(v[1]) == "" {
				return v[0], nil
			}
			return strings.ReplaceAll(str(v[0]), str(v[1]), str(v[2])), nil
		}), text(0, 1, 2)
	case "STRPOS":
		return each("INT", func(v []any) (any, error) {
			i := strings.Index(str(v[0]), str(v[1]))
			if i < 0 {
				return int64(0), nil
			}
			return int64(utf8.RuneCountInString(str(v[0])[:i]) + 1), nil
		}), text(0, 1)
	case "CONCAT":
		return expr{kind: kindNamed("TEXT"), get: func(f *frame) (any, error) {
			var b strings.Builder
			for _, a := range args {
				v, err := a.get(f)
				if err != nil {
					return nil, err
				}
				if v != nil {
					b.WriteString(textOf(v))
				}
			}
			return b.String(), nil
		}}, nil
	case "ABS", "SIGN", "ROUND", "CEIL", "FLOOR":
		return sc.rounding(n, args, each, whole, numbers(0, 1))
	case "MOD":
		return arith(&aql.Op{Op: "%", L: n.Args[0], R: n.Args[1]}, args[0], args[1])
	case "POWER", "SQRT":
		return each("FLOAT", func(v []any) (any, error) {
			var x [2]float64
			for i := range v {
				y, err := cast(kindNamed("FLOAT"), v[i])
				if err != nil {
					return nil, err
				}
				x[i] = y.(float64)
			}
			out := math.Sqrt(x[0])
			if n.Fn == "POWER" {
				out = math.Pow(x[0], x[1])
			}
			if math.IsNaN(out) || math.IsInf(out, 0) {
				return nil, errors.New("there is no such number")
			}
			return out, nil
		}), numbers(0, 1)
	case "COALESCE", "GREATEST", "LEAST":
		kind, err := alike(args, n.Fn)
		return expr{kind: kind, get: func(f *frame) (best any, err error) {
			for _, a := range args {
				v, err := a.get(f)
				if err != nil {
					return nil, err
				}
				if v == nil {
					continue
				}
				if n.Fn == "COALESCE" {
					return v, nil
				}
				if best == nil || (compareAny(v, best) > 0) == (n.Fn == "GREATEST") {
					best = v
				}
			}
			return best, nil
		}}, err
	case "NULLIF":
		same, err := sc.compare("=", args[0], args[1], Text(n.Args[0]), Text(n.Args[1]))
		return expr{kind: args[0].kind, get: func(f *frame) (any, error) {
			if v, err := same.get(f); err != nil || v == true {
				return nil, err
			}
			return args[0].get(f)
		}}, err
	case "NOW":
		return constant(sc.env.Now.UTC().Format(timestampFormat), "TIMESTAMP"), nil
	case "DATE", "DATE_TRUNC", "EXTRACT":
		last := len(args) - 1
		at, err := asTime(args[last], Text(n.Args[last]))
		if err != nil {
			return expr{}, err
		}
		if n.Fn == "DATE" {
			return expr{kind: kindNamed("TEXT"), get: func(f *frame) (any, error) {
				return onTime(at, f, func(t time.Time) any { return t.Format("2006-01-02") })
			}}, nil
		}
		part, ok := n.Args[0].(*aql.Lit)
		name := ""
		if ok {
			name, _ = part.Value.V.(string)
		}
		name = strings.ToUpper(name)
		if n.Fn == "DATE_TRUNC" {
			cut := truncations[name]
			if cut == nil {
				return expr{}, errors.New("DATE_TRUNC needs 'year', 'quarter', 'month', 'week', 'day', 'hour', 'minute' or 'second'")
			}
			return expr{kind: kindNamed("TIMESTAMP"), get: func(f *frame) (any, error) {
				return onTime(at, f, func(t time.Time) any { return cut(t).Format(timestampFormat) })
			}}, nil
		}
		read := parts[name]
		if read == nil {
			return expr{}, errors.New("EXTRACT needs YEAR, QUARTER, MONTH, WEEK, DAY, DOW, DOY, HOUR, MINUTE, SECOND or EPOCH")
		}
		return expr{kind: kindNamed("INT"), get: func(f *frame) (any, error) {
			return onTime(at, f, func(t time.Time) any { return int64(read(t)) })
		}}, nil
	}
	return expr{}, fmt.Errorf("%s cannot be used here", n.Fn)
}

var truncations = map[string]func(time.Time) time.Time{
	"YEAR": func(t time.Time) time.Time { return time.Date(t.Year(), 1, 1, 0, 0, 0, 0, time.UTC) },
	"QUARTER": func(t time.Time) time.Time {
		return time.Date(t.Year(), (t.Month()-1)/3*3+1, 1, 0, 0, 0, 0, time.UTC)
	},
	"MONTH": func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC) },
	"WEEK": func(t time.Time) time.Time {
		return time.Date(t.Year(), t.Month(), t.Day()-(int(t.Weekday())+6)%7, 0, 0, 0, 0, time.UTC)
	},
	"DAY":    func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC) },
	"HOUR":   func(t time.Time) time.Time { return t.Truncate(time.Hour) },
	"MINUTE": func(t time.Time) time.Time { return t.Truncate(time.Minute) },
	"SECOND": func(t time.Time) time.Time { return t.Truncate(time.Second) },
}

var parts = map[string]func(time.Time) int{
	"YEAR": time.Time.Year, "QUARTER": func(t time.Time) int { return (int(t.Month())-1)/3 + 1 },
	"MONTH": func(t time.Time) int { return int(t.Month()) }, "DAY": time.Time.Day,
	"WEEK": func(t time.Time) int { _, w := t.ISOWeek(); return w }, "DOW": func(t time.Time) int { return int(t.Weekday()) },
	"DOY": time.Time.YearDay, "HOUR": time.Time.Hour, "MINUTE": time.Time.Minute, "SECOND": time.Time.Second,
	"EPOCH": func(t time.Time) int { return int(t.Unix()) },
}

// rounding prepares the functions whose results depend on the type of number.
func (sc *scope2) rounding(n *aql.Call, args []expr, each func(string, func([]any) (any, error)) expr, whole func(any) int, err error) (expr, error) {
	if err != nil {
		return expr{}, err
	}
	kind := *args[0].kind
	places := -1
	if len(args) > 1 && args[1].lit {
		places = whole(must(args[1].get))
	}
	switch {
	case n.Fn == "SIGN" || n.Fn != "ABS" && n.Fn != "ROUND" && kind.Type == "DECIMAL":
		kind = aql.Field{Type: "INT"}
	case n.Fn == "ROUND" && kind.Type == "DECIMAL" && len(args) == 1:
		kind.Places = 0
	case n.Fn == "ROUND" && kind.Type == "DECIMAL" && places >= 0:
		kind.Places = uint8(min(int(kind.Places), places))
	}
	out := each("", func(v []any) (any, error) {
		at := 0
		if len(v) > 1 {
			at = whole(v[1])
		}
		if n.Fn == "SIGN" {
			c, ok := compare2(v[0], int64(0))
			if !ok {
				return nil, errors.New("not a number")
			}
			return int64(c), nil
		}
		switch x := v[0].(type) {
		case int64:
			if n.Fn == "ABS" && x < 0 {
				if x == math.MinInt64 {
					return nil, errors.New("too large")
				}
				return -x, nil
			}
			return x, nil
		case aql.Decimal:
			switch n.Fn {
			case "ABS":
				x.Units = max(x.Units, -x.Units)
				return x, nil
			case "ROUND":
				return to(&kind, x.Round(uint8(max(0, min(at, int(x.Places))))))
			}
			by := pow10(x.Places)
			q, left := x.Units/by, x.Units%by
			if n.Fn == "FLOOR" && left < 0 {
				q--
			} else if n.Fn == "CEIL" && left > 0 {
				q++
			}
			return q, nil
		case float64:
			switch n.Fn {
			case "ABS":
				return math.Abs(x), nil
			case "FLOOR":
				return math.Floor(x), nil
			case "CEIL":
				return math.Ceil(x) + 0, nil
			}
			if math.Abs(x) < 1e15 && at >= 0 && at <= 15 {
				if d, ok := aql.Near(x); ok {
					return d.Round(uint8(at)).Float(), nil
				}
			}
			return x, nil
		}
		return nil, errors.New("not a number")
	})
	out.kind = &kind
	return out, nil
}

// totalOf is what is known of a total so far, of any type.
type totalOf struct {
	total
	sum   any
	texts []string
	seen  map[string]bool
}

// counted is a prepared total.
type counted struct {
	n      *aql.Call
	arg    expr
	sep    expr
	filter *expr
	kind   *aql.Field
	fn     string
	whole  bool
}

func (sc *scope2) total(n *aql.Call) (*counted, error) {
	c := &counted{n: n, fn: n.Fn, kind: kindNamed("INT")}
	if n.Filter != nil {
		x, err := sc.condition(n.Filter)
		if err != nil {
			return nil, err
		}
		c.filter = &x
	}
	if n.Star {
		return c, nil
	}
	var err error
	if c.arg, err = sc.expr(n.Args[0]); err != nil {
		return nil, err
	}
	k := c.arg.kind
	c.whole = k.Type == "INT" || k.Type == "DECIMAL"
	switch n.Fn {
	case "SUM", "AVG":
		if !isNumber(k) && !loose(k) {
			return nil, fmt.Errorf("%s needs numbers, and %s is %s", n.Fn, Text(n.Args[0]), k.Type)
		}
		out := *k
		if n.Fn == "AVG" {
			out.Type = "FLOAT"
		} else if k.Type == "DECIMAL" {
			out.Digits = aql.MaxDigits
		}
		out.Name = Text(n)
		c.kind = &out
	case "MIN", "MAX":
		c.kind = k
	case "STRING_AGG":
		c.kind = kindNamed("TEXT")
		c.sep = constant(",", "TEXT")
		if len(n.Args) > 1 {
			if c.sep, err = sc.expr(n.Args[1]); err != nil {
				return nil, err
			}
		}
	}
	return c, nil
}

func (c *counted) add(t *totalOf, f *frame) error {
	if c.filter != nil {
		if v, err := c.filter.get(f); err != nil || v != true {
			return err
		}
	}
	if c.n.Star {
		t.n++
		return nil
	}
	v, err := c.arg.get(f)
	if err != nil || v == nil {
		return err
	}
	if c.n.Distinct {
		k := string(appendSame(nil, v))
		if t.seen[k] {
			return nil
		}
		if t.seen == nil {
			t.seen = map[string]bool{}
		}
		t.seen[k] = true
	}
	switch c.fn {
	case "STRING_AGG":
		sep := ""
		if len(t.texts) > 0 {
			s, err := c.sep.get(f)
			if err != nil {
				return err
			}
			if s != nil {
				sep = textOf(s)
			}
		}
		t.texts = append(t.texts, sep+textOf(v))
		t.n++
		return nil
	case "SUM", "AVG":
		if loose(c.arg.kind) {
			t.n++
			if t.sum == nil {
				t.sum = int64(0)
			}
			s, err := aql.Arith('+', aql.Value{V: t.sum}, aql.Value{V: v})
			t.sum = s.V
			return err
		}
	case "MIN", "MAX":
		if t.n == 0 || (compareAny(v, t.best.V) > 0) == (c.fn == "MAX") {
			t.best = aql.Value{V: v}
		}
		t.n++
		return nil
	}
	t.total.add(c.fn, aql.Value{V: v})
	return nil
}

func (c *counted) result(t *totalOf) (any, error) {
	switch {
	case c.fn == "STRING_AGG":
		if t.n == 0 {
			return nil, nil
		}
		return strings.Join(t.texts, ""), nil
	case (c.fn == "SUM" || c.fn == "AVG") && !c.n.Star && loose(c.arg.kind):
		if t.n == 0 || c.fn == "SUM" {
			return t.sum, nil
		}
		f, err := cast(kindNamed("FLOAT"), t.sum)
		if err != nil {
			return nil, err
		}
		return f.(float64) / float64(t.n), nil
	}
	v, err := t.total.result(c.fn, c.kind, c.whole)
	return v.V, err
}

// output kinds of totals: an AVG carries the places of what it averages only for result.
func (c *counted) shown() *aql.Field {
	if c.fn == "AVG" {
		return kindNamed("FLOAT")
	}
	return c.kind
}
