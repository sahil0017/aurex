package aql

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"strconv"
	"strings"
)

// A calculation such as price * quantity is written as a name, as totals are, so that it
// can stand where a field can. It starts with PathSep and its sign, which no field or
// total does. A number in it is written with the sign #.

// Calc names a calculation on two fields, totals, numbers or calculations.
func Calc(op byte, a, b string) string {
	return PathSep + string(op) + strconv.Itoa(len(a)) + ":" + a + b
}

func constant1(v Value) string { return PathSep + "#" + v.String() }

// SplitCalc undoes Calc. For a number, op is # and v is its value.
func SplitCalc(name string) (op byte, a, b string, v Value, ok bool) {
	if len(name) < 3 || name[:1] != PathSep || strings.IndexByte("+-*/%#", name[1]) < 0 {
		return
	}
	op, ok = name[1], true
	if op == '#' {
		n, _ := parseNumber(name[2:])
		v.V = n
		return
	}
	size, rest, _ := strings.Cut(name[2:], ":")
	n, _ := strconv.Atoi(size)
	return op, rest[:n], rest[n:], v, true
}

// IsCalc reports whether a name is a calculation.
func IsCalc(name string) bool { _, _, _, _, ok := SplitCalc(name); return ok }

// HasTotal reports whether a name is a total, or a calculation with one.
func HasTotal(name string) bool {
	if _, a, b, _, ok := SplitCalc(name); ok {
		return HasTotal(a) || HasTotal(b)
	}
	_, _, ok := SplitAggregate(name)
	return ok
}

// MapLeaves replaces the fields and totals in a calculation, or a name that is not one.
func MapLeaves(name string, fn func(string) (string, error)) (string, error) {
	op, a, b, _, ok := SplitCalc(name)
	switch {
	case !ok:
		return fn(name)
	case op == '#':
		return name, nil
	}
	a, err := MapLeaves(a, fn)
	if err != nil {
		return "", err
	}
	b, err = MapLeaves(b, fn)
	return Calc(op, a, b), err
}

// Leaves lists the fields and totals in a calculation, or the name itself.
func Leaves(name string) (out []string) {
	_, _ = MapLeaves(name, func(s string) (string, error) { out = append(out, s); return s, nil })
	return out
}

func rank(op byte) int {
	switch op {
	case '+', '-':
		return 1
	case '*', '/', '%':
		return 2
	}
	return 3
}

func calcName(op byte, a, b string, v Value) string {
	if op == '#' {
		return v.String()
	}
	side := func(s string, least int) string {
		if o, _, _, _, ok := SplitCalc(s); ok && rank(o) < least {
			return "(" + PathName(s) + ")"
		}
		return PathName(s)
	}
	if o, _, _, v, _ := SplitCalc(a); op == '-' && o == '#' && v.V == int64(0) {
		return "-" + side(b, 3)
	}
	return side(a, rank(op)) + " " + string(op) + " " + side(b, rank(op)+1)
}

var errSize = errors.New("the result of a calculation is too large")

// Arith calculates with two numbers. A missing number, or dividing by zero, gives a
// missing one. INT and DECIMAL are exact, and refuse what does not fit; dividing two INT
// drops the fraction. With a FLOAT, or on dividing a DECIMAL, the result is a FLOAT.
func Arith(op byte, a, b Value) (Value, error) {
	if a.V == nil || b.V == nil {
		return Value{}, nil
	}
	x, ok1 := a.V.(int64)
	y, ok2 := b.V.(int64)
	if ok1 && ok2 {
		n, there, err := whole(op, x, y)
		if !there {
			return Value{}, err
		}
		return Value{n}, nil
	}
	d, isD := a.V.(Decimal)
	e, isE := b.V.(Decimal)
	if op != '/' && (isD || ok1) && (isE || ok2) {
		if ok1 {
			d.Units = x
		}
		if ok2 {
			e.Units = y
		}
		out, err := exact(op, d, e)
		return Value{out}, err
	}
	f, ok1 := number1(a)
	g, ok2 := number1(b)
	if !ok1 || !ok2 {
		return Value{}, fmt.Errorf("cannot calculate with %s and %s", a, b)
	}
	switch op {
	case '+':
		f += g
	case '-':
		f -= g
	case '*':
		f *= g
	case '/':
		if g == 0 {
			return Value{}, nil
		}
		f /= g
	default:
		return Value{}, errors.New("% needs whole numbers")
	}
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return Value{}, errSize
	}
	return Value{f + 0}, nil // not negative zero
}

func number1(v Value) (float64, bool) {
	switch x := v.V.(type) {
	case int64:
		return float64(x), true
	case float64:
		return x, true
	case Decimal:
		return x.Float(), true
	}
	return 0, false
}

func whole(op byte, x, y int64) (n int64, there bool, err error) {
	fits := true
	switch op {
	case '+':
		n = x + y
		fits = (n > x) == (y > 0)
	case '-':
		n = x - y
		fits = (n < x) == (y > 0)
	case '*':
		hi, lo := bits.Mul64(size(x), size(y))
		neg := (x < 0) != (y < 0)
		n = int64(lo)
		if neg {
			n = -n
		}
		fits = hi == 0 && (lo < 1<<63 || neg && lo == 1<<63)
	case '/', '%':
		if y == 0 {
			return 0, false, nil
		}
		if y == -1 { // the smallest number has no opposite
			if op == '%' {
				return 0, true, nil
			}
			n, fits = -x, x != math.MinInt64
		} else if op == '/' {
			n = x / y
		} else {
			n = x % y
		}
	}
	if !fits {
		return 0, false, errSize
	}
	return n, true, nil
}

func exact(op byte, d, e Decimal) (Decimal, error) {
	if op == '*' {
		n, ok, _ := whole('*', d.Units, e.Units)
		if !ok || size(n) >= uint64(tens[MaxDigits]) || int(d.Places)+int(e.Places) > MaxDigits {
			return Decimal{}, errSize
		}
		return Decimal{n, d.Places + e.Places}, nil
	}
	if op == '%' {
		return Decimal{}, errors.New("% needs whole numbers")
	}
	places := max(d.Places, e.Places)
	d, ok1 := d.To(places)
	e, ok2 := e.To(places)
	n := d.Units + e.Units // of 18 digits each, so this fits
	if op == '-' {
		n = d.Units - e.Units
	}
	if !ok1 || !ok2 || size(n) >= uint64(tens[MaxDigits]) {
		return Decimal{}, errSize
	}
	return Decimal{n, places}, nil
}

// Round writes the number with fewer places, halves going away from zero.
func (d Decimal) Round(places uint8) Decimal {
	if d.Places <= places {
		return d
	}
	by := tens[d.Places-places]
	n, left := d.Units/by, d.Units%by
	if size(left) >= uint64(by)-size(left) {
		if d.Units < 0 {
			n--
		} else {
			n++
		}
	}
	return Decimal{n, places}
}

// Near is the DECIMAL closest to a FLOAT, to the 15 digits that a FLOAT is sure of.
func Near(f float64) (Decimal, bool) {
	if math.IsNaN(f) || math.Abs(f) >= 1e15 {
		return Decimal{}, false
	}
	places := 15
	for n := math.Abs(f); n >= 1 && places > 0; n /= 10 {
		places--
	}
	d, ok := ParseDecimal(strconv.FormatFloat(f, 'f', places, 64))
	return d.Shortest(), ok
}

// fold calculates with two numbers in the text of a statement, exactly if it can.
func fold(op byte, a, b Value) (Value, error) {
	_, f := a.V.(float64)
	_, g := b.V.(float64)
	if (f || g) && op != '/' && op != '%' {
		d, err1 := ToDecimal(a)
		e, err2 := ToDecimal(b)
		if err1 == nil && err2 == nil {
			if out, err := exact(op, d, e); err == nil {
				return Value{out.Float()}, nil
			}
		}
	}
	return Arith(op, a, b)
}

// sum reads a calculation, or what leaf reads alone. Leaves are fields, and totals where
// they are allowed.
func (p *parser) sum(leaf func() string) string {
	a := p.product(leaf)
	for {
		op, t := byte('+'), p.peek()
		switch {
		case p.punct("+"):
		case p.punct("-"):
			op = '-'
		case t.kind == number && p.text[t.pos] == '-': // price -1
		default:
			return a
		}
		b := p.product(leaf)
		if o, _, _, v, _ := SplitCalc(b); op == '+' && o == '#' && strings.HasPrefix(v.String(), "-") {
			if n, err := Arith('-', Value{int64(0)}, v); err == nil {
				op, b = '-', constant1(n)
			}
		}
		a = p.calc(op, a, b)
	}
}

func (p *parser) product(leaf func() string) string {
	a := p.factor(leaf)
	for {
		op := p.peek().text
		if !p.punct("*") && !p.punct("/") && !p.punct("%") {
			return a
		}
		a = p.calc(op[0], a, p.factor(leaf))
	}
}

func (p *parser) factor(leaf func() string) string {
	p.deeper()
	defer func() { p.depth-- }()
	switch {
	case p.peek().kind == number:
		return constant1(p.literal())
	case p.punct("-"):
		return p.calc('-', constant1(Value{int64(0)}), p.factor(leaf))
	case p.punct("("):
		if p.word("SELECT") || p.word("FIND") {
			p.i--
			p.fail("a query in parentheses can only be compared with, as in price > (SELECT ...)")
		}
		s := p.sum(leaf)
		p.needPunct(")")
		return s
	}
	return leaf()
}

// calc makes a calculation, or its result if it is on two numbers.
func (p *parser) calc(op byte, a, b string) string {
	for _, s := range []string{a, b} {
		if strings.HasSuffix(s, PathSep+PathSep) {
			p.fail("* cannot be calculated with")
		}
	}
	o1, _, _, x, _ := SplitCalc(a)
	o2, _, _, y, _ := SplitCalc(b)
	if o1 == '#' && o2 == '#' {
		v, err := fold(op, x, y)
		if err == nil && v.V == nil {
			err = errors.New("this divides by zero")
		}
		if err != nil {
			p.fail(err.Error())
		}
		return constant1(v)
	}
	if len(a)+len(b) > 1<<16 {
		p.fail("the calculation is too long")
	}
	return Calc(op, a, b)
}

func (p *parser) deeper() {
	if p.depth++; p.depth > maxDepth {
		p.fail("this is nested too deeply")
	}
}

// valued reads a calculation or field, which is not only a number.
func (p *parser) valued(leaf func() string) string {
	at := p.i
	s := p.sum(leaf)
	if op, _, _, _, _ := SplitCalc(s); op == '#' {
		p.i = at
		p.fail("expected a field")
	}
	return s
}

// plain reads a field where a total cannot be.
func (p *parser) plain() string {
	at := p.i
	if _, ok := p.aggregate(); ok {
		p.i = at
		p.fail("a total cannot be used here; a condition on a total goes after GROUP BY, in HAVING")
	}
	return p.fieldPath("a field name")
}

// compared reads a field, or a calculation, in a condition.
func (p *parser) compared() func() string {
	if p.having {
		return p.result
	}
	return p.plain
}

// against makes a comparison with what comes next: a value, a field or a calculation.
func (p *parser) against(field, op, missing string) *Comparison {
	c := &Comparison{Field: field, Op: op}
	t := p.peek()
	if p.claims || t.kind != number && (t.kind != ident || isLiteral(t.text)) && !(t.kind == punct && (t.text == "(" || t.text == "-")) {
		if c.Value = p.literal(); c.Value.V == nil {
			p.i--
			p.fail(missing)
		}
		return c
	}
	s := p.sum(p.compared())
	if o, _, _, v, _ := SplitCalc(s); o == '#' {
		c.Value = v
	} else {
		c.Other = s
	}
	return c
}

// calculates reports whether the parenthesis that comes next holds a calculation rather
// than a condition, by what follows it.
func (p *parser) calculates() bool {
	open := 0
	for i := p.i; i < len(p.toks); i++ {
		t := p.toks[i]
		if t.kind != punct {
			continue
		}
		if t.text == "(" {
			open++
		} else if t.text == ")" {
			if open--; open == 0 {
				n := p.toks[i+1]
				switch n.kind {
				case number:
					return true
				case punct:
					return strings.Contains("+-*/%=!=<>=", n.text)
				case ident:
					for _, w := range []string{"IS", "IN", "NOT", "LIKE", "BETWEEN", "CONTAINS", "STARTS", "ENDS"} {
						if strings.EqualFold(n.text, w) {
							return true
						}
					}
				}
				return false
			}
		}
	}
	return false
}

// sub reads a query in parentheses, if that is what comes next.
func (p *parser) sub() *Find {
	if t := p.peek(); p.claims || t.kind != punct || t.text != "(" {
		return nil
	}
	p.i++
	sql := p.word("SELECT")
	if !sql && !p.word("FIND") {
		p.i--
		return nil
	}
	p.deeper()
	named, having := p.named, p.having
	p.having = false
	q := p.query(sql)
	p.named, p.having = named, having
	p.depth--
	p.needPunct(")")
	return &q
}

// query reads the rest of a SELECT or FIND, with others that UNION adds.
func (p *parser) query(sql bool) Find {
	one := func() Find {
		if sql {
			return p.selectFrom()
		}
		return p.find()
	}
	s := one()
	for p.word("UNION") {
		u := Union{All: p.word("ALL")}
		if !u.All {
			p.word("DISTINCT")
		}
		if sql = p.word("SELECT"); !sql && !p.word("FIND") {
			p.fail("expected SELECT or FIND")
		}
		u.Find = one()
		s.Union = append(s.Union, u)
	}
	p.tail(&s, sql)
	if t := p.peek(); t.kind == ident {
		for _, w := range after {
			if strings.EqualFold(t.text, w) {
				if strings.EqualFold(w, "UNION") {
					p.fail("ORDER BY, LIMIT and OFFSET go after the last SELECT")
				}
				if sql {
					p.fail("this is not in the part of SQL that AUREX has (see docs/sql.md)")
				}
			}
		}
	}
	return s
}

// tail reads what comes last in a query: its order, and how much of it to return.
func (p *parser) tail(s *Find, sql bool) {
	if p.word("ORDER", "BY") {
		for {
			var o Order
			if s.Union == nil {
				o.By = p.sortedBy(s, sql)
			} else if p.peek().kind == number {
				o.At = p.count()
			} else {
				o.By = p.name("the name or position of a result")
			}
			if o.Desc = p.word("DESC"); !o.Desc {
				p.word("ASC")
			}
			s.Order = append(s.Order, o)
			if !p.punct(",") {
				break
			}
		}
	}
	if p.word("LIMIT") {
		s.Limit = p.count()
	}
	if p.word("OFFSET") {
		s.Offset = p.nonNegCount()
	}
}
